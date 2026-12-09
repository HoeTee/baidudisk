package dpop

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

func compact(t *testing.T, key *ecdsa.PrivateKey, method, target, id, nonce string, iat int64, change func(map[string]any)) string {
	t.Helper()
	jwk := map[string]string{"crv": "P-256", "kty": "EC", "x": encoding.EncodeToString(key.X.FillBytes(make([]byte, 32))), "y": encoding.EncodeToString(key.Y.FillBytes(make([]byte, 32)))}
	header := map[string]any{"typ": "dpop+jwt", "alg": "ES256", "jwk": jwk}
	if change != nil {
		change(header)
	}
	claims := map[string]any{"htm": method, "htu": target, "jti": id, "iat": iat}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	protected, _ := json.Marshal(header)
	payload, _ := json.Marshal(claims)
	input := encoding.EncodeToString(protected) + "." + encoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	var signature [64]byte
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	return input + "." + encoding.EncodeToString(signature[:])
}

func TestProofWire(t *testing.T) {
	const target = "https://public.example:8443/api/files/a%2Fb"
	now := time.Unix(1800000000, 0)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	valid := compact(t, key, "GET", target, "jti", "", now.Unix(), nil)
	for _, tc := range []struct {
		name, token, method, url string
		want                     Reason
	}{
		{"ES256", valid, "GET", target, ""},
		{"wrong method", valid, "POST", target, WrongMethod},
		{"wrong target", valid, "GET", target + "?query=1", WrongTarget},
		{"stale bootstrap", compact(t, key, "GET", target, "jti", "", now.Unix()-31, nil), "GET", target, ExpiredIssuedAt},
		{"missing jti", compact(t, key, "GET", target, "", "", now.Unix(), nil), "GET", target, MissingID},
		{"wrong alg", compact(t, key, "GET", target, "jti", "", now.Unix(), func(h map[string]any) { h["alg"] = "none" }), "GET", target, WrongAlgorithm},
		{"wrong typ", compact(t, key, "GET", target, "jti", "", now.Unix(), func(h map[string]any) { h["typ"] = "JWT" }), "GET", target, WrongType},
		{"private key", compact(t, key, "GET", target, "jti", "", now.Unix(), func(h map[string]any) { h["jwk"].(map[string]string)["d"] = "private" }), "GET", target, InvalidKey},
		{"invalid signature", valid[:strings.LastIndexByte(valid, '.')+1] + strings.Repeat("A", 86), "GET", target, InvalidSignature},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, got := Verify(tc.token, tc.method, tc.url, now); got != tc.want {
				t.Fatalf("reason %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGate(t *testing.T) {
	const origin = "https://public.example:8443"
	now := time.Unix(1800000000, 0)
	secret := [32]byte{1}
	required, err := New(Required, origin, secret)
	if err != nil {
		t.Fatal(err)
	}
	opportunistic, err := New(Opportunistic, origin, secret)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/files/a%2Fb"
	nonce := required.LoginNonceCookie(now)
	if nonce.HttpOnly || !nonce.Secure || nonce.Path != "/" || nonce.SameSite != http.SameSiteStrictMode || nonce.MaxAge != 60 {
		t.Fatal("unexpected login nonce cookie options")
	}
	proof := compact(t, key, "GET", origin+path, "jti", nonce.Value, now.Unix()-10000, nil)
	parsed, reason := Verify(proof, "GET", origin+path, now)
	if reason != "" {
		t.Fatal(reason)
	}
	bound := &parsed.thumbprint
	other := Thumbprint{1}
	seen := make(map[[32]byte]bool)
	consume := func(_ context.Context, id [32]byte, _ time.Time) (bool, error) {
		if seen[id] {
			return false, nil
		}
		seen[id] = true
		return true, nil
	}
	for _, tc := range []struct {
		name, header string
		gate         Gate
		route        Route
		binding      *Thumbprint
		when         time.Time
		want         Reason
	}{
		{"off", "bad", Gate{}, BrowserSession, bound, now, ""},
		{"out of scope", "bad", required, Excluded, bound, now, ""},
		{"legacy refresh ignores proof", "bad", required, BrowserRefresh, nil, now, ""},
		{"unbound legacy", "", required, BrowserSession, nil, now, ""},
		{"unbound signed proof still validated", "bad", required, BrowserSession, nil, now, Malformed},
		{"required bound", "", required, BrowserSession, bound, now, MissingProof},
		{"opportunistic bound", "", opportunistic, BrowserSession, bound, now, ""},
		{"wrong key", proof, required, BrowserSession, &other, now, KeyMismatch},
		{"proxy origin and nonce overlap", proof, required, BrowserSession, bound, now.Add(3 * time.Minute), ""},
		{"replay", proof, required, BrowserSession, bound, now.Add(3 * time.Minute), ReplayDetected},
		{"expired nonce", proof, required, BrowserSession, bound, now.Add(5 * time.Minute), StaleNonce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://internal.invalid"+path+"?query=1", nil)
			r.Header.Set("X-Forwarded-Host", "untrusted.invalid")
			if tc.header != "" {
				r.Header.Set("DPoP", tc.header)
			}
			decision, err := tc.gate.Check(r, tc.route, contract.Principal{}, tc.binding, consume, tc.when)
			if err != nil || decision.Reason != tc.want {
				t.Fatalf("decision %v, error %v, want %q", decision, err, tc.want)
			}
			w := httptest.NewRecorder()
			if decision.Apply(w) != (tc.want == "") || tc.want != "" && (w.Code != 401 || !strings.Contains(w.Body.String(), "DpopVerificationFailed")) {
				t.Fatalf("unexpected response %d %q", w.Code, w.Body.String())
			}
		})
	}
}
