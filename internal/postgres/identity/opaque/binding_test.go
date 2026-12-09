package opaque_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/dpop"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/opaque"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	pake "github.com/bytemare/opaque"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestOpaqueBoundIssuance drives the real OPAQUE registration/login crypto and
// a real PostgreSQL schema through the composed HTTP handler. It pins the
// positive path (KE3 thumbprint -> bound session row -> DPoP-protected /me)
// plus the narrow negatives that must not bind on a failed or proof-off login.
func TestOpaqueBoundIssuance(t *testing.T) {
	dsn := os.Getenv("OXI_OPAQUE_BIND_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set OXI_OPAQUE_BIND_TEST_DATABASE_URL to a fresh loopback r3u4bind_* database")
	}
	config, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if !net.ParseIP(config.ConnConfig.Host).IsLoopback() ||
		!strings.HasPrefix(config.ConnConfig.Database, "r3u4bind_") {
		t.Fatal("fixture requires a fresh loopback r3u4bind_* database")
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(pool.Close)
	var installed bool
	must(t, pool.QueryRow(t.Context(), `SELECT to_regnamespace('oxi_go') IS NOT NULL`).Scan(&installed))
	if installed {
		t.Fatal("fixture database must be fresh")
	}
	root := t.TempDir()
	must(t, migrations.Apply(t.Context(), pool, migrations.Paths{
		Objects: root + "/objects", Staging: root + "/stage", Archives: root + "/archives",
	}))

	store := core.Store{Pool: pool, BrowserIdentity: true, DPoPEnabled: true}
	const username, email, password = "r3u4-bound", "r3u4-bound@example.test", "r3u4-bound-synthetic-password"
	user, err := store.Setup(t.Context(), username, email, core.HashPassword(password, nil))
	must(t, err)
	principalSession, err := store.Login(t.Context(), username, password)
	must(t, err)

	setup := boundSetup(t)
	cfg := boundConfig(t, "opaque_only", setup)
	service, err := opaque.New(cfg, core.OpaqueIdentityStore{Store: store})
	must(t, err)
	boundRegister(t, service, principalSession.Principal, password)

	key, thumbprint := newBrowserKey(t)

	t.Run("required mode binds at issuance and accepts a matching proof", func(t *testing.T) {
		server, origin, _ := startBoundAuth(t, store, service, dpop.Required)
		client := newClient(t, server)
		res := boundHTTPLogin(t, client, origin, email, password, thumbprint.String())
		if res.StatusCode != http.StatusOK {
			t.Fatalf("bound OPAQUE login returned %d: %s", res.StatusCode, readBody(res))
		}
		nonce := cookieValue(res, dpop.NonceCookie)
		res.Body.Close()
		if nonce == "" {
			t.Fatal("bound login did not hand off a DPoP nonce cookie")
		}
		if got := countSessions(t, pool, user.ID, thumbprint.String()); got != 1 {
			t.Fatalf("bound session rows = %d, want 1", got)
		}
		if !envelopeMigrated(t, pool, user.ID) {
			t.Fatal("successful OPAQUE login did not mark the envelope migrated")
		}

		me := origin + "/api/auth/me"
		missing := getMe(t, client, me, "")
		if missing.StatusCode != http.StatusUnauthorized ||
			missing.Header.Get("WWW-Authenticate") != `DPoP error="use_dpop_nonce"` {
			t.Fatalf("bound session without proof returned %d, %q", missing.StatusCode, missing.Header.Get("WWW-Authenticate"))
		}
		missing.Body.Close()

		accepted := getMe(t, client, me, makeDPoPProof(t, key, http.MethodGet, me, nonce))
		if accepted.StatusCode != http.StatusOK {
			t.Fatalf("bound session with matching proof returned %d: %s", accepted.StatusCode, readBody(accepted))
		}
		var meBody struct {
			Full struct {
				User struct {
					ID string `json:"id"`
				} `json:"user"`
			} `json:"full"`
			DPoPBound bool `json:"is_dpop_bound"`
		}
		must(t, json.NewDecoder(accepted.Body).Decode(&meBody))
		accepted.Body.Close()
		if meBody.Full.User.ID != user.ID || !meBody.DPoPBound {
			t.Fatalf("me projection = %+v, want user %s bound", meBody, user.ID)
		}
	})

	t.Run("malformed thumbprint is rejected without issuing", func(t *testing.T) {
		server, origin, _ := startBoundAuth(t, store, service, dpop.Required)
		before := totalSessions(t, pool)
		res := boundHTTPLogin(t, newClient(t, server), origin, email, password, "not-a-thumbprint")
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("malformed thumbprint returned %d, want 400", res.StatusCode)
		}
		res.Body.Close()
		if after := totalSessions(t, pool); after != before {
			t.Fatalf("malformed thumbprint issued a session: %d -> %d", before, after)
		}
	})

	t.Run("proof off ignores a well-formed key and keeps the old rejection", func(t *testing.T) {
		server, origin, _ := startBoundAuth(t, store, service, dpop.Off)
		_, offThumbprint := newBrowserKey(t)
		client := newClient(t, server)
		res := boundHTTPLogin(t, client, origin, email, password, offThumbprint.String())
		if res.StatusCode != http.StatusOK {
			t.Fatalf("proof-off bound-shape login returned %d: %s", res.StatusCode, readBody(res))
		}
		res.Body.Close()
		if got := countSessions(t, pool, user.ID, offThumbprint.String()); got != 0 {
			t.Fatalf("proof-off login bound %d sessions", got)
		}
		me := getMe(t, client, origin+"/api/auth/me", "")
		if me.StatusCode != http.StatusOK {
			t.Fatalf("proof-off session returned %d", me.StatusCode)
		}
		me.Body.Close()

		before := totalSessions(t, pool)
		bad := boundHTTPLogin(t, newClient(t, server), origin, email, password, "bad")
		if bad.StatusCode != http.StatusUnauthorized {
			t.Fatalf("proof-off malformed key returned %d, want the pre-binding 401", bad.StatusCode)
		}
		bad.Body.Close()
		if after := totalSessions(t, pool); after != before {
			t.Fatalf("proof-off malformed key issued a session: %d -> %d", before, after)
		}
	})
}

func startBoundAuth(t *testing.T, store core.Store, service *opaque.Service, mode dpop.Mode) (*httptest.Server, string, *webbase.API) {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	origin := "https://" + server.Listener.Addr().String()
	var gate dpop.Gate
	if mode != dpop.Off {
		var key [32]byte
		_, _ = rand.Read(key[:])
		var err error
		gate, err = dpop.New(mode, origin, key)
		must(t, err)
	}
	api, err := webbase.New(store, "opaque-bound", origin)
	must(t, err)
	api.SetOpaqueMode(string(opaque.OpaqueOnly))
	api.SetDPoP(gate)
	mux := http.NewServeMux()
	api.Register(mux, http.NotFoundHandler())
	service.Register(mux, opaque.Browser{
		SameOrigin:   api.SameOrigin,
		Authenticate: api.AuthenticateUpload,
		DPoPDisabled: !gate.Enabled(dpop.BrowserSession),
		RespondSession: func(w http.ResponseWriter, r *http.Request, session opaque.Session) error {
			return api.PublishBrowserSession(w, r, core.Session{
				Principal: session.Principal, Token: session.Token, Refresh: session.Refresh,
				CSRF: session.CSRF, Expires: session.Expires,
			}, false)
		},
	})
	server.Config.Handler = mux
	server.StartTLS()
	t.Cleanup(server.Close)
	return server, origin, api
}

func newClient(t *testing.T, server *httptest.Server) *http.Client {
	t.Helper()
	client := server.Client()
	client.Jar, _ = cookiejar.New(nil)
	return client
}

func boundHTTPLogin(t *testing.T, client *http.Client, origin, identifier, password, jkt string) *http.Response {
	t.Helper()
	conf := pake.DefaultConfiguration()
	clientOPAQUE, err := conf.Client()
	must(t, err)
	ke1, err := clientOPAQUE.GenerateKE1([]byte(password))
	must(t, err)
	first := boundPost(t, client, origin, "/api/auth/opaque/login/ke1", map[string]string{
		"userIdentifier": identifier, "startLoginRequest": bound64(ke1.Serialize()),
	})
	if first.StatusCode != http.StatusOK {
		return first
	}
	var ke1Response struct {
		ExchangeID    string `json:"exchangeId"`
		LoginResponse string `json:"loginResponse"`
	}
	must(t, json.NewDecoder(first.Body).Decode(&ke1Response))
	first.Body.Close()
	ke2Bytes, err := base64.RawURLEncoding.DecodeString(ke1Response.LoginResponse)
	must(t, err)
	ke2, err := clientOPAQUE.Deserialize.KE2(ke2Bytes)
	must(t, err)
	ke3, _, _, err := clientOPAQUE.GenerateKE3(ke2, nil, nil)
	must(t, err)
	body := map[string]string{
		"exchangeId": ke1Response.ExchangeID, "finishLoginRequest": bound64(ke3.Serialize()),
	}
	if jkt != "" {
		body["dpopJkt"] = jkt
	}
	return boundPost(t, client, origin, "/api/auth/opaque/login/ke3", body)
}

func boundPost(t *testing.T, client *http.Client, origin, path string, body any) *http.Response {
	t.Helper()
	raw, err := json.Marshal(body)
	must(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, origin+path, bytes.NewReader(raw))
	must(t, err)
	request.Header.Set("Origin", origin)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	must(t, err)
	return response
}

func getMe(t *testing.T, client *http.Client, target, proof string) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	must(t, err)
	if proof != "" {
		request.Header.Set("DPoP", proof)
	}
	response, err := client.Do(request)
	must(t, err)
	return response
}

func boundRegister(t *testing.T, service *opaque.Service, p contract.Principal, password string) {
	t.Helper()
	conf := pake.DefaultConfiguration()
	client, err := conf.Client()
	must(t, err)
	registration, err := client.RegistrationInit([]byte(password))
	must(t, err)
	response, err := service.RegisterStart(t.Context(), p, registration.Serialize())
	must(t, err)
	parsed, err := client.Deserialize.RegistrationResponse(response)
	must(t, err)
	record, _, err := client.RegistrationFinalize(parsed, nil, nil)
	must(t, err)
	must(t, service.RegisterFinish(t.Context(), p, record.Serialize(), opaque.Suite, nil, nil, nil))
}

func boundSetup(t *testing.T) string {
	t.Helper()
	conf := pake.DefaultConfiguration()
	seed := conf.GenerateOPRFSeed()
	key, _ := conf.KeyGen()
	dummy, _ := conf.KeyGen()
	setup := append(append(append([]byte{}, seed...), key.Encode()...), dummy.Encode()...)
	if len(setup) != 128 {
		t.Fatalf("generated server setup = %d bytes, want 128", len(setup))
	}
	return base64.StdEncoding.EncodeToString(setup)
}

func boundConfig(t *testing.T, mode, setup string) opaque.Config {
	t.Helper()
	values := map[string]string{
		"OXICLOUD_AUTH_OPAQUE_MODE":           mode,
		"OXICLOUD_AUTH_OPAQUE_SERVER_SETUP":   setup,
		"OXICLOUD_AUTH_OPAQUE_KSF_MEMORY_KIB": "8192",
	}
	config, err := opaque.LoadConfig(func(key string) string { return values[key] }, true)
	must(t, err)
	return config
}

func newBrowserKey(t *testing.T) (*ecdsa.PrivateKey, dpop.Thumbprint) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	x := key.PublicKey.X.FillBytes(make([]byte, 32))
	y := key.PublicKey.Y.FillBytes(make([]byte, 32))
	canonical := `{"crv":"P-256","kty":"EC","x":"` + bound64(x) + `","y":"` + bound64(y) + `"}`
	return key, dpop.Thumbprint(sha256.Sum256([]byte(canonical)))
}

func makeDPoPProof(t *testing.T, key *ecdsa.PrivateKey, method, target, nonce string) string {
	t.Helper()
	x := key.PublicKey.X.FillBytes(make([]byte, 32))
	y := key.PublicKey.Y.FillBytes(make([]byte, 32))
	header, err := json.Marshal(map[string]any{
		"typ": "dpop+jwt", "alg": "ES256",
		"jwk": map[string]string{"kty": "EC", "crv": "P-256", "x": bound64(x), "y": bound64(y)},
	})
	must(t, err)
	var id [16]byte
	_, _ = rand.Read(id[:])
	claims, err := json.Marshal(map[string]any{
		"htm": method, "htu": target, "iat": time.Now().Unix(), "jti": bound64(id[:]), "nonce": nonce,
	})
	must(t, err)
	signed := bound64(header) + "." + bound64(claims)
	digest := sha256.Sum256([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	must(t, err)
	signature := append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	return signed + "." + bound64(signature)
}

func bound64(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

func countSessions(t *testing.T, pool *pgxpool.Pool, userID, jkt string) int {
	t.Helper()
	var count int
	must(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM oxi_go.sessions WHERE user_id=$1 AND dpop_jkt=$2`, userID, jkt).Scan(&count))
	return count
}

func totalSessions(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	must(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM oxi_go.sessions`).Scan(&count))
	return count
}

func envelopeMigrated(t *testing.T, pool *pgxpool.Pool, userID string) bool {
	t.Helper()
	var migrated bool
	must(t, pool.QueryRow(t.Context(), `SELECT migrated FROM oxi_go.opaque_envelopes WHERE user_id=$1`, userID).Scan(&migrated))
	return migrated
}

func cookieValue(response *http.Response, name string) string {
	for _, cookie := range response.Cookies() {
		if cookie.Name == name {
			return cookie.Value
		}
	}
	return ""
}

func readBody(response *http.Response) string {
	body, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
	_ = response.Body.Close()
	return string(body)
}
