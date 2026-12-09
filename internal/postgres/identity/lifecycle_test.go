package identity_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/history"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	pghistory "github.com/AtalayaLabs/OxiCloud/internal/postgres/history"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestLocalAccountLifecyclePostgresHTTP(t *testing.T) {
	db := os.Getenv("OXI_LIFECYCLE_TEST_DATABASE_URL")
	if db == "" {
		t.Skip("set OXI_LIFECYCLE_TEST_DATABASE_URL to a fresh loopback r3u2_ database")
	}
	cfg, err := pgxpool.ParseConfig(db)
	must(t, err)
	if ip := net.ParseIP(cfg.ConnConfig.Host); ip == nil || !ip.IsLoopback() || !strings.HasPrefix(cfg.ConnConfig.Database, "r3u2_") || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("requires a dedicated r3u2_ database on a loopback IP with sslmode=disable")
	}
	ctx := t.Context()
	cfg.MaxConns = max(cfg.MaxConns, 8)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	must(t, err)
	t.Cleanup(pool.Close)
	f := lifecycleFixture{t: t, pool: pool}
	var installed bool
	must(t, pool.QueryRow(ctx, `SELECT to_regnamespace('oxi_go') IS NOT NULL`).Scan(&installed))
	if installed {
		t.Fatal("fixture requires an empty catalog")
	}
	workspace := t.TempDir()
	paths := migrations.Paths{Objects: workspace + "/objects", Staging: workspace + "/staging", Archives: workspace + "/archives"}
	for _, path := range []string{paths.Objects, paths.Staging, paths.Archives} {
		must(t, os.Mkdir(path, 0o700))
	}
	must(t, migrations.ApplyR3I1Fixture(ctx, pool, paths))
	store := core.Store{Pool: pool, BrowserIdentity: true}
	const quota int64 = 4096
	defaultQuota := quota
	backend := core.LifecycleStore{Store: store, AllowedEmailDomains: []string{"example.invalid"}, DefaultUserQuota: &defaultQuota}
	base, err := webbase.New(store, "r3u2-lifecycle-fixture", "")
	must(t, err)
	objects, err := objectstore.New(paths.Objects)
	must(t, err)
	t.Cleanup(func() { must(t, objects.Close()) })
	repo, err := pgupload.New(pool, store, store, store, objectstore.Backend, pgupload.DefaultLimits())
	must(t, err)
	uploads, err := upload.NewService(repo, objects, paths.Staging, upload.DefaultConfig())
	must(t, err)
	jobs := pgdownload.Store{Pool: pool, Catalog: store}
	downloads, err := download.Open(ctx, paths.Archives, base.AuthenticateDownload,
		pgdownload.Originals(pool, store), objects, jobs, download.DefaultLimits())
	must(t, err)
	t.Cleanup(func() { must(t, downloads.Close()) })
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		downloads.Run(ctx)
	}()
	t.Cleanup(func() { <-stopped })
	mux := http.NewServeMux()
	originals := http.NewServeMux()
	download.Register(originals, downloads)
	base.Register(mux, originals)
	upload.Register(mux, uploads, base.AuthenticateUpload)
	history.Register(mux, pghistory.Store{Core: store}, base.AuthenticateDownload, objects)
	identity.Register(mux, core.IdentityStore{Store: store}, base.AuthenticateUpload, []string{"en", "fr"})
	identity.RegisterLifecycle(mux, backend, base.AuthenticateUpload, func(r *http.Request) bool {
		return r.Header.Get("Origin") == "http://"+r.Host && r.Header.Get("Sec-Fetch-Site") != "cross-site"
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Logf("Go R3I1 schema plus lifecycle DDL on %s over %s", cfg.ConnConfig.Database, server.URL)
	owner, member, peer, signedOut := newBrowser(t, server.URL), newBrowser(t, server.URL), newBrowser(t, server.URL), newBrowser(t, server.URL)
	pw, temporary, next := secret(), secret(), secret()
	registration := map[string]string{"username": "  New-Member  ", "email": "member@EXAMPLE.INVALID", "password": pw}
	var bootstrap core.User
	must(t, json.Unmarshal(owner.require("POST", "/api/setup", map[string]string{
		"username": "lifecycle-owner", "email": "owner@example.invalid", "password": pw,
	}, 201, "", ""), &bootstrap))
	owner.login(bootstrap.Username, pw, 200)
	existing := principal(t, ctx, store, owner)
	must(t, migrations.Apply(ctx, pool, paths))
	if current := principal(t, ctx, store, owner); current.SessionID != existing.SessionID || current.UserID != existing.UserID {
		t.Fatal("lifecycle DDL replaced the existing R3I1 owner or session")
	}
	signedOut.require("POST", "/api/auth/register", registration, 403, "RegistrationDisabled", "")
	ownerID := contract.UserID(bootstrap.ID)
	owner.require("POST", "/api/setup", map[string]string{"username": "second-owner", "email": "other@example.invalid", "password": pw}, 409, "already_initialized", "")
	create := func(input map[string]any) (account identity.LifecycleFullUser) {
		wire := owner.require("POST", "/api/admin/users", input, 201, "", "")
		assertNoCredential(t, wire, pw)
		var observed map[string]json.RawMessage
		must(t, json.Unmarshal(wire, &observed))
		if _, present := observed["last_login_at"]; !present || observed["email_verified_at"] == nil {
			t.Fatal("admin provisioning omitted required login or verification observations")
		}
		must(t, json.Unmarshal(wire, &account))
		return
	}
	before := f.actions()
	owner.require("POST", "/api/admin/users", map[string]any{"username": "another-owner", "role": "owner", "password": pw}, 403, "AccessDenied", "")
	owner.require("PUT", "/api/admin/settings/registration", map[string]bool{"registration_enabled": true}, 403, "forbidden", "wrong-origin")
	if f.actions() != before {
		t.Fatal("denied provisioning or policy toggle changed the action history")
	}
	owner.require("PUT", "/api/admin/settings/registration", map[string]bool{"registration_enabled": true}, 200, "", "")
	enabled, err := backend.RegistrationEnabled(ctx)
	must(t, err)
	if !enabled {
		t.Fatal("enabled state was not visible in current configuration")
	}
	signedOut.require("POST", "/api/auth/register", registration, 403, "forbidden", "wrong-origin")
	signedOut.require("POST", "/api/auth/register", map[string]string{"email": "only@example.invalid"}, 403, "MagicLinkLoginDisabled", "")
	signedOut.require("POST", "/api/auth/register", map[string]string{"username": "outsider", "email": "name@sub.example.invalid", "password": pw}, 403, "RegistrationDomainNotAllowed", "")
	var registered identity.PublicUser
	registeredWire := signedOut.require("POST", "/api/auth/register", registration, 201, "", "")
	must(t, json.Unmarshal(registeredWire, &registered))
	assertNoCredential(t, registeredWire, pw)
	if registered.Username == nil || *registered.Username != "new-member" || registered.Role != "user" || registered.External {
		t.Fatal("public signup escaped the default account policy")
	}
	memberID := contract.UserID(registered.ID)
	signedOut.require("POST", "/api/auth/register", registration, 409, "UsernameTaken", "")
	registration["username"] = "another-member"
	signedOut.require("POST", "/api/auth/register", registration, 409, "EmailTaken", "")
	member.login(*registered.Username, pw, 200)
	if me := readSelf(t, member.require("GET", "/api/auth/me", nil, 200, "", "")); !me.Notify || me.Full.Quota != quota || string(me.Preferences) != "{}" {
		t.Fatal("signup did not install quota and preference defaults")
	}
	// Registration formerly rejected omitted usernames before a user could claim one.
	unclaimed := newBrowser(t, server.URL)
	unclaimedEmail := "claim-later@example.invalid"
	var dormant identity.PublicUser
	signedOut.require("POST", "/api/auth/register", map[string]string{
		"email": unclaimedEmail, "password": pw, "role": "admin",
	}, 400, "InvalidInput", "")
	must(t, json.Unmarshal(signedOut.require("POST", "/api/auth/register", map[string]string{
		"email": unclaimedEmail, "password": pw, "role": "user",
	}, 201, "", ""), &dormant))
	if dormant.Username != nil {
		t.Fatal("signup inserted a username before the first claim")
	}
	unclaimed.login(unclaimedEmail, pw, 200)
	if me := readSelf(t, unclaimed.require("GET", "/api/auth/me", nil, 200, "", "")); me.Full.User.Username != nil {
		t.Fatal("email login projected a username before the first claim")
	}
	unclaimed.require("PATCH", "/api/auth/me/profile", map[string]string{"username": "NEW-MEMBER"}, 409, "AlreadyExists", "")
	claimed := readSelf(t, unclaimed.require("PATCH", "/api/auth/me/profile", map[string]string{"username": "First-Claim"}, 200, "", ""))
	if claimed.Full.User.ID != dormant.ID || claimed.Full.User.Username == nil || *claimed.Full.User.Username != "first-claim" {
		t.Fatal("first username claim did not preserve the original identity")
	}
	unclaimed.require("PATCH", "/api/auth/me/profile", map[string]string{"username": "second-claim"}, 409, "AlreadyExists", "")
	newBrowser(t, server.URL).login("FIRST-CLAIM", pw, 200)
	member.require("POST", "/api/admin/users", map[string]any{"username": "unauthorized", "password": pw}, 403, "Forbidden", "")
	member.require("POST", "/api/auth/upgrade-to-internal", map[string]string{"password": pw}, 409, "AlreadyInternal", "")
	admin := create(map[string]any{"username": "  Peer-Admin  ", "role": "admin", "password": pw, "quota_bytes": 0})
	if admin.User.Email != "peer-admin@oxicloud.local" || admin.Quota != 0 || !admin.HasPassword {
		t.Fatal("admin provisioning lost canonical placeholder email, unlimited quota or credential presence")
	}
	adminID := contract.UserID(admin.User.ID)
	peer.login(*admin.User.Username, pw, 200)
	external := create(map[string]any{"username": "external-account", "email": "invite@example.invalid", "is_external": true, "password": pw, "quota_bytes": 63})
	externalID := contract.UserID(external.User.ID)
	var externalQuota, externalDrives int
	must(t, pool.QueryRow(ctx, `SELECT q.quota,(SELECT count(*) FROM oxi_go.drives WHERE default_for=q.id) FROM oxi_go.user_quota q WHERE q.id=$1`, externalID).
		Scan(&externalQuota, &externalDrives))
	if !external.User.External || external.Quota != 0 || externalQuota != 0 || externalDrives != 0 {
		t.Fatal("grant-only account received personal storage")
	}
	signedOut.login(*external.User.Username, pw, 401)
	peer.require("POST", "/api/admin/users", map[string]any{"username": "peer-cannot-mint", "role": "admin", "password": pw}, 403, "AccessDenied", "")
	peer.require("PUT", userAction(ownerID, "/password"), map[string]string{"new_password": pw}, 403, "AccessDenied", "")
	peer.require("POST", "/api/admin/transfer-ownership", map[string]any{"new_owner_id": memberID}, 403, "Forbidden", "")
	owner.require("POST", userAction(externalID, "/promote-to-internal"), nil, 400, "InvalidInput", "")
	owner.require("POST", userAction(memberID, "/promote-to-internal"), nil, 409, "Conflict", "")
	owner.require("PUT", userAction(externalID, "/role"), map[string]string{"role": "admin"}, 400, "InvalidInput", "")
	owner.require("POST", "/api/admin/transfer-ownership", map[string]any{"new_owner_id": externalID}, 400, "InvalidInput", "")
	owner.require("PUT", userAction(ownerID, "/active"), map[string]bool{"active": false}, 400, "InvalidInput", "")
	owner.require("PUT", userAction(memberID, "/active"), map[string]bool{"active": false}, 403, "forbidden", "missing-csrf")
	owner.require("PUT", userAction(ownerID, "/active"), map[string]bool{"active": true}, 200, "", "")
	owner.require("PUT", userAction(ownerID, "/role"), map[string]string{"role": "admin"}, 400, "InvalidInput", "")
	f.accountTransitions(store, owner, member, peer, ownerID, memberID, adminID, *registered.Username, *admin.User.Username, pw, temporary, next)
	f.externalUpgrade(backend, store, externalID, pw, next)
	member.require("PUT", "/api/admin/settings/registration", map[string]bool{"registration_enabled": false}, 200, "", "")
	signedOut.require("POST", "/api/auth/register", registration, 403, "RegistrationDisabled", "")
}

type lifecycleFixture struct {
	t    *testing.T
	pool *pgxpool.Pool
}

func (f lifecycleFixture) exec(query string, args ...any) {
	f.t.Helper()
	_, err := f.pool.Exec(f.t.Context(), query, args...)
	must(f.t, err)
}

func (f lifecycleFixture) actions() (count int) {
	f.t.Helper()
	must(f.t, f.pool.QueryRow(f.t.Context(), `SELECT count(*) FROM oxi_go.account_actions`).Scan(&count))
	return
}

func userAction(id contract.UserID, suffix string) string {
	return "/api/admin/users/" + string(id) + suffix
}

func assertNoCredential(t *testing.T, body []byte, pw string) {
	t.Helper()
	if strings.Contains(string(body), pw) || strings.Contains(string(body), `"password":`) || strings.Contains(string(body), "password_hash") {
		t.Fatal("response disclosed credential material")
	}
}

func (f lifecycleFixture) accountTransitions(store core.Store, owner, member, peer *browser,
	ownerID, memberID, adminID contract.UserID, memberName, adminName, pw, temporary, next string) {
	t, ctx := f.t, f.t.Context()
	var root string
	must(t, f.pool.QueryRow(ctx, `SELECT root_id FROM oxi_go.drives WHERE default_for=$1`, memberID).Scan(&root))
	firstBytes, currentBytes := "retained version from synthetic account", "current bytes from synthetic account"
	first := publishLifecycleFile(t, member, root, firstBytes, contract.UploadReceipt{})
	current := publishLifecycleFile(t, member, root, currentBytes, first)
	original := "/api/files/" + string(current.File.ID) + "?original=true"
	historical := "/api/files/" + string(current.File.ID) + "/versions/" + string(first.VersionID) + "/content"
	archive := createLifecycleArchive(t, member, current.File.ID)
	archiveBytes := member.require("GET", archive, nil, 200, "", "")
	if wire := member.require("GET", original, nil, 200, "", ""); string(wire) != currentBytes {
		t.Fatal("initial original did not match published bytes")
	}
	group := core.NewID()
	f.exec(`INSERT INTO oxi_go.groups(id,name) VALUES ($1,'Lifecycle team')`, group)
	f.exec(`INSERT INTO oxi_go.team_direct_members(user_id,group_id) VALUES ($1,$2)`, memberID, group)
	f.exec(`INSERT INTO oxi_go.members(user_id,group_id) VALUES ($1,$2)`, memberID, group)
	before, resources := f.actions(), f.resources(memberID)
	owner.require("DELETE", userAction(ownerID, ""), nil, 400, "InvalidInput", "")
	owner.require("DELETE", userAction(memberID, ""), nil, 409, "AccountDispositionRequired", "")
	if f.actions() != before || f.resources(memberID) != resources {
		t.Fatal("denied deletion changed history, quota, members or versions")
	}

	// A trigger failure after the password and sessions were written must
	// roll back both changes and leave the old browser usable.
	f.exec(`ALTER TABLE oxi_go.account_actions ADD CONSTRAINT reject_reset_fixture
	  CHECK (action<>'account.password_reset') NOT VALID`)
	owner.require("PUT", userAction(memberID, "/password"), map[string]string{"new_password": temporary}, 503, "unavailable", "")
	f.exec(`ALTER TABLE oxi_go.account_actions DROP CONSTRAINT reject_reset_fixture`)
	member.require("GET", original, nil, 200, "", "")
	if f.actions() != before {
		t.Fatal("failed reset committed an action")
	}
	f.raceIssuance(store, memberID, pw, "password", func() reply {
		return owner.request("PUT", userAction(memberID, "/password"), map[string]string{"new_password": temporary}, "")
	})
	member.require("GET", original, nil, 401, "unauthenticated", "")
	member.require("GET", historical, nil, 401, "unauthenticated", "")
	member.require("GET", archive, nil, 401, "unauthenticated", "")
	member.require("POST", "/api/auth/refresh", nil, 401, "unauthenticated", "")
	member.login(memberName, pw, 401)
	member.login(memberName, temporary, 200)
	if me := readSelf(t, member.require("GET", "/api/auth/me", nil, 200, "", "")); !me.PasswordPending {
		t.Fatal("replacement password did not force recovery")
	}
	member.require("GET", original, nil, 403, "PasswordChangeRequired", "")
	member.require("GET", historical, nil, 403, "PasswordChangeRequired", "")
	member.require("GET", archive, nil, 403, "PasswordChangeRequired", "")
	member.require("PUT", "/api/auth/change-password", map[string]string{"current_password": temporary, "new_password": next}, 200, "", "")
	if wire := member.require("GET", original, nil, 200, "", ""); string(wire) != currentBytes {
		t.Fatal("password recovery changed downloadable bytes")
	}

	f.raceIssuance(store, memberID, next, "active", func() reply {
		return owner.request("PUT", userAction(memberID, "/active"), map[string]bool{"active": false}, "")
	})
	member.require("GET", "/api/auth/me", nil, 401, "unauthenticated", "")
	member.login(memberName, next, 401)
	owner.require("POST", "/api/admin/transfer-ownership", map[string]any{"new_owner_id": memberID}, 400, "InvalidInput", "")
	before = f.actions()
	owner.require("PUT", userAction(memberID, "/active"), map[string]bool{"active": false}, 200, "", "")
	if f.actions() != before {
		t.Fatal("repeating deactivation added an action despite no transition")
	}
	owner.require("PUT", userAction(memberID, "/active"), map[string]bool{"active": true}, 200, "", "")
	member.require("POST", "/api/auth/refresh", nil, 401, "unauthenticated", "")
	member.login(memberName, next, 200)
	owner.require("PUT", userAction(memberID, "/role"), map[string]string{"role": "owner"}, 400, "InvalidInput", "")
	owner.require("PUT", userAction(memberID, "/role"), map[string]string{"role": "admin"}, 200, "", "")
	member.require("GET", "/api/auth/me", nil, 401, "unauthenticated", "")
	member.login(memberName, next, 200)
	member.require("GET", "/api/admin/sessions", nil, 200, "", "")
	owner.require("PUT", userAction(memberID, "/role"), map[string]string{"role": "user"}, 200, "", "")
	member.require("GET", "/api/admin/sessions", nil, 401, "unauthenticated", "")
	member.login(memberName, next, 200)
	member.require("GET", "/api/admin/sessions", nil, 403, "forbidden", "")
	if wire := member.require("GET", original, nil, 200, "", ""); string(wire) != currentBytes || f.resources(memberID) != resources {
		t.Fatal("eligibility transitions changed personal resources")
	}

	// Both requests authenticate with the old owner's cookie. The winner
	// stops at the DB update while the second waits for the shared actor's
	// issuance guard, then loses against the newly revoked session.
	release := f.blockUpdate("role")
	winner, loser := make(chan reply, 1), make(chan reply, 1)
	transfer := func(target contract.UserID) reply {
		return owner.request("POST", "/api/admin/transfer-ownership", map[string]any{"new_owner_id": target}, "")
	}
	go func() { winner <- transfer(memberID) }()
	f.awaitWait("UPDATE oxi_go.users SET role='admin'")
	go func() { loser <- transfer(adminID) }()
	f.awaitWait("hashtextextended('oxi_go:password:")
	release()
	if w, l := <-winner, <-loser; w.err != nil || w.status != 200 || l.err != nil || l.status != 401 {
		t.Fatalf("ownership race returned %d and %d", w.status, l.status)
	}
	var ownerCount, transfers int
	var currentOwner string
	must(t, f.pool.QueryRow(ctx, `SELECT count(*),min(id::text) FROM oxi_go.users WHERE role='owner'`).Scan(&ownerCount, &currentOwner))
	must(t, f.pool.QueryRow(ctx, `SELECT count(*) FROM oxi_go.account_actions WHERE action='account.ownership_transferred'`).Scan(&transfers))
	if ownerCount != 1 || currentOwner != string(memberID) || transfers != 1 {
		t.Fatal("concurrent handoff produced an ineligible owner set or duplicate record")
	}
	if _, err := f.pool.Exec(ctx, `UPDATE oxi_go.users SET role='owner' WHERE id=$1`, adminID); err == nil {
		t.Fatal("database allowed a second owner")
	}
	owner.require("GET", "/api/auth/me", nil, 401, "unauthenticated", "")
	member.require("GET", "/api/auth/me", nil, 401, "unauthenticated", "")
	peer.require("GET", "/api/admin/sessions", nil, 200, "", "")
	member.login(memberName, next, 200)
	owner.login("lifecycle-owner", pw, 200)
	peer.login(adminName, pw, 200)
	if old, fresh := readSelf(t, owner.require("GET", "/api/auth/me", nil, 200, "", "")),
		readSelf(t, member.require("GET", "/api/auth/me", nil, 200, "", "")); old.Full.User.Role != "admin" || fresh.Full.User.Role != "owner" {
		t.Fatal("fresh cookies did not reflect both new ranks")
	}
	if originalWire, historicalWire := member.require("GET", original, nil, 200, "", ""), member.require("GET", historical, nil, 200, "", ""); string(originalWire) != currentBytes || string(historicalWire) != firstBytes || f.resources(memberID) != resources {
		t.Fatal("ownership handoff changed file bytes, retained versions, team membership or quotas")
	}
	if archiveWire := member.require("GET", archive, nil, 200, "", ""); sha256.Sum256(archiveWire) != sha256.Sum256(archiveBytes) {
		t.Fatal("ownership handoff changed the previously prepared archive")
	}
}

func (f lifecycleFixture) resources(id contract.UserID) (state string) {
	f.t.Helper()
	must(f.t, f.pool.QueryRow(f.t.Context(), `SELECT concat_ws(':',q.used,q.quota,dq.used,dq.quota,
	  (SELECT count(*) FROM oxi_go.nodes WHERE owner_id=$1),
	  (SELECT count(*) FROM oxi_go.versions WHERE file_id IN (SELECT id FROM oxi_go.nodes WHERE owner_id=$1)),
	  (SELECT count(*) FROM oxi_go.team_direct_members WHERE user_id=$1),
	  (SELECT count(*) FROM oxi_go.members WHERE user_id=$1),
	  (SELECT count(*) FROM oxi_go.grants WHERE user_id=$1))
	  FROM oxi_go.user_quota q JOIN oxi_go.drives d ON d.default_for=q.id JOIN oxi_go.drive_quota dq ON dq.id=d.id WHERE q.id=$1`, id).Scan(&state))
	return
}

func publishLifecycleFile(t *testing.T, b *browser, root, data string, base contract.UploadReceipt) (receipt contract.UploadReceipt) {
	t.Helper()
	const path = "/api/web/uploads"
	digest := sha256.Sum256([]byte(data))
	in := contract.CreateUpload{FolderID: contract.FolderID(root), Name: "retained-fixture.txt",
		SizeBytes: int64(len(data)), SHA256: digest, Conflict: contract.Fail}
	if base.VersionID != "" {
		in.Conflict, in.FileID, in.BaseVersion = contract.Replace, base.File.ID, base.VersionID
	}
	send := func(method, route, body, contentType string, headers map[string]string, expected int) []byte {
		t.Helper()
		r, err := http.NewRequest(method, b.origin+route, strings.NewReader(body))
		must(t, err)
		r.Header.Set("Origin", b.origin)
		r.Header.Set("X-CSRF-Token", b.cookie("oxicloud_csrf"))
		r.Header.Set("Content-Type", contentType)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		resp, err := b.client.Do(r)
		must(t, err)
		defer resp.Body.Close()
		wire, err := io.ReadAll(resp.Body)
		must(t, err)
		if resp.StatusCode != expected {
			t.Fatalf("%s %s returned %d, want %d", method, route, resp.StatusCode, expected)
		}
		return wire
	}
	declaration, err := json.Marshal(in)
	must(t, err)
	var status contract.UploadStatus
	must(t, json.Unmarshal(send("POST", path, string(declaration), "application/json", map[string]string{"Idempotency-Key": core.NewID()}, 201), &status))
	send("PUT", path+"/"+status.ID+"/parts/0", data, "application/octet-stream", map[string]string{"X-Part-SHA256": fmt.Sprintf("%x", digest)}, 200)
	must(t, json.Unmarshal(b.require("POST", path+"/"+status.ID+"/complete", nil, 200, "", ""), &receipt))
	return
}

func createLifecycleArchive(t *testing.T, b *browser, file contract.FileID) string {
	t.Helper()
	const path = "/api/web/archives"
	body, err := json.Marshal(contract.CreateArchive{FileIDs: []contract.FileID{file}})
	must(t, err)
	r, err := http.NewRequest("POST", b.origin+path, strings.NewReader(string(body)))
	must(t, err)
	r.Header.Set("Origin", b.origin)
	r.Header.Set("X-CSRF-Token", b.cookie("oxicloud_csrf"))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", core.NewID())
	resp, err := b.client.Do(r)
	must(t, err)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("existing archive route returned %d, want 202", resp.StatusCode)
	}
	var state contract.ArchiveStatus
	must(t, json.NewDecoder(resp.Body).Decode(&state))
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		switch state.State {
		case contract.ArchiveReady:
			return state.DownloadURL
		case contract.ArchiveFailed, contract.ArchiveExpired:
			t.Fatalf("archive unexpectedly became %s", state.State)
		}
		select {
		case <-ctx.Done():
			t.Fatal("archive did not finish preparing")
		case <-tick.C:
			must(t, json.Unmarshal(b.require("GET", path+"/"+state.ID, nil, 200, "", ""), &state))
		}
	}
}

func (f lifecycleFixture) blockUpdate(column string) func() {
	f.t.Helper()
	ctx := f.t.Context()
	f.exec(`DROP TRIGGER IF EXISTS hold_lifecycle_write ON oxi_go.users;
	  CREATE OR REPLACE FUNCTION oxi_go.hold_lifecycle_fixture_write() RETURNS trigger
	  LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(302299); RETURN NEW; END $$`)
	f.exec(`CREATE TRIGGER hold_lifecycle_write BEFORE UPDATE OF ` + column + ` ON oxi_go.users
	  FOR EACH ROW EXECUTE FUNCTION oxi_go.hold_lifecycle_fixture_write()`)
	barrier, err := f.pool.Begin(ctx)
	must(f.t, err)
	_, err = barrier.Exec(ctx, `SELECT pg_advisory_xact_lock(302299)`)
	must(f.t, err)
	release := sync.OnceFunc(func() {
		timeout, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		must(f.t, barrier.Rollback(timeout))
	})
	f.t.Cleanup(release)
	return release
}

func (f lifecycleFixture) awaitWait(fragment string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), 6*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var blocked bool
		must(f.t, f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname=current_database()
		  AND wait_event='advisory' AND strpos(query,$1)>0)`, fragment).Scan(&blocked))
		if blocked {
			return
		}
		select {
		case <-ctx.Done():
			f.t.Fatalf("operation never reached the PostgreSQL advisory barrier: %s", fragment)
		case <-tick.C:
		}
	}
}

func (f lifecycleFixture) raceIssuance(store core.Store, target contract.UserID, old, column string, mutate func() reply) {
	f.t.Helper()
	ctx := f.t.Context()
	var encoded []byte
	must(f.t, f.pool.QueryRow(ctx, `SELECT password FROM oxi_go.users WHERE id=$1`, target).Scan(&encoded))
	if !core.VerifyIdentityPassword(old, encoded) {
		f.t.Fatal("fixture did not verify the current credential before racing")
	}
	release := f.blockUpdate(column)
	mutation, issuance := make(chan reply, 1), make(chan error, 1)
	go func() { mutation <- mutate() }()
	f.awaitWait("UPDATE oxi_go.users SET " + column + "=")
	session := candidate(string(target))
	go func() {
		_, err := store.IssueIdentityPasswordSession(ctx, session, encoded)
		issuance <- err
	}()
	f.awaitWait("hashtextextended('oxi_go:password:")
	release()
	if result := <-mutation; result.err != nil || result.status != 200 {
		f.t.Fatalf("%s mutation returned %d", column, result.status)
	}
	if err := <-issuance; !errors.Is(err, core.ErrCredentials) {
		f.t.Fatal("pre-transition credential issued a usable session")
	}
	if _, _, err := store.Resolve(ctx, session.Token, false); !errors.Is(err, core.ErrSession) {
		f.t.Fatal("rejected issuance published an access token")
	}
	if _, _, err := store.Resolve(ctx, session.Refresh, true); !errors.Is(err, core.ErrSession) {
		f.t.Fatal("rejected issuance published a refresh token")
	}
}

func (f lifecycleFixture) externalUpgrade(backend core.LifecycleStore, store core.Store, externalID contract.UserID, old, next string) {
	t, ctx := f.t, f.t.Context()
	external := candidate(string(externalID))
	p := external.Principal
	p.Kind, p.Scopes = contract.ExternalUser, []string{"security:rw"}
	access, refresh, csrf := core.DigestToken(external.Token), core.DigestToken(external.Refresh), core.DigestToken(external.CSRF)
	f.exec(`INSERT INTO oxi_go.sessions(id,user_id,token,refresh,csrf,scopes,expires_at,access_expires_at)
	  VALUES($1,$2,$3,$4,$5,$6,clock_timestamp()+interval '1 day',clock_timestamp()+interval '15 minutes')`,
		p.SessionID, p.UserID, access[:], refresh[:], csrf[:], p.Scopes)
	group := core.NewID()
	f.exec(`INSERT INTO oxi_go.groups(id,name) VALUES($1,'Invited team')`, group)
	f.exec(`INSERT INTO oxi_go.members(user_id,group_id) VALUES($1,$2)`, externalID, group)
	f.exec(`UPDATE oxi_go.users SET ui_preferences='{"view":"list"}',notify_on_share=false WHERE id=$1`, externalID)
	cmd := identity.LifecycleCommand{Action: identity.UpgradeAccount, Password: next}
	requireRefusal := func(use core.LifecycleStore, key string) {
		t.Helper()
		_, err := use.ChangeAccount(ctx, p, cmd)
		var refusal *identity.LifecycleError
		if !errors.As(err, &refusal) || refusal.Key != key {
			t.Fatalf("synthetic external upgrade expected %s", key)
		}
	}
	before := f.actions()
	closed := backend
	closed.DisableRegistration = true
	requireRefusal(closed, "RegistrationDisabled")
	otherDomain := backend
	otherDomain.AllowedEmailDomains = []string{"other.invalid"}
	requireRefusal(otherDomain, "RegistrationDomainNotAllowed")
	cmd.Password = ""
	requireRefusal(backend, "PasswordRequired")
	cmd.Password = next
	if f.actions() != before {
		t.Fatal("self-upgrade denial changed the action log")
	}
	// The fixture supplies a synthetic external session because the product
	// cookie resolver admits local internal users while providers are off.
	result, err := backend.ChangeAccount(ctx, p, cmd)
	must(t, err)
	me, ok := result.(identity.LifecycleSelfUser)
	if !ok || me.Full.User.ID != string(externalID) || me.Full.User.External || me.Notify ||
		string(me.Preferences) != `{"view": "list"}` || me.Full.Quota != *backend.DefaultUserQuota || f.actions() != before+1 {
		t.Fatal("external upgrade did not preserve identity, preferences or the required quota")
	}
	var revoked, member bool
	must(t, f.pool.QueryRow(ctx, `SELECT revoked,EXISTS(SELECT FROM oxi_go.members WHERE user_id=$2 AND group_id=$3) FROM oxi_go.sessions WHERE id=$1`,
		p.SessionID, externalID, group).Scan(&revoked, &member))
	if !revoked || !member {
		t.Fatal("external upgrade retained a stale session or lost a team relationship")
	}
	if _, err := store.Login(ctx, *me.Full.User.Username, old); !errors.Is(err, core.ErrCredentials) {
		t.Fatal("pre-upgrade credential became eligible")
	}
	_, err = store.Login(ctx, *me.Full.User.Username, next)
	must(t, err)
}
