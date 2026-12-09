package dpop_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/dpop"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgidentity "github.com/AtalayaLabs/OxiCloud/internal/postgres/identity"
	pgdpop "github.com/AtalayaLabs/OxiCloud/internal/postgres/identity/dpop"
	pgnotifications "github.com/AtalayaLabs/OxiCloud/internal/postgres/notifications"
	pgoperations "github.com/AtalayaLabs/OxiCloud/internal/postgres/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/realtime"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5/pgxpool"
)

const user, password = "r3u5-owner", "r3u5-synthetic-password"

func TestBrowserDPoP(t *testing.T) {
	dsn := os.Getenv("OXI_DPOP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set OXI_DPOP_TEST_DATABASE_URL to an empty loopback r3u5_* database")
	}
	config, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if !net.ParseIP(config.ConnConfig.Host).IsLoopback() || !strings.HasPrefix(config.ConnConfig.Database, "r3u5_") || len(config.ConnConfig.Fallbacks) != 0 {
		t.Fatal("fixture requires a dedicated loopback database with sslmode=disable")
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(pool.Close)
	var installed bool
	must(t, pool.QueryRow(t.Context(), `SELECT to_regnamespace('oxi_go') IS NOT NULL`).Scan(&installed))
	if installed {
		t.Fatal("fixture requires an empty database")
	}
	schema, err := os.ReadFile("../../migrations/core.sql")
	must(t, err)
	for _, ddl := range []string{string(schema), pgidentity.SchemaSQL, pgdpop.SchemaSQL, pgoperations.Schema, pgnotifications.SchemaSQL} {
		_, err = pool.Exec(t.Context(), ddl)
		must(t, err)
	}
	store := core.Store{Pool: pool, BrowserIdentity: true}
	_, err = store.Setup(t.Context(), user, user+"@example.invalid", core.HashPassword(password, nil))
	must(t, err)
	t.Run("one immutable binding for the same pair of cookies", func(t *testing.T) {
		first, err := store.Login(t.Context(), user, password)
		must(t, err)
		second, err := store.Login(t.Context(), user, password)
		must(t, err)
		thumbprint := dpop.Thumbprint{1}
		if err := store.BindDPoPSession(t.Context(), first.Principal, second.Refresh, thumbprint); !errors.Is(err, core.ErrSession) {
			t.Fatalf("mixed cookies returned %v", err)
		}
		results := make(chan error, 2)
		for range 2 {
			go func() { results <- store.BindDPoPSession(t.Context(), first.Principal, first.Refresh, thumbprint) }()
		}
		a, b := <-results, <-results
		if !(a == nil && errors.Is(b, dpop.ErrAlreadyBound) || b == nil && errors.Is(a, dpop.ErrAlreadyBound)) {
			t.Fatalf("concurrent binds returned %v and %v", a, b)
		}
		var persisted string
		must(t, pool.QueryRow(t.Context(), `SELECT dpop_jkt FROM oxi_go.sessions WHERE id=$1`, first.Principal.SessionID).Scan(&persisted))
		if persisted != thumbprint.String() {
			t.Fatal("stored binding differs from first successful bind")
		}
	})
	assets := os.Getenv("OXI_DPOP_BROWSER_ASSETS")
	off := serveFixture(t, store, dpop.Off, assets)
	required := serveFixture(t, store, dpop.Required, assets)
	opportunistic := serveFixture(t, store, dpop.Opportunistic, assets)
	for _, tc := range []struct {
		name      string
		server    *httptest.Server
		status    int
		wantNonce bool
	}{
		{"off preserves cookie and ignores DPoP", off, 200, false},
		{"required keeps unbound clients", required, 401, true},
		{"opportunistic validates supplied proofs", opportunistic, 401, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := tc.server.Client()
			client.Jar, _ = cookiejar.New(nil)
			login := request(t, client, tc.server.URL, "POST", "/api/auth/login", map[string]string{"username": user, "password": password}, "")
			if login.StatusCode != 200 || (cookieFrom(login, dpop.NonceCookie) != nil) != tc.wantNonce {
				t.Fatalf("login status %d, nonce presence mismatch", login.StatusCode)
			}
			if response := request(t, client, tc.server.URL, "GET", "/api/auth/me", nil, ""); response.StatusCode != 200 {
				t.Fatalf("unbound session returned %d", response.StatusCode)
			}
			if response := request(t, client, tc.server.URL, "GET", "/api/auth/me", nil, "malformed"); response.StatusCode != tc.status {
				t.Fatalf("malformed proof returned %d, want %d", response.StatusCode, tc.status)
			}
			if response := request(t, client, tc.server.URL, "POST", "/api/auth/refresh", map[string]string{}, ""); response.StatusCode != 200 {
				t.Fatalf("unbound refresh returned %d", response.StatusCode)
			}
			if response := request(t, client, tc.server.URL, "POST", "/api/auth/logout", map[string]string{}, ""); response.StatusCode != 204 {
				t.Fatalf("unbound logout returned %d", response.StatusCode)
			}
		})
	}
	t.Run("pending recovery still checks browser proof", func(t *testing.T) {
		client := required.Client()
		client.Jar, _ = cookiejar.New(nil)
		input := map[string]string{"username": user, "password": password, "dpop_jkt": (dpop.Thumbprint{2}).String()}
		if response := request(t, client, required.URL, "POST", "/api/auth/login", input, ""); response.StatusCode != 200 {
			t.Fatalf("bound login returned %d", response.StatusCode)
		}
		_, err := pool.Exec(t.Context(), `UPDATE oxi_go.users SET force_password_change=true WHERE username=$1`, user)
		must(t, err)
		defer func() {
			_, err := pool.Exec(t.Context(), `UPDATE oxi_go.users SET force_password_change=false WHERE username=$1`, user)
			must(t, err)
		}()
		response := request(t, client, required.URL, "PUT", "/api/auth/change-password", map[string]string{}, "")
		if response.StatusCode != 401 || response.Header.Get("WWW-Authenticate") != `DPoP error="use_dpop_nonce"` {
			t.Fatalf("password recovery bypassed its proof gate, status %d", response.StatusCode)
		}
	})
	if assets == "" {
		t.Log("browser run requires OXI_DPOP_BROWSER_ASSETS")
		return
	}
	fingerprint := sha256.Sum256(required.Certificate().RawSubjectPublicKeyInfo)
	cmd := exec.CommandContext(t.Context(), "node", filepath.Join(assets, "browser.cjs"), required.URL, opportunistic.URL,
		base64.StdEncoding.EncodeToString(fingerprint[:]))
	output, err := cmd.CombinedOutput()
	t.Logf("%s", output)
	must(t, err)
	var count int
	must(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM oxi_go.dpop_replay`).Scan(&count))
	if count < 5 {
		t.Fatalf("expected persisted browser proof uses, got %d", count)
	}
	_, err = pool.Exec(t.Context(), `INSERT INTO oxi_go.dpop_replay VALUES(decode(repeat('12',32),'hex'), statement_timestamp() - interval '1 minute')`)
	must(t, err)
	deleted, err := pgdpop.PruneExpired(t.Context(), pool)
	must(t, err)
	if deleted != 1 {
		t.Fatalf("pruned %d rows, want one expired row", deleted)
	}
}

func serveFixture(t *testing.T, store core.Store, mode dpop.Mode, assets string) *httptest.Server {
	t.Helper()
	var key [32]byte
	rand.Read(key[:])
	proxy := httptest.NewUnstartedServer(nil)
	origin := "https://" + proxy.Listener.Addr().String()
	gate, err := dpop.New(mode, origin, key)
	must(t, err)
	api, err := webbase.New(store, "dpop-fixture", origin)
	must(t, err)
	base := http.NewServeMux()
	api.Register(base, http.NotFoundHandler())
	mux := http.NewServeMux()
	mux.Handle("/", base)
	if assets != "" {
		for _, asset := range []string{"fixture.html", "fixture.js", "service-worker.js"} {
			mux.HandleFunc("GET /"+asset, func(w http.ResponseWriter, r *http.Request) {
				http.ServeFile(w, r, filepath.Join(assets, asset))
			})
		}
	}
	mux.HandleFunc("POST /api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Thumbprint string `json:"dpop_jkt"`
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if err != nil || json.Unmarshal(body, &input) != nil {
			w.WriteHeader(400)
			return
		}
		var thumbprint dpop.Thumbprint
		if input.Thumbprint != "" && gate.Enabled(dpop.BrowserSession) {
			thumbprint, err = dpop.ParseThumbprint(input.Thumbprint)
			if err != nil {
				w.WriteHeader(400)
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		captured := httptest.NewRecorder()
		base.ServeHTTP(captured, r)
		res := captured.Result()
		defer res.Body.Close()
		if res.StatusCode == 200 && gate.Enabled(dpop.BrowserSession) {
			if input.Thumbprint != "" {
				p, _, err := store.Resolve(r.Context(), cookieFrom(res, "oxicloud_session").Value, false)
				if err != nil || store.BindDPoPSession(r.Context(), p, cookieFrom(res, "oxicloud_refresh").Value, thumbprint) != nil {
					w.WriteHeader(500)
					return
				}
			}
			http.SetCookie(w, gate.LoginNonceCookie(time.Now()))
		}
		for name, values := range res.Header {
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	})
	protect := func(route dpop.Route, action http.Handler) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var p contract.Principal
			var err error
			var passwordPending bool
			if route == dpop.BrowserRefresh {
				var expected []byte
				p, expected, err = store.Resolve(r.Context(), cookieValue(r, "oxicloud_refresh"), true)
				if err == nil {
					csrf := r.Header.Get("X-CSRF-Token")
					digest := core.DigestToken(csrf)
					if !api.SameOrigin(r) || len(csrf) != 64 || subtle.ConstantTimeCompare([]byte(cookieValue(r, "oxicloud_csrf")), []byte(csrf)) != 1 || subtle.ConstantTimeCompare(digest[:], expected) != 1 {
						w.WriteHeader(403)
						return
					}
				}
			} else {
				p, err = api.AuthenticateUpload(r, r.Method != "GET" && r.Method != "HEAD")
				passwordPending = errors.Is(err, upload.ErrPasswordPending)
			}
			if err != nil && !passwordPending {
				w.WriteHeader(401)
				return
			}
			decision, err := store.CheckDPoP(r, p, gate, route, nil)
			if err != nil {
				status := 503
				if errors.Is(err, core.ErrSession) {
					status = 401
				}
				w.WriteHeader(status)
				return
			}
			if decision.Apply(w) {
				if passwordPending {
					w.WriteHeader(403)
					return
				}
				action.ServeHTTP(w, r)
			}
		}
	}
	mux.HandleFunc("GET /api/auth/me", protect(dpop.BrowserSession, base))
	mux.HandleFunc("POST /api/auth/refresh", protect(dpop.BrowserRefresh, base))
	mux.HandleFunc("POST /api/auth/logout", protect(dpop.BrowserRefresh, base))
	identityMux := http.NewServeMux()
	identity.Register(identityMux, core.IdentityStore{Store: store}, api.AuthenticateUpload, nil)
	mux.HandleFunc("PUT /api/auth/change-password", protect(dpop.BrowserSession, identityMux))
	mux.HandleFunc("GET /api/worker-check", protect(dpop.BrowserSession, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/gif")
		w.Header().Set("Cache-Control", "no-store")
		gif, _ := base64.StdEncoding.DecodeString("R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7")
		_, _ = w.Write(gif)
	})))
	rtMux := http.NewServeMux()
	hub := realtime.NewHub()
	hub.SetListening(true)
	t.Cleanup(hub.DisconnectAll)
	realtime.Service{Backend: core.RealtimeStore{Store: store}, Hub: hub,
		Authenticate: api.AuthenticateUpload, Origin: api.SameOrigin}.Register(rtMux)
	mux.HandleFunc("POST /api/rt/ticket", protect(dpop.BrowserSession, rtMux))
	mux.Handle("GET /api/rt/ws", rtMux)
	mux.HandleFunc("POST /fixture/expire", func(w http.ResponseWriter, r *http.Request) {
		p, err := api.AuthenticateUpload(r, true)
		if err == nil {
			if r.URL.Query().Get("session") == "true" {
				_, err = store.Pool.Exec(r.Context(), `UPDATE oxi_go.sessions SET expires_at=statement_timestamp()-interval '1 second' WHERE id=$1`, p.SessionID)
			} else {
				_, err = store.Pool.Exec(r.Context(), `UPDATE oxi_go.sessions SET access_expires_at=statement_timestamp()-interval '1 second' WHERE id=$1`, p.SessionID)
			}
		}
		if err != nil {
			w.WriteHeader(403)
			return
		}
		w.WriteHeader(204)
	})
	upstream := httptest.NewServer(mux)
	t.Cleanup(upstream.Close)
	upstreamURL, err := url.Parse(upstream.URL)
	must(t, err)
	reverse := httputil.NewSingleHostReverseProxy(upstreamURL)
	direct := reverse.Director
	reverse.Director = func(r *http.Request) {
		direct(r)
		r.Host = upstreamURL.Host
		r.Header.Set("X-Forwarded-Host", "untrusted.invalid")
		r.Header.Set("X-Forwarded-Proto", "http")
	}
	proxy.Config.Handler = reverse
	proxy.StartTLS()
	t.Cleanup(proxy.Close)
	return proxy
}

func cookieValue(r *http.Request, name string) string {
	if cookie, err := r.Cookie(name); err == nil {
		return cookie.Value
	}
	return ""
}

func cookieFrom(response *http.Response, name string) *http.Cookie {
	for _, cookie := range response.Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}

func request(t *testing.T, client *http.Client, origin, method, path string, input any, proof string) *http.Response {
	t.Helper()
	body, err := json.Marshal(input)
	must(t, err)
	r, err := http.NewRequestWithContext(t.Context(), method, origin+path, bytes.NewReader(body))
	must(t, err)
	if method != "GET" && method != "HEAD" {
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		for _, cookie := range client.Jar.Cookies(r.URL) {
			if cookie.Name == "oxicloud_csrf" {
				r.Header.Set("X-CSRF-Token", cookie.Value)
			}
		}
	}
	if proof != "" {
		r.Header.Set("DPoP", proof)
	}
	res, err := client.Do(r)
	must(t, err)
	_, err = io.Copy(io.Discard, res.Body)
	must(t, err)
	must(t, res.Body.Close())
	return res
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
