package opaque_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/opaque"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgopaque "github.com/AtalayaLabs/OxiCloud/internal/postgres/identity/opaque"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestOpaquePostgres(t *testing.T) {
	dsn := os.Getenv("OXI_OPAQUE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh dedicated loopback OPAQUE database")
	}
	ctx := t.Context()
	db, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	ip := net.ParseIP(db.ConnConfig.Host)
	if ip == nil || !ip.IsLoopback() || !strings.HasPrefix(db.ConnConfig.Database, "r3u4_") || db.ConnConfig.Database == "r3u4_rust" {
		t.Fatal("use a dedicated Go r3u4 database on a loopback IP")
	}
	pool, err := pgxpool.NewWithConfig(ctx, db)
	must(t, err)
	defer pool.Close()
	var installed bool
	must(t, pool.QueryRow(ctx, `SELECT to_regnamespace('oxi_go') IS NOT NULL`).Scan(&installed))
	if installed {
		t.Fatal("fixture database must be fresh")
	}
	execute := func(query string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, query, args...)
		must(t, err)
	}
	root := t.TempDir()
	must(t, migrations.Apply(ctx, pool, migrations.Paths{Objects: root + "/objects", Staging: root + "/stage", Archives: root + "/archives"}))
	execute(pgopaque.SchemaSQL)

	path := os.Getenv("OXI_OPAQUE_TEST_WITNESS")
	if path == "" {
		t.Fatal("Rust witness fixture is required")
	}
	input := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(path, name))
		must(t, err)
		return data
	}
	pw := string(input("password.bin"))
	legacyUser := strings.TrimSpace(string(input("product-user-id.txt")))
	legacyRecord := input("product-registrationRecord.bin")
	legacySetup := string(input("product-setup.txt"))
	store := core.Store{Pool: pool, BrowserIdentity: true}
	backend := core.OpaqueIdentityStore{Store: store}
	fresh, err := store.Setup(ctx, "r3u4-fresh", "fresh@example.test", core.HashPassword(pw, nil))
	must(t, err)
	execute(`INSERT INTO oxi_go.users(id,username,email,role,password) VALUES($1,'r3u4owner','r3u4owner@example.test','user',$2)`, legacyUser, core.HashPassword(pw, nil))
	execute(`INSERT INTO oxi_go.user_quota(id) VALUES($1)`, legacyUser)
	execute(`INSERT INTO oxi_go.opaque_envelopes(user_id,revision,record,ksf_memory,ksf_iterations,ksf_parallelism)
		VALUES($1,$2,$3,8192,1,1)`, legacyUser, core.NewID(), legacyRecord)
	external := core.NewID()
	execute(`INSERT INTO oxi_go.users(id,username,email,role,password,external) VALUES($1,'r3u4-external','external@example.test','user',$2,true)`, external, core.HashPassword(pw, nil))
	_, err = store.Login(ctx, "r3u4-external", pw)
	if !errors.Is(err, core.ErrCredentials) {
		t.Fatal("external password login was allowed")
	}

	config := func(mode, setup string) (opaque.Config, error) {
		values := map[string]string{
			"OXICLOUD_AUTH_OPAQUE_MODE":           mode,
			"OXICLOUD_AUTH_OPAQUE_SERVER_SETUP":   setup,
			"OXICLOUD_AUTH_OPAQUE_KSF_MEMORY_KIB": "8192",
		}
		return opaque.LoadConfig(func(key string) string { return values[key] }, true)
	}
	cfg, err := config("migrate", legacySetup)
	must(t, err)
	svc, err := opaque.New(cfg, backend)
	must(t, err)
	must(t, svc.ValidateImportedRecord(legacyRecord, opaque.Suite, &cfg.KSF))
	if err := svc.ValidateImportedRecord(legacyRecord, opaque.Suite+1, &cfg.KSF); !errors.Is(err, opaque.ErrInvalid) {
		t.Fatal("unsupported import ciphersuite was admitted")
	}
	if _, err := config("migrate", "invalid"); err == nil {
		t.Fatal("invalid setup was accepted")
	}
	off, err := config("off", "invalid")
	must(t, err)
	offService, err := opaque.New(off, nil)
	must(t, err)
	_, _, err = offService.Lookup(ctx, "r3u4owner")
	if !errors.Is(err, opaque.ErrDisabled) {
		t.Fatal("off mode allowed lookup")
	}
	onlyCfg, err := config("opaque_only", legacySetup)
	must(t, err)
	if onlyCfg.Mode != opaque.OpaqueOnly {
		t.Fatal("configured opaque_only mode was lost")
	}
	passwordGate := func(user string, mode opaque.Mode) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return core.RequireOpaquePasswordFallback(ctx, tx, contract.UserID(user), mode)
		})
	}
	must(t, passwordGate(legacyUser, opaque.OpaqueOnly))

	freshSession, err := store.Login(ctx, "r3u4-fresh", pw)
	must(t, err)
	if has, _, err := svc.Lookup(ctx, "r3u4-fresh"); err != nil || has {
		t.Fatal("unregistered local account advertised OPAQUE")
	}
	activeScopes := freshSession.Principal.Scopes
	p := freshSession.Principal
	p.Scopes = []string{"files:ro"}
	if err := backend.BeginRegistration(ctx, p); !errors.Is(err, identity.ErrDenied) {
		t.Fatal("registration without security scope succeeded")
	}
	p.Scopes = activeScopes
	must(t, backend.BeginRegistration(ctx, p))
	if err := backend.BeginRegistration(ctx, p); !errors.Is(err, opaque.ErrState) {
		t.Fatal("duplicate start replaced live state")
	}
	execute(`UPDATE oxi_go.opaque_registrations SET expires_at=clock_timestamp()-interval '1 second' WHERE session_id=$1`, p.SessionID)
	if err := backend.FinishRegistration(ctx, p, legacyRecord, cfg.KSF); !errors.Is(err, opaque.ErrState) {
		t.Fatal("expired state was accepted")
	}
	must(t, backend.BeginRegistration(ctx, p))
	if err := svc.RegisterFinish(ctx, p, []byte("invalid"), opaque.Suite, nil, nil, nil); !errors.Is(err, opaque.ErrInvalid) {
		t.Fatal("invalid finish did not fail")
	}
	if err := backend.FinishRegistration(ctx, p, legacyRecord, cfg.KSF); !errors.Is(err, opaque.ErrState) {
		t.Fatal("invalid finish did not consume state")
	}

	browserScript := os.Getenv("OXI_OPAQUE_TEST_BROWSER_SCRIPT")
	if browserScript == "" {
		t.Fatal("pinned browser fixture is required")
	}
	base, err := webbase.New(store, "r3u4-fixture", "")
	must(t, err)
	newBrowserServer := func(s *opaque.Service) *httptest.Server {
		mux := http.NewServeMux()
		base.Register(mux, http.NotFoundHandler())
		s.Register(mux, opaque.Browser{
			SameOrigin: base.SameOrigin, Authenticate: base.AuthenticateUpload,
			DPoPDisabled: true,
			RespondSession: func(w http.ResponseWriter, r *http.Request, session opaque.Session) error {
				me, err := store.IdentitySelf(r.Context(), session.Principal)
				if err != nil {
					return err
				}
				for _, cookie := range []http.Cookie{
					{Name: "oxicloud_session", Value: session.Token, Path: "/", HttpOnly: true, Expires: time.Now().Add(core.AccessSeconds * time.Second)},
					{Name: "oxicloud_refresh", Value: session.Refresh, Path: "/api/auth", HttpOnly: true, Expires: session.Expires},
					{Name: "oxicloud_csrf", Value: session.CSRF, Path: "/", Expires: session.Expires},
				} {
					cookie.SameSite = http.SameSiteStrictMode
					http.SetCookie(w, &cookie)
				}
				w.Header().Set("Content-Type", "application/json")
				return json.NewEncoder(w).Encode(map[string]any{"user": me, "access_token": "", "refresh_token": "", "token_type": "Bearer", "expires_in": core.AccessSeconds, "force_password_change": me.PasswordPending})
			},
		})
		return httptest.NewServer(mux)
	}
	migrate := newBrowserServer(svc)
	defer migrate.Close()
	disabled := newBrowserServer(offService)
	defer disabled.Close()
	wrongCfg, err := config("migrate", string(input("alternate-setup.txt")))
	must(t, err)
	wrongService, err := opaque.New(wrongCfg, backend)
	must(t, err)
	wrong := newBrowserServer(wrongService)
	defer wrong.Close()
	corruptService, err := opaque.New(cfg, fixtureWrongRecord{Store: backend})
	must(t, err)
	corrupt := newBrowserServer(corruptService)
	defer corrupt.Close()
	cmd := exec.CommandContext(ctx, "node", browserScript, migrate.URL, disabled.URL, wrong.URL, corrupt.URL)
	cmd.Stdin = bytes.NewReader([]byte(pw))
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	must(t, cmd.Run())

	var migrated bool
	var unchanged []byte
	must(t, pool.QueryRow(ctx, `SELECT record,migrated FROM oxi_go.opaque_envelopes WHERE user_id=$1`, legacyUser).Scan(&unchanged, &migrated))
	if !migrated || !bytes.Equal(unchanged, legacyRecord) {
		t.Fatal("legacy login did not preserve the record")
	}
	var localMigrated bool
	must(t, pool.QueryRow(ctx, `SELECT migrated FROM oxi_go.opaque_envelopes WHERE user_id=$1`, fresh.ID).Scan(&localMigrated))
	if !localMigrated {
		t.Fatal("password migration did not produce a healthy envelope")
	}
	if err := passwordGate(legacyUser, opaque.OpaqueOnly); !errors.Is(err, core.ErrCredentials) {
		t.Fatal("opaque_only allowed a password after proven OPAQUE login")
	}
	must(t, passwordGate(legacyUser, opaque.Migrate))
	must(t, passwordGate(legacyUser, opaque.Off))

	sessionBeforeReset, err := backend.Lookup(ctx, "r3u4-fresh")
	must(t, err)
	must(t, backend.BeginRegistration(ctx, p))
	type issuance struct {
		session opaque.Session
		err     error
	}
	issued := make(chan issuance, 1)
	go func() {
		session, err := backend.IssueSession(ctx, sessionBeforeReset, nil)
		issued <- issuance{session: session, err: err}
	}()
	must(t, (core.IdentityStore{Store: store}).ChangePassword(ctx, p, pw, pw+"-rotated"))
	attempt := <-issued
	if attempt.err == nil {
		if _, _, err := store.Resolve(ctx, attempt.session.Token, false); !errors.Is(err, core.ErrSession) {
			t.Fatal("credential rotation left a concurrently issued session live")
		}
	} else if !errors.Is(attempt.err, opaque.ErrCredentials) {
		t.Fatal(attempt.err)
	}
	must(t, passwordGate(fresh.ID, opaque.OpaqueOnly))
	if err := backend.FinishRegistration(ctx, p, legacyRecord, cfg.KSF); !errors.Is(err, opaque.ErrState) {
		t.Fatal("rotation left a live registration")
	}
	if _, err := backend.IssueSession(ctx, sessionBeforeReset, nil); !errors.Is(err, opaque.ErrCredentials) {
		t.Fatal("rotation left a stale credential eligible")
	}
	must(t, backend.BeginRegistration(ctx, p))
	execute(`UPDATE oxi_go.sessions SET revoked=true WHERE id=$1`, p.SessionID)
	if err := backend.FinishRegistration(ctx, p, legacyRecord, cfg.KSF); !errors.Is(err, identity.ErrSession) {
		t.Fatal("revoked session completed registration")
	}
	t.Logf("PostgreSQL %s fixture verified original record preservation, enrollment, scope, expiry, invalid retry, rotation and revocation", db.ConnConfig.Database)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fixtureWrongRecord struct{ opaque.Store }

func (s fixtureWrongRecord) Lookup(ctx context.Context, identifier string) (opaque.Envelope, error) {
	envelope, err := s.Store.Lookup(ctx, identifier)
	if len(envelope.Record) > 0 {
		envelope.Record = bytes.Clone(envelope.Record)
		envelope.Record[len(envelope.Record)-1] ^= 1
	}
	return envelope, err
}
