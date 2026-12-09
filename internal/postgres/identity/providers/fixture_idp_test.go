package providers_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"
)

type identityChoice struct{ subject, email, sid, mode string }
type fixtureProof struct {
	choice                     identityChoice
	nonce, challenge, redirect string
}

type localIDP struct {
	*httptest.Server
	key            *rsa.PrivateKey
	signer         jose.Signer
	mu             sync.Mutex
	choices        chan identityChoice
	codes          map[string]fixtureProof
	client, secret string
}

func startIDP(t *testing.T) *localIDP {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	public := jose.JSONWebKey{Key: &key.PublicKey, KeyID: "fixture-key", Algorithm: string(jose.RS256), Use: "sig"}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithHeader("kid", public.KeyID))
	must(t, err)
	p := &localIDP{key: key, signer: signer, choices: make(chan identityChoice, 1), codes: map[string]fixtureProof{}, client: "provider-browser", secret: providers.NewToken()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{public}})
	})
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		redirect, err := url.Parse(q.Get("redirect_uri"))
		if err != nil || redirect.Scheme != "http" || redirect.Hostname() != "127.0.0.1" || redirect.RawQuery != "" ||
			redirect.Path != "/api/auth/oidc/callback" || q.Get("client_id") != p.client ||
			q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" {
			w.WriteHeader(400)
			return
		}
		var selection identityChoice
		select {
		case selection = <-p.choices:
		default:
			w.WriteHeader(400)
			return
		}
		code := providers.NewToken()
		p.mu.Lock()
		p.codes[code] = fixtureProof{selection, q.Get("nonce"), q.Get("code_challenge"), redirect.String()}
		p.mu.Unlock()
		redirect.RawQuery = url.Values{"state": {q.Get("state")}, "code": {code}}.Encode()
		http.Redirect(w, r, redirect.String(), 302)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if r.ParseForm() != nil {
			w.WriteHeader(400)
			return
		}
		client, secret, _ := r.BasicAuth()
		if client != p.client || secret != p.secret {
			w.WriteHeader(401)
			return
		}
		code := r.PostForm.Get("code")
		p.mu.Lock()
		proof, ok := p.codes[code]
		delete(p.codes, code)
		p.mu.Unlock()
		if !ok || oauth2.S256ChallengeFromVerifier(r.PostForm.Get("code_verifier")) != proof.challenge ||
			r.PostForm.Get("redirect_uri") != proof.redirect {
			sendJSON(w, 400, map[string]string{"error": "invalid_grant"})
			return
		}
		issuer, audience := p.URL, p.client
		now := time.Now().UTC()
		expiry := now.Add(5 * time.Minute)
		switch proof.choice.mode {
		case "wrong-issuer":
			issuer = "https://wrong.example.invalid"
		case "wrong-audience":
			audience = "another-client"
		case "wrong-nonce":
			proof.nonce = "unexpected"
		case "expired-id":
			expiry = now.Add(-time.Minute)
		}
		raw, err := jwt.Signed(p.signer).Claims(jwt.Claims{Issuer: issuer, Subject: proof.choice.subject, Audience: jwt.Audience{audience},
			IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(expiry)}).Claims(map[string]any{
			"nonce": proof.nonce, "sid": proof.choice.sid, "email": proof.choice.email, "email_verified": proof.choice.mode != "unverified",
		}).Serialize()
		if err != nil {
			w.WriteHeader(500)
			return
		}
		sendJSON(w, 200, map[string]string{"access_token": providers.NewToken(), "token_type": "Bearer", "id_token": raw})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func (p *localIDP) logout(t *testing.T, subject, sid string) string {
	raw, err := jwt.Signed(p.signer).Claims(jwt.Claims{Issuer: p.URL, Subject: subject, Audience: jwt.Audience{p.client},
		IssuedAt: jwt.NewNumericDate(time.Now()), ID: providers.NewToken()}).Claims(map[string]any{
		"sid": sid, "events": map[string]any{"http://schemas.openid.net/event/backchannel-logout": map[string]any{}},
	}).Serialize()
	must(t, err)
	return raw
}

func sendJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
