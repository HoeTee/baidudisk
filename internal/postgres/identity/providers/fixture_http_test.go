package providers_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgproviders "github.com/AtalayaLabs/OxiCloud/internal/postgres/identity/providers"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type mailboxFixture struct{ messages chan string }

func (m mailboxFixture) EnqueueSignIn(_ context.Context, _ string, link string) error {
	select {
	case m.messages <- link:
		return nil
	default:
		return providers.ErrBusy
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		var e *url.Error
		if errors.As(err, &e) {
			t.Fatalf("local HTTP %s failed: %T", e.Op, e.Err)
		}
		t.Fatal(err)
	}
}

type browserClient struct {
	*testing.T
	client *http.Client
	base   *url.URL
}

func newClient(t *testing.T, origin string) browserClient {
	jar, err := cookiejar.New(nil)
	must(t, err)
	base, err := url.Parse(origin)
	must(t, err)
	return browserClient{t, &http.Client{Jar: jar, Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, base}
}
func (b browserClient) request(method, path string, body any, status int) (http.Header, []byte) {
	b.Helper()
	target, err := b.base.Parse(path)
	must(b.T, err)
	var data []byte
	content := "application/json"
	switch value := body.(type) {
	case nil:
	case url.Values:
		data = []byte(value.Encode())
		content = "application/x-www-form-urlencoded"
	default:
		data, err = json.Marshal(value)
		must(b.T, err)
	}
	req, err := http.NewRequestWithContext(b.Context(), method, target.String(), bytes.NewReader(data))
	must(b.T, err)
	req.Header.Set("Content-Type", content)
	if method != "GET" {
		req.Header.Set("Origin", b.base.String())
	}
	for _, cookie := range b.client.Jar.Cookies(b.base) {
		if cookie.Name == "oxicloud_csrf" {
			req.Header.Set("X-CSRF-Token", cookie.Value)
		}
	}
	r, err := b.client.Do(req)
	must(b.T, err)
	defer r.Body.Close()
	result, err := io.ReadAll(r.Body)
	must(b.T, err)
	if r.StatusCode != status {
		b.Fatalf("fixture %s %s returned %d, want %d", method, target.Path, r.StatusCode, status)
	}
	return r.Header, result
}

func fixtureCookie(r *http.Request, name string) string {
	c, e := r.Cookie(name)
	if e != nil {
		return ""
	}
	return c.Value
}

func fixtureAuth(store core.ProviderStore, base *webbase.API, r *http.Request, mutation, refresh bool) (contract.Principal, error) {
	name := "oxicloud_session"
	if refresh {
		name = "oxicloud_refresh"
	}
	principal, csrf, err := store.Resolve(r.Context(), fixtureCookie(r, name), refresh)
	if err != nil {
		return principal, identity.ErrSession
	}
	if mutation {
		received := r.Header.Get("X-CSRF-Token")
		digest := core.DigestToken(received)
		if !base.SameOrigin(r) || subtle.ConstantTimeCompare(csrf, digest[:]) != 1 ||
			subtle.ConstantTimeCompare([]byte(fixtureCookie(r, "oxicloud_csrf")), []byte(received)) != 1 {
			return contract.Principal{}, identity.ErrDenied
		}
	}
	return principal, nil
}

func fixtureCookies(w http.ResponseWriter, session core.Session) {
	for _, entry := range []struct {
		name, value, path string
		until             time.Time
		private           bool
	}{
		{"oxicloud_session", session.Token, "/", time.Now().Add(core.AccessSeconds * time.Second), true},
		{"oxicloud_refresh", session.Refresh, "/api/auth", session.Expires, true},
		{"oxicloud_csrf", session.CSRF, "/", session.Expires, false},
	} {
		http.SetCookie(w, &http.Cookie{Name: entry.name, Value: entry.value, Path: entry.path, Expires: entry.until, HttpOnly: entry.private, SameSite: http.SameSiteStrictMode})
	}
}

type grantFixture struct {
	store   core.ProviderStore
	objects *objectstore.Local
}

func (g grantFixture) serve(w http.ResponseWriter, r *http.Request, p contract.Principal, grantOnly bool) {
	id := contract.FileID(r.PathValue("id"))
	if !upload.IsUUID(string(id)) {
		w.WriteHeader(404)
		return
	}
	pin := core.NewID()
	var version contract.Version
	err := pgx.BeginFunc(r.Context(), g.store.Pool, func(tx pgx.Tx) error {
		var err error
		if grantOnly {
			err = g.store.BeginExternalOriginal(r.Context(), tx, p, id)
		} else {
			err = g.store.Store.BeginRead(r.Context(), tx, p)
		}
		if err != nil {
			return err
		}
		version, _, err = g.store.Store.CaptureOriginal(r.Context(), tx, p, id, pin)
		return err
	})
	switch {
	case errors.Is(err, download.ErrNotFound):
		w.WriteHeader(404)
		return
	case errors.Is(err, download.ErrForbidden), errors.Is(err, download.ErrPasswordPending):
		w.WriteHeader(403)
		return
	case err != nil:
		w.WriteHeader(500)
		return
	}
	defer func() {
		_ = pgx.BeginFunc(context.WithoutCancel(r.Context()), g.store.Pool, func(tx pgx.Tx) error {
			return g.store.Store.ReleaseOriginal(context.WithoutCancel(r.Context()), tx, pin)
		})
	}()
	f, err := g.objects.Open(r.Context(), version.Object)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	defer f.Close()
	_, _ = io.Copy(w, f)
}

func fixtureServer(t *testing.T, store core.ProviderStore, idp *localIDP, mail mailboxFixture, objects *objectstore.Local) *httptest.Server {
	t.Helper()
	product := http.NewServeMux()
	baseMux := http.NewServeMux()
	base, err := webbase.New(store.Store, "r3u3-provider-fixture", "")
	must(t, err)
	base.SetR3Capabilities(webbase.R3Capabilities{RegistrationEnabled: store.Lifecycle.RegistrationEnabled})
	base.Register(baseMux, http.NewServeMux())
	base.RegisterAdminDashboard(baseMux, *store.Lifecycle, func() int { return 0 })
	server := httptest.NewUnstartedServer(product)
	origin := "http://" + server.Listener.Addr().String()
	var OIDC *providers.OIDC
	var transport providers.Mailer
	if store.OIDCIssuer != "" {
		OIDC, err = providers.NewOIDC(t.Context(), providers.OIDCConfig{Issuer: idp.URL, ClientID: idp.client, ClientSecret: idp.secret, Name: "Local Fixture IdP",
			RedirectURL: origin + "/api/auth/oidc/callback", Scopes: []string{"email"}}, nil, true)
		must(t, err)
	}
	if store.MailEnabled {
		transport = mail
	}
	auth := func(r *http.Request, mutation bool) (contract.Principal, error) {
		return fixtureAuth(store, base, r, mutation, false)
	}
	baseAuth := func(r *http.Request, mutation bool) (contract.Principal, error) {
		if p, e := auth(r, mutation); e == nil && p.Kind == contract.ExternalUser {
			return p, nil
		}
		return base.AuthenticateUpload(r, mutation)
	}
	identity.RegisterLifecycle(baseMux, *store.Lifecycle, baseAuth, base.SameOrigin)
	identity.Register(baseMux, core.IdentityStore{Store: store.Store}, baseAuth, []string{"en"})
	product.Handle("/", baseMux)
	product.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		record := httptest.NewRecorder()
		baseMux.ServeHTTP(record, r)
		var config map[string]any
		if record.Code != 200 || json.Unmarshal(record.Body.Bytes(), &config) != nil {
			w.WriteHeader(500)
			return
		}
		methods := config["auth"].(map[string]any)
		issuer := []map[string]string{}
		if OIDC != nil {
			issuer = append(issuer, map[string]string{"issuer": OIDC.Issuer(), "provider_name": OIDC.Name(), "authorize_endpoint": "/api/auth/oidc/authorize"})
		}
		methods["oidc"] = map[string]any{"enabled": OIDC != nil, "providers": issuer}
		methods["magic_link"] = map[string]bool{"enabled": transport != nil}
		features := config["features"].(map[string]any)
		features["oidc"], features["magic_link"] = OIDC != nil, transport != nil
		sendJSON(w, 200, config)
	})
	browser := providers.Browser[core.Session]{Store: store, OIDC: OIDC, Mail: transport, PublicURL: origin, SameOrigin: base.SameOrigin,
		Authenticate: auth, OptionalCurrent: func(r *http.Request) contract.UserID {
			p, _, _ := store.Resolve(r.Context(), fixtureCookie(r, "oxicloud_session"), false)
			if p.UserID == "" {
				p, _, _ = store.Resolve(r.Context(), fixtureCookie(r, "oxicloud_refresh"), true)
			}
			return p.UserID
		},
		Publish: func(w http.ResponseWriter, r *http.Request, session core.Session, fromMail bool) {
			me, err := store.ProviderSelf(r.Context(), session.Principal)
			if err != nil {
				w.WriteHeader(500)
				return
			}
			fixtureCookies(w, session)
			if fromMail {
				target := "/files"
				if me.Full.User.External {
					target = "/shared-with-me"
				}
				http.Redirect(w, r, target, 302)
				return
			}
			sendJSON(w, 200, map[string]any{"user": me, "access_token": "", "refresh_token": "", "token_type": "Bearer", "expires_in": core.AccessSeconds,
				"force_password_change": me.PasswordPending})
		},
		Settings: &providers.Settings{
			Read: func(context.Context) (providers.OIDCSettings, error) {
				return providers.OIDCSettings{Issuer: store.OIDCIssuer, ClientID: idp.client, SecretSet: OIDC != nil, ProviderName: "Local Fixture IdP",
					EnvOverrides: []string{"issuer_url", "client_id", "client_secret"}}, nil
			},
			Validate: func(ctx context.Context, issuer string) (providers.Discovery, error) {
				if issuer != idp.URL {
					return providers.Discovery{}, providers.ErrInvalid
				}
				return providers.Discover(ctx, issuer, nil, true)
			},
		},
	}
	must(t, browser.Register(product))
	product.HandleFunc("GET /api/auth/me", func(w http.ResponseWriter, r *http.Request) {
		principal, err := auth(r, false)
		if err != nil {
			w.WriteHeader(401)
			return
		}
		profile, err := store.ProviderSelf(r.Context(), principal)
		if err != nil {
			w.WriteHeader(401)
			return
		}
		sendJSON(w, 200, profile)
	})
	for _, route := range []string{"refresh", "logout"} {
		product.HandleFunc("POST /api/auth/"+route, func(w http.ResponseWriter, r *http.Request) {
			p, err := fixtureAuth(store, base, r, true, true)
			if err != nil {
				w.WriteHeader(401)
				return
			}
			expires, err := store.Renew(r.Context(), p, route == "logout")
			if err != nil {
				w.WriteHeader(401)
				return
			}
			if route == "logout" {
				w.WriteHeader(204)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "oxicloud_session", Value: core.AccessToken(fixtureCookie(r, "oxicloud_refresh")), Path: "/",
				Expires: expires, HttpOnly: true, SameSite: http.SameSiteStrictMode})
			sendJSON(w, 200, map[string]bool{"ok": true})
		})
	}
	product.HandleFunc("POST /api/auth/upgrade-to-internal", func(w http.ResponseWriter, r *http.Request) {
		p, err := auth(r, true)
		if err != nil {
			w.WriteHeader(401)
			return
		}
		if p.Kind != contract.ExternalUser {
			baseMux.ServeHTTP(w, r)
			return
		}
		var input struct{ Password string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input) != nil {
			w.WriteHeader(400)
			return
		}
		result, err := store.UpgradeExternal(r.Context(), p, input.Password)
		var denial *identity.LifecycleError
		if errors.As(err, &denial) {
			w.WriteHeader(denial.Status)
			return
		}
		if err != nil {
			w.WriteHeader(403)
			return
		}
		sendJSON(w, 200, result)
	})
	grant := grantFixture{store, objects}
	for _, route := range []string{"GET /api/files/{id}", "GET /fixture/grant/{id}"} {
		product.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			var p contract.Principal
			var err error
			if strings.Contains(route, "fixture") {
				p, err = auth(r, false)
			} else {
				p, err = base.AuthenticateDownload(r, false)
				if err != nil {
					p, err = auth(r, false)
				}
			}
			if err != nil {
				w.WriteHeader(401)
				return
			}
			grant.serve(w, r, p, strings.Contains(route, "fixture"))
		})
	}
	if spa := os.Getenv("OXI_PROVIDER_TEST_SPA"); spa != "" {
		assets := http.FileServer(http.Dir(spa))
		product.Handle("GET /_app/", assets)
		product.Handle("GET /locales/", assets)
		for _, path := range []string{"/login", "/profile", "/files", "/admin", "/admin/authentication", "/admin/oidc", "/shared-with-me"} {
			product.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
				http.ServeFile(w, r, filepath.Join(spa, "index.html"))
			})
		}
	} else {
		for _, path := range []string{"/login", "/profile", "/files", "/admin", "/admin/authentication", "/admin/oidc", "/shared-with-me"} {
			product.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = io.WriteString(w, "<!doctype html><title>Browser provider fixture</title>")
			})
		}
	}
	server.Start()
	t.Cleanup(server.Close)
	return server
}

func providerPool(t *testing.T) (*pgxpool.Pool, migrations.Paths) {
	t.Helper()
	raw := os.Getenv("OXI_PROVIDER_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set OXI_PROVIDER_TEST_DATABASE_URL for a fresh dedicated r3u3 database")
	}
	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		t.Fatal("invalid local PostgreSQL fixture configuration")
	}
	ip := net.ParseIP(cfg.ConnConfig.Host)
	if ip == nil || !ip.IsLoopback() || !strings.HasPrefix(cfg.ConnConfig.Database, "r3u3_") || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("requires a dedicated r3u3_ database on a loopback IP")
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(pool.Close)
	var exists bool
	must(t, pool.QueryRow(t.Context(), `SELECT to_regnamespace('oxi_go') IS NOT NULL`).Scan(&exists))
	if exists {
		t.Fatal("the provider fixture requires a fresh database")
	}
	root := t.TempDir()
	paths := migrations.Paths{Objects: filepath.Join(root, "objects"), Staging: filepath.Join(root, "staging"), Archives: filepath.Join(root, "archives")}
	for _, p := range []string{paths.Objects, paths.Staging, paths.Archives} {
		must(t, os.Mkdir(p, 0700))
	}
	must(t, migrations.ApplyR3I3Fixture(t.Context(), pool, paths, false))
	must(t, pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, e := tx.Exec(t.Context(), pgproviders.SchemaSQL)
		return e
	}))
	return pool, paths
}

func seedFile(t *testing.T, pool *pgxpool.Pool, objects *objectstore.Local, owner, grantee string) (id, also string) {
	t.Helper()
	var drive, root string
	must(t, pool.QueryRow(t.Context(), `SELECT id,root_id FROM oxi_go.drives WHERE default_for=$1`, owner).Scan(&drive, &root))
	makeFile := func(name string, granted bool) string {
		id, version, ref := core.NewID(), core.NewID(), contract.ObjectRef{Backend: objectstore.Backend, Key: core.NewID()}
		hash := sha256.Sum256([]byte("provider-granted-original"))
		must(t, objects.Put(t.Context(), contract.ObjectSpec{Ref: ref, SizeBytes: 25, SHA256: hash}, strings.NewReader("provider-granted-original")))
		must(t, pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `INSERT INTO oxi_go.objects (backend,key,size,sha256) VALUES($1,$2,25,$3)`, ref.Backend, ref.Key, hash[:]); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `INSERT INTO oxi_go.nodes (id,drive_id,parent_id,kind,name,owner_id,current_version) VALUES($1,$2,$3,'file',$4,$5,$6)`,
				id, drive, root, name, owner, version); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `INSERT INTO oxi_go.versions(id,file_id,backend,object_key,mime) VALUES($1,$2,$3,$4,'text/plain')`, version, id, ref.Backend, ref.Key); err != nil {
				return err
			}
			if granted {
				_, err := tx.Exec(t.Context(), `INSERT INTO oxi_go.grants(id,node_id,user_id,level) VALUES($1,$2,$3,1)`, core.NewID(), id, grantee)
				return err
			}
			return nil
		}))
		return id
	}
	return makeFile("granted.txt", true), makeFile("denied.txt", false)
}

func runBrowser(t *testing.T, server, disabled *httptest.Server, idp *localIDP, mailbox mailboxFixture, choices identityChoice, ownerPassword string) {
	t.Helper()
	playwright := os.Getenv("OXI_PROVIDER_PLAYWRIGHT")
	if playwright == "" {
		t.Log("Playwright witness skipped: OXI_PROVIDER_PLAYWRIGHT is unset")
		return
	}
	idp.choices <- choices
	cmd := exec.CommandContext(t.Context(), "node", "browser_witness.cjs")
	cmd.Env = append(os.Environ(), "OXI_FIXTURE_BROWSER_ROOT="+t.TempDir(), "OXI_FIXTURE_ORIGIN="+server.URL, "OXI_FIXTURE_DISABLED="+disabled.URL, "OXI_FIXTURE_IDP="+idp.URL, "OXI_FIXTURE_OWNER_PASSWORD="+ownerPassword,
		"OXI_FIXTURE_MAIL_LINK="+(<-mailbox.messages))
	proof, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Playwright provider witness failed: %s", proof)
	}
	t.Logf("%s", strings.TrimSpace(string(proof)))
}
func browserRequested() bool { return os.Getenv("OXI_PROVIDER_PLAYWRIGHT") != "" }
func cookieFromClient(b browserClient, name string) string {
	for _, c := range b.client.Jar.Cookies(b.base) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}
