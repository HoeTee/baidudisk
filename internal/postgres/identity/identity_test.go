package identity_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgidentity "github.com/AtalayaLabs/OxiCloud/internal/postgres/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	memberID   = "10000000-0000-4000-8000-000000000001"
	adminID    = "10000000-0000-4000-8000-000000000002"
	externalID = "10000000-0000-4000-8000-000000000003"
	unknownID  = "10000000-0000-4000-8000-000000000004"
)

func TestIdentityBrowserLifecycle(t *testing.T) {
	db := os.Getenv("OXI_IDENTITY_TEST_DATABASE_URL")
	if db == "" {
		t.Skip("set OXI_IDENTITY_TEST_DATABASE_URL to a fresh loopback r3u1 database")
	}
	cfg, err := pgxpool.ParseConfig(db)
	must(t, err)
	if ip := net.ParseIP(cfg.ConnConfig.Host); ip == nil || !ip.IsLoopback() || !strings.HasPrefix(cfg.ConnConfig.Database, "r3u1_") {
		t.Fatal("identity fixture requires a dedicated r3u1 database on a loopback IP")
	}
	ctx := t.Context()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	must(t, err)
	defer pool.Close()
	var installed bool
	must(t, pool.QueryRow(ctx, `SELECT to_regnamespace('oxi_go') IS NOT NULL`).Scan(&installed))
	if installed {
		t.Fatal("identity fixture requires an empty database")
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, statement, args...)
		must(t, err)
	}
	schema, err := os.ReadFile("../migrations/core.sql")
	must(t, err)
	exec(string(schema))
	store := core.Store{Pool: pool}
	base, err := webbase.New(store, "identity-fixture", "")
	must(t, err)
	v1 := http.NewServeMux()
	base.Register(v1, http.NotFoundHandler())
	v1Server := httptest.NewServer(v1)
	defer v1Server.Close()

	pw, next, final := secret(), secret(), secret()
	owner := newBrowser(t, v1Server.URL)
	owner.require("POST", "/api/setup", map[string]string{"username": "r3u1-owner", "email": "owner@example.invalid", "password": pw}, 201, "", "")
	owner.login("r3u1-owner", pw, 200)
	owner.require("GET", "/api/auth/me", nil, 200, "", "")
	legacySession, _, err := store.Resolve(ctx, owner.cookie("oxicloud_session"), false)
	must(t, err)
	for _, fixture := range []struct {
		id, identifier, role string
		external             bool
	}{
		{memberID, "r3u1-member", "user", false}, {adminID, "r3u1-admin", "admin", false}, {externalID, "r3u1-external", "user", true},
	} {
		exec(`INSERT INTO oxi_go.users(id,username,email,role,password,external) VALUES($1,$2,$3,$4,$5,$6)`,
			fixture.id, fixture.identifier, fixture.identifier+"@example.invalid", fixture.role, core.HashPassword(pw, nil), fixture.external)
		exec(`INSERT INTO oxi_go.user_quota(id) VALUES($1)`, fixture.id)
	}
	exec(pgidentity.SchemaSQL)

	backend := core.IdentityStore{Store: store}
	mux := http.NewServeMux()
	mux.Handle("/", v1)
	mux.HandleFunc("POST /api/auth/login", fixtureLogin(t, store))
	mux.HandleFunc("GET /api/auth/me", func(w http.ResponseWriter, r *http.Request) {
		p, err := base.AuthenticateUpload(r, false)
		if err != nil {
			fixtureJSON(w, 401, map[string]string{"error_type": "unauthenticated"})
			return
		}
		me, err := store.IdentitySelf(r.Context(), p)
		if errors.Is(err, core.ErrSession) {
			fixtureJSON(w, 401, map[string]string{"error_type": "unauthenticated"})
			return
		}
		if err != nil {
			t.Error("self projection failed")
			w.WriteHeader(503)
			return
		}
		fixtureJSON(w, 200, me)
	})
	identity.Register(mux, backend, base.AuthenticateUpload, []string{"en", "fr", "zh-TW"})
	server := httptest.NewServer(mux)
	defer server.Close()
	t.Logf("fresh PostgreSQL database %s; fixture HTTP %s", cfg.ConnConfig.Database, server.URL)
	owner.origin = server.URL
	owner.require("GET", "/api/auth/sessions", nil, 403, "forbidden", "")
	owner.login("r3u1-owner", pw, 200)
	owner.require("GET", "/api/admin/sessions", nil, 200, "", "")
	if me := readSelf(t, owner.require("PATCH", "/api/auth/me/profile", map[string]string{"given_name": "Synthetic Owner"}, 200, "", "")); me.Full.User.Role != "owner" {
		t.Fatal("owner could not update their own profile")
	}
	var config struct {
		Auth struct {
			Registration struct{ Enabled bool }
			OIDC         struct{ Enabled bool }
			MagicLink    struct{ Enabled bool } `json:"magic_link"`
			Opaque       string                 `json:"opaque_mode"`
		}
		Features map[string]any
	}
	must(t, json.Unmarshal(owner.require("GET", "/api/config", nil, 200, "", ""), &config))
	if config.Auth.Registration.Enabled || config.Auth.OIDC.Enabled || config.Auth.MagicLink.Enabled ||
		config.Auth.Opaque != "off" || config.Features["dpop"] != false {
		t.Fatal("an unsupported provider or registration was advertised")
	}
	owner.require("POST", "/api/auth/register", map[string]any{}, 404, "", "")
	admin := newBrowser(t, server.URL)
	admin.login("r3u1-admin", pw, 200)
	member := newBrowser(t, server.URL)
	member.login("r3u1-member", pw, 200)
	other := newBrowser(t, server.URL)
	other.login("r3u1-member", pw, 200)
	expiring := newBrowser(t, server.URL)
	expiring.login("r3u1-member", pw, 200)
	expired := principal(t, ctx, store, expiring)
	exec(`UPDATE oxi_go.sessions SET expires_at=clock_timestamp()-interval '1 hour' WHERE id=$1`, expired.SessionID)
	expiring.require("GET", "/api/auth/sessions", nil, 401, "unauthenticated", "")
	expiring.require("POST", "/api/auth/refresh", nil, 401, "unauthenticated", "")
	external := newBrowser(t, server.URL)
	external.login("r3u1-external", pw, 401)

	alice := principal(t, ctx, store, member)
	otherSession := principal(t, ctx, store, other)
	ap := principal(t, ctx, store, admin)
	member.require("GET", "/api/admin/sessions", nil, 403, "forbidden", "")
	member.require("DELETE", "/api/admin/sessions/"+string(ap.SessionID), nil, 403, "forbidden", "")
	exec(`UPDATE oxi_go.sessions SET scopes=array_append(scopes,'admin:rw') WHERE id=$1`, alice.SessionID)
	member.require("GET", "/api/admin/sessions", nil, 403, "forbidden", "")
	exec(`UPDATE oxi_go.sessions SET scopes=ARRAY['files:rw','account:rw','security:rw'] WHERE id=$1`, alice.SessionID)
	exec(`UPDATE oxi_go.users SET role='user' WHERE id=$1`, adminID)
	admin.require("GET", "/api/admin/sessions", nil, 403, "forbidden", "")
	exec(`UPDATE oxi_go.users SET role='admin' WHERE id=$1`, adminID)
	member.require("DELETE", "/api/auth/sessions/"+string(ap.SessionID), nil, 404, "not_found", "")
	member.require("DELETE", "/api/auth/sessions/"+unknownID, nil, 404, "not_found", "")
	mismatch := alice
	mismatch.UserID = contract.UserID(adminID)
	_, err = backend.ListSessions(ctx, mismatch, identity.OwnSessions, identity.SessionFilter{Limit: 100})
	if !errors.Is(err, identity.ErrSession) {
		t.Fatal("mismatched user/session accepted")
	}
	mismatch = alice
	mismatch.Kind = contract.ExternalUser
	_, err = backend.ListSessions(ctx, mismatch, identity.OwnSessions, identity.SessionFilter{Limit: 100})
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatal("external principal accepted")
	}
	mismatch = alice
	mismatch.Scopes = []string{"files:rw"}
	_, err = backend.ListSessions(ctx, mismatch, identity.OwnSessions, identity.SessionFilter{Limit: 100})
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatal("files-only scope accepted")
	}

	patch := map[string]any{"given_name": "Synthetic", "family_name": "Member", "notify_on_share": true, "preferred_locale": "ZH-tw",
		"ui_preferences": map[string]any{"hide_dotfiles": true, "retained": map[string]any{"null_value": nil}}}
	member.require("PATCH", "/api/auth/me/profile", patch, 403, "forbidden", "wrong-origin")
	member.require("PATCH", "/api/auth/me/profile", patch, 403, "forbidden", "missing-csrf")
	profile := readSelf(t, member.require("PATCH", "/api/auth/me/profile", patch, 200, "", ""))
	if profile.Full.User.ID != memberID || profile.Full.User.Given == nil || *profile.Full.User.Given != "Synthetic" ||
		profile.Full.Locale == nil || *profile.Full.Locale != "zh-TW" || !profile.Notify || !profile.CanEditImage {
		t.Fatal("profile response does not match saved local profile")
	}
	member.require("PATCH", "/api/auth/me/profile", map[string]any{"username": "new-handle"}, 409, "AlreadyExists", "")
	member.require("PATCH", "/api/auth/me/profile", map[string]any{"preferred_locale": "xx-YY"}, 400, "invalid_request", "")
	member.require("PATCH", "/api/auth/me/profile", map[string]any{"preferred_locale": "", "ui_preferences": map[string]any{"hide_dotfiles": nil, "new_key": true}}, 200, "", "")
	member.require("PUT", "/api/auth/me/image", map[string]any{"image": "data:image/svg+xml;base64,AAAA"}, 400, "invalid_request", "")
	image := "https://example.invalid/avatar.png"
	raw := member.require("PUT", "/api/auth/me/image", map[string]any{"image": image}, 200, "", "")
	if len(raw) != 0 {
		t.Fatal("avatar success must have an empty response")
	}
	profile = readSelf(t, other.require("GET", "/api/auth/me", nil, 200, "", ""))
	var prefs map[string]json.RawMessage
	must(t, json.Unmarshal(profile.Preferences, &prefs))
	var nested map[string]json.RawMessage
	must(t, json.Unmarshal(prefs["retained"], &nested))
	if profile.Full.User.Image == nil || *profile.Full.User.Image != image || profile.Full.Locale != nil ||
		len(prefs) != 2 || string(prefs["new_key"]) != "true" || string(nested["null_value"]) != "null" {
		t.Fatal("cross-browser profile read lost avatar, locale clear, or shallow preference semantics")
	}
	member.require("PUT", "/api/auth/me/image", map[string]any{"image": nil}, 200, "", "")

	page := readPage(t, member.require("GET", "/api/auth/sessions", nil, 200, "", ""))
	if len(page.Sessions) != 2 || page.Limit != 100 || page.Offset != 0 {
		t.Fatal("unexpected active self sessions")
	}
	seenCurrent := false
	for _, row := range page.Sessions {
		if row.User != memberID || !row.Active || row.Revoked || row.Origin != "password" || row.Created.IsZero() {
			t.Fatal("unexpected session projection")
		}
		if row.Current {
			seenCurrent = row.ID == string(alice.SessionID)
		}
	}
	if !seenCurrent {
		t.Fatal("acting session not marked current")
	}
	page = readPage(t, admin.require("GET", "/api/admin/sessions?user_id="+memberID+"&include_revoked=true&limit=2&offset=1", nil, 200, "", ""))
	if len(page.Sessions) != 2 || page.Limit != 2 || page.Offset != 1 {
		t.Fatal("unexpected paginated admin sessions")
	}
	if page = readPage(t, admin.require("GET", "/api/admin/sessions?user_id="+externalID, nil, 200, "", "")); len(page.Sessions) != 0 {
		t.Fatal("external account activity exposed")
	}

	limited := newBrowser(t, server.URL)
	limited.login("r3u1-member", pw, 200)
	limitedP := principal(t, ctx, store, limited)
	exec(`UPDATE oxi_go.sessions SET scopes=ARRAY['security:ro'] WHERE id=$1`, limitedP.SessionID)
	limited.require("GET", "/api/auth/sessions", nil, 200, "", "")
	limited.require("DELETE", "/api/auth/sessions/"+string(alice.SessionID), nil, 403, "forbidden", "")
	member.require("DELETE", "/api/auth/sessions/"+string(limitedP.SessionID), nil, 200, "", "")
	limited.require("POST", "/api/auth/refresh", nil, 401, "unauthenticated", "")
	managed := newBrowser(t, server.URL)
	managed.login("r3u1-member", pw, 200)
	managedP := principal(t, ctx, store, managed)
	admin.require("DELETE", "/api/admin/sessions/"+string(managedP.SessionID), nil, 200, "", "")
	managed.require("GET", "/api/auth/me", nil, 401, "unauthenticated", "")
	managed.require("POST", "/api/auth/refresh", nil, 401, "unauthenticated", "")

	exec(`UPDATE oxi_go.users SET force_password_change=true WHERE id=$1`, memberID)
	if me := readSelf(t, member.require("GET", "/api/auth/me", nil, 200, "", "")); !me.PasswordPending {
		t.Fatal("missing pending-password state")
	}
	member.require("GET", "/api/auth/sessions", nil, 403, "PasswordChangeRequired", "")
	member.require("PATCH", "/api/auth/me/profile", map[string]any{}, 403, "PasswordChangeRequired", "")
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := store.BeginRead(ctx, tx, alice); err != nil {
			return err
		}
		return store.RequireIdentityPasswordChanged(ctx, tx, alice)
	})
	if !errors.Is(err, identity.ErrPasswordPending) {
		t.Fatal("ordinary transaction passed pending-password gate")
	}
	member.require("POST", "/api/auth/refresh", nil, 200, "", "")
	change := func(current, next string) map[string]string {
		return map[string]string{"current_password": current, "new_password": next}
	}
	member.require("PUT", "/api/auth/change-password", change(secret(), next), 403, "AccessDenied", "")
	member.require("PUT", "/api/auth/change-password", change(pw, pw), 400, "PasswordUnchanged", "")
	member.require("PUT", "/api/auth/change-password", change(pw, next), 403, "forbidden", "missing-csrf")
	var stale []byte
	must(t, pool.QueryRow(ctx, `SELECT password FROM oxi_go.users WHERE id=$1`, memberID).Scan(&stale))
	if !core.VerifyIdentityPassword(pw, stale) {
		t.Fatal("fixture credential verification failed")
	}
	member.require("PUT", "/api/auth/change-password", change(pw, next), 200, "", "")
	if me := readSelf(t, member.require("GET", "/api/auth/me", nil, 200, "", "")); me.PasswordPending {
		t.Fatal("password gate remained set after rotation")
	}
	member.require("POST", "/api/auth/refresh", nil, 200, "", "")
	other.require("GET", "/api/auth/me", nil, 401, "unauthenticated", "")
	other.require("POST", "/api/auth/refresh", nil, 401, "unauthenticated", "")

	// An already verified credential snapshot must never mint a session after rotation.
	staleSession := candidate(memberID)
	_, err = store.IssueIdentityPasswordSession(ctx, staleSession, stale)
	if !errors.Is(err, core.ErrCredentials) {
		t.Fatal("retired credential snapshot admitted a session")
	}
	_, _, err = store.Resolve(ctx, staleSession.Token, false)
	if !errors.Is(err, core.ErrSession) {
		t.Fatal("stale access session exists")
	}
	_, _, err = store.Resolve(ctx, staleSession.Refresh, true)
	if !errors.Is(err, core.ErrSession) {
		t.Fatal("stale refresh session exists")
	}
	fresh := newBrowser(t, server.URL)
	fresh.login("r3u1-member", pw, 401)
	fresh.login("r3u1-member@example.invalid", next, 200)
	freshP := principal(t, ctx, store, fresh)
	t.Log("racing password rotation and cross-user admin revocation")
	results := make(chan reply, 2)
	start := make(chan struct{})
	go func() {
		<-start
		results <- member.request("PUT", "/api/auth/change-password", change(next, final), "")
	}()
	go func() {
		<-start
		results <- admin.request("DELETE", "/api/admin/sessions/"+string(freshP.SessionID), nil, "")
	}()
	close(start)
	for range 2 {
		outcome := <-results
		if outcome.err != nil || outcome.status != 200 {
			t.Fatalf("concurrent request status %d (transport failure: %t)", outcome.status, outcome.err != nil)
		}
	}
	fresh.require("POST", "/api/auth/refresh", nil, 401, "unauthenticated", "")
	admin.require("DELETE", "/api/admin/sessions/"+string(otherSession.SessionID), nil, 200, "", "")
	member.require("GET", "/api/auth/sessions", nil, 200, "", "")
	durable := newBrowser(t, server.URL)
	durable.login("r3u1-member", next, 401)
	durable.login("r3u1-member", final, 200)
	self := principal(t, ctx, store, durable)
	durable.require("DELETE", "/api/auth/sessions/"+string(self.SessionID), nil, 200, "", "")
	durable.require("POST", "/api/auth/refresh", nil, 401, "unauthenticated", "")
	member.require("POST", "/api/auth/logout", nil, 204, "", "")
	member.require("GET", "/api/auth/me", nil, 401, "unauthenticated", "")
	var legacyCreated time.Time
	must(t, pool.QueryRow(ctx, `SELECT created_at FROM oxi_go.sessions WHERE id=$1`, legacySession.SessionID).Scan(&legacyCreated))
	if legacyCreated.IsZero() {
		t.Fatal("V1 session metadata was not migrated")
	}
}

func TestIdentityPasswordRecoveryRoute(t *testing.T) {
	for _, request := range []struct {
		method, path string
		allowed      bool
	}{
		{"GET", "/api/auth/me", true}, {"HEAD", "/api/auth/me", true},
		{"PUT", "/api/auth/change-password", true}, {"POST", "/api/auth/refresh", true}, {"POST", "/api/auth/logout", true},
		{"POST", "/api/auth/change-password", false}, {"PATCH", "/api/auth/me/profile", false},
		{"GET", "/api/auth/sessions", false}, {"GET", "/api/drives", false},
	} {
		if identity.PasswordRecoveryRoute(request.method, request.path) != request.allowed {
			t.Errorf("unexpected pending-password policy for %s %s", request.method, request.path)
		}
	}
}

func secret() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

func candidate(id string) core.Session {
	refresh := secret()
	return core.Session{Principal: contract.Principal{UserID: contract.UserID(id), SessionID: contract.SessionID(core.NewID()), Kind: contract.InternalUser},
		Token: core.AccessToken(refresh), Refresh: refresh, CSRF: secret()}
}

// This adapter models only the integration-owned final issuance seam. Setup,
// CSRF, cookie resolution, refresh and logout execute the unchanged webbase.
func fixtureLogin(t *testing.T, store core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "http://"+r.Host {
			w.WriteHeader(403)
			return
		}
		var input struct{ Username, Password string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input) != nil {
			w.WriteHeader(400)
			return
		}
		var id string
		var encoded []byte
		err := store.Pool.QueryRow(r.Context(), `SELECT id,password FROM oxi_go.users
   WHERE (lower(username)=lower($1) OR lower(email)=lower($1)) AND active AND NOT external`, input.Username).Scan(&id, &encoded)
		if !core.VerifyIdentityPassword(input.Password, encoded) || err != nil {
			fixtureJSON(w, 401, map[string]string{"error_type": "invalid_credentials"})
			return
		}
		session, err := store.IssueIdentityPasswordSession(r.Context(), candidate(id), encoded)
		if errors.Is(err, core.ErrCredentials) {
			fixtureJSON(w, 401, map[string]string{"error_type": "invalid_credentials"})
			return
		}
		if err != nil {
			t.Error("issuance adapter failed")
			w.WriteHeader(503)
			return
		}
		me, err := store.IdentitySelf(r.Context(), session.Principal)
		if err != nil {
			t.Error("login self projection failed")
			w.WriteHeader(503)
			return
		}
		for _, cookie := range []http.Cookie{
			{Name: "oxicloud_session", Value: session.Token, Path: "/", HttpOnly: true, Expires: time.Now().Add(core.AccessSeconds * time.Second)},
			{Name: "oxicloud_refresh", Value: session.Refresh, Path: "/api/auth", HttpOnly: true, Expires: session.Expires},
			{Name: "oxicloud_csrf", Value: session.CSRF, Path: "/", Expires: session.Expires},
		} {
			cookie.SameSite = http.SameSiteStrictMode
			http.SetCookie(w, &cookie)
		}
		fixtureJSON(w, 200, map[string]any{"user": me, "access_token": "", "refresh_token": "", "expires_in": core.AccessSeconds,
			"token_type": "Bearer", "force_password_change": me.PasswordPending})
	}
}

func fixtureJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

type browser struct {
	t      *testing.T
	origin string
	client *http.Client
}
type reply struct {
	status int
	body   []byte
	err    error
}

func newBrowser(t *testing.T, origin string) *browser {
	jar, err := cookiejar.New(nil)
	must(t, err)
	return &browser{t: t, origin: origin, client: &http.Client{Jar: jar, Timeout: 15 * time.Second}}
}

func (b *browser) cookie(name string) string {
	u, _ := url.Parse(b.origin + "/api/auth/me")
	for _, c := range b.client.Jar.Cookies(u) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

func (b *browser) request(method, path string, body any, mode string) reply {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return reply{err: err}
		}
	}
	req, err := http.NewRequest(method, b.origin+path, bytes.NewReader(data))
	if err != nil {
		return reply{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", b.origin)
	if mode == "wrong-origin" {
		req.Header.Set("Origin", "https://unrelated.example.invalid")
	}
	if mode != "missing-csrf" {
		req.Header.Set("X-CSRF-Token", b.cookie("oxicloud_csrf"))
	}
	res, err := b.client.Do(req)
	if err != nil {
		return reply{err: err}
	}
	defer res.Body.Close()
	var captured bytes.Buffer
	_, err = captured.ReadFrom(res.Body)
	return reply{res.StatusCode, captured.Bytes(), err}
}

func (b *browser) require(method, path string, input any, status int, key, mode string) []byte {
	b.t.Helper()
	outcome := b.request(method, path, input, mode)
	path, _, _ = strings.Cut(path, "?")
	b.t.Logf("%s %s -> %d", method, path, outcome.status)
	if outcome.err != nil || outcome.status != status {
		b.t.Fatalf("%s %s got %d, want %d (transport failure: %t)", method, path, outcome.status, status, outcome.err != nil)
	}
	if key != "" {
		var failure struct {
			Key string `json:"error_type"`
		}
		must(b.t, json.Unmarshal(outcome.body, &failure))
		if failure.Key != key {
			b.t.Fatalf("unexpected error type for %s %s", method, path)
		}
	}
	return outcome.body
}

func (b *browser) login(identifier, pw string, status int) {
	key := ""
	if status == 401 {
		key = "invalid_credentials"
	}
	b.require("POST", "/api/auth/login", map[string]string{"username": identifier, "password": pw}, status, key, "")
}

func principal(t *testing.T, ctx context.Context, store core.Store, b *browser) contract.Principal {
	t.Helper()
	p, _, err := store.Resolve(ctx, b.cookie("oxicloud_session"), false)
	must(t, err)
	return p
}

func readSelf(t *testing.T, data []byte) (me identity.SelfUser) {
	t.Helper()
	must(t, json.Unmarshal(data, &me))
	return
}

func readPage(t *testing.T, data []byte) (page identity.SessionsPage) {
	t.Helper()
	var raw struct {
		Sessions []map[string]json.RawMessage `json:"sessions"`
	}
	must(t, json.Unmarshal(data, &raw))
	const names = "id user_id created_at expires_at last_seen_at created_ip last_seen_ip user_agent is_bound dpop_jkt_prefix is_revoked is_active is_online origin is_current"
	fields := strings.Fields(names)
	for _, row := range raw.Sessions {
		if len(row) != len(fields) {
			t.Fatal("session projection has unexpected fields")
		}
		for _, field := range fields {
			if _, ok := row[field]; !ok {
				t.Fatalf("missing session field %s", field)
			}
		}
	}
	must(t, json.Unmarshal(data, &page))
	return
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			t.Fatalf("fixture PostgreSQL failure (%s)", pg.Code)
		}
		t.Fatalf("fixture failed with %T", err)
	}
}
