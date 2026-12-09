package operations_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	pgoperations "github.com/AtalayaLabs/OxiCloud/internal/postgres/operations"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	listPath   = "/api/admin/operations"
	exportPath = listPath + "/export"
	uploadPath = "/api/web/uploads"
	password   = "fixture-password-r3a"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func database(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("OXICLOUD_R3A_TEST_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_R3A_TEST_PG to the dedicated loopback test fixture")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.User != "r3a_test" || cfg.ConnConfig.Database != "r3a_operations" ||
		len(cfg.ConnConfig.Fallbacks) != 0 || cfg.ConnConfig.TLSConfig != nil {
		t.Fatal("expected the dedicated r3a_test/r3a_operations loopback fixture")
	}
	admin, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(admin.Close)
	name := "r3a_" + strings.ReplaceAll(core.NewID(), "-", "")
	quoted := pgx.Identifier{name}.Sanitize()
	_, err = admin.Exec(t.Context(), "CREATE DATABASE "+quoted)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := admin.Exec(ctx, "DROP DATABASE "+quoted)
		must(t, err)
	})
	child := cfg.Copy()
	child.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(t.Context(), child)
	must(t, err)
	t.Cleanup(pool.Close)
	var version string
	must(t, pool.QueryRow(t.Context(), `SHOW server_version`).Scan(&version))
	t.Logf("PostgreSQL %s at 127.0.0.1:%d, database %s", version, cfg.ConnConfig.Port, name)
	return pool
}

type browser struct {
	url    string
	client *http.Client
}

func newBrowser(t *testing.T, address string) browser {
	jar, err := cookiejar.New(nil)
	must(t, err)
	return browser{address, &http.Client{Jar: jar, Timeout: 15 * time.Second}}
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (b browser) call(t *testing.T, method, path string, body []byte, headers map[string]string, status int) response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, b.url+path, bytes.NewReader(body))
	must(t, err)
	req.Header.Set("Origin", b.url)
	for _, c := range b.client.Jar.Cookies(req.URL) {
		if c.Name == "oxicloud_csrf" {
			req.Header.Set("X-CSRF-Token", c.Value)
		}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := b.client.Do(req)
	must(t, err)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	must(t, err)
	if res.StatusCode != status {
		t.Fatalf("%s %s status %d, want %d: %s", method, req.URL.Path, res.StatusCode, status, raw)
	}
	t.Logf("%s %s HTTP %d SHA256=%x", method, req.URL.Path, status, sha256.Sum256(raw))
	return response{status, res.Header, raw}
}

func (r response) expectError(t *testing.T, kind string) {
	t.Helper()
	var got map[string]string
	must(t, json.Unmarshal(r.body, &got))
	if len(got) != 2 || got["error_type"] != kind || got["message"] == "" || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected HTTP %d error %s with headers %v", r.status, r.body, r.header)
	}
}

func encode(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	must(t, err)
	return data
}

func (b browser) get(t *testing.T, path string, params url.Values) response {
	t.Helper()
	return b.call(t, http.MethodGet, path+"?"+params.Encode(), nil, nil, 200)
}

func (b browser) login(t *testing.T, user string) {
	t.Helper()
	b.call(t, http.MethodPost, "/api/auth/login", encode(t, map[string]string{"username": user, "password": password}),
		map[string]string{"Content-Type": "application/json"}, 200)
}

func (b browser) principal(t *testing.T, store core.Store) contract.Principal {
	t.Helper()
	address, err := url.Parse(b.url + "/api/auth/me")
	must(t, err)
	for _, c := range b.client.Jar.Cookies(address) {
		if c.Name == "oxicloud_session" {
			p, _, err := store.Resolve(t.Context(), c.Value, false)
			must(t, err)
			return p
		}
	}
	t.Fatal("missing browser session")
	return contract.Principal{}
}

type recordingCatalog struct{ core.Store }

func (c recordingCatalog) PublishUpload(ctx context.Context, tx pgx.Tx, p pgupload.Publication) (contract.PublishedFile, contract.VersionID, error) {
	file, version, err := c.Store.PublishUpload(ctx, tx, p)
	if err != nil {
		return file, version, err
	}
	var drive, actor string
	if err = tx.QueryRow(ctx, `SELECT n.drive_id,u.username FROM oxi_go.nodes n CROSS JOIN oxi_go.users u
 WHERE n.id=$1 AND u.id=$2`, file.ID, p.Principal.UserID).Scan(&drive, &actor); err != nil {
		return file, version, err
	}
	fileID, versionID, parent := string(file.ID), string(version), string(file.FolderID)
	action := operations.UploadCommitted
	if p.Declaration.Conflict == contract.Replace {
		action = operations.ContentReplaced
	}
	declaration, err := json.Marshal(p.Declaration)
	if err != nil {
		return file, version, err
	}
	err = pgoperations.Record(ctx, tx, operations.Append{Event: operations.Event{
		Actor:  operations.Actor{Kind: operations.UserActor, ID: string(p.Principal.UserID), Name: &actor},
		Action: action, DriveID: &drive, Target: operations.Target{Kind: operations.FileTarget, ID: fileID, Name: &file.Name},
		OperationID: operations.OperationID(p.UploadID), ParentAfterID: &parent, FileID: &fileID, VersionID: &versionID,
	}, Fingerprint: sha256.Sum256(declaration)})
	return file, version, err
}

func (b browser) stage(t *testing.T, root, name, data string, previous contract.UploadReceipt, status int) string {
	t.Helper()
	digest := sha256.Sum256([]byte(data))
	decl := contract.CreateUpload{FolderID: contract.FolderID(root), Name: name,
		SizeBytes: int64(len(data)), SHA256: digest, Conflict: contract.Fail}
	if previous.VersionID != "" {
		decl.Conflict, decl.FileID, decl.BaseVersion = contract.Replace, previous.File.ID, previous.VersionID
	}
	res := b.call(t, http.MethodPost, uploadPath, encode(t, decl),
		map[string]string{"Content-Type": "application/json", "Idempotency-Key": core.NewID()}, status)
	if status != 201 {
		res.expectError(t, "not_found")
		return ""
	}
	var session contract.UploadStatus
	must(t, json.Unmarshal(res.body, &session))
	b.call(t, http.MethodPut, uploadPath+"/"+session.ID+"/parts/0", []byte(data),
		map[string]string{"Content-Type": "application/octet-stream", "X-Part-SHA256": fmt.Sprintf("%x", digest)}, 200)
	return session.ID
}

func (b browser) complete(t *testing.T, id string, status int) contract.UploadReceipt {
	t.Helper()
	r := b.call(t, http.MethodPost, uploadPath+"/"+id+"/complete", nil, nil, status)
	var receipt contract.UploadReceipt
	if status == 200 {
		must(t, json.Unmarshal(r.body, &receipt))
	} else {
		r.expectError(t, "unavailable")
	}
	return receipt
}

func fixtureGate(store core.Store, api *webbase.API) operations.AdminGate {
	return func(r *http.Request) (operations.AdminAccess, error) {
		p, err := api.AuthenticateUpload(r, false)
		if errors.Is(err, upload.ErrUnauthenticated) {
			return operations.AdminAccess{}, operations.ErrUnauthenticated
		}
		if err != nil {
			return operations.AdminAccess{}, err
		}
		access := operations.AdminAccess{UserID: string(p.UserID)}
		var role string
		err = store.Pool.QueryRow(r.Context(), `SELECT u.role FROM oxi_go.users u JOIN oxi_go.sessions s ON s.user_id=u.id
 WHERE u.id=$1 AND u.active AND NOT u.external AND s.id=$2 AND NOT s.revoked
 AND s.access_expires_at>clock_timestamp() AND s.expires_at>clock_timestamp()`, p.UserID, p.SessionID).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return access, operations.ErrUnauthenticated
		}
		if err != nil {
			return access, err
		}
		if (role == "owner" || role == "admin") && slices.Contains(p.Scopes, "admin:ro") {
			access.Scope = operations.ServerAdmin
		} else if slices.Contains(p.Scopes, "fixture:drive_admin") {
			access.Scope = "drive_admin"
		}
		return access, nil
	}
}

func fixture(t *testing.T, pool *pgxpool.Pool) *httptest.Server {
	t.Helper()
	paths := migrations.Paths{Objects: t.TempDir(), Staging: t.TempDir(), Archives: t.TempDir()}
	must(t, migrations.ApplyR2Fixture(t.Context(), pool, paths))
	_, err := pool.Exec(t.Context(), pgoperations.Schema)
	must(t, err)
	objects, err := objectstore.New(paths.Objects)
	must(t, err)
	t.Cleanup(func() { must(t, objects.Close()) })
	coreStore := core.Store{Pool: pool}
	repo, err := pgupload.New(pool, coreStore, recordingCatalog{coreStore}, coreStore, objectstore.Backend, pgupload.DefaultLimits())
	must(t, err)
	uploads, err := upload.NewService(repo, objects, paths.Staging, upload.DefaultConfig())
	must(t, err)
	api, err := webbase.New(coreStore, "r3a-fixture", "")
	must(t, err)
	mux := http.NewServeMux()
	api.Register(mux, fixtureDownloads(t, coreStore, api, objects, paths.Archives))
	upload.Register(mux, uploads, api.AuthenticateUpload)
	must(t, operations.Register(mux, pgoperations.Store{Pool: pool}, fixtureGate(coreStore, api), "", sha256.Sum256([]byte("isolated fixture cursor key"))))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Logf("loopback HTTP %s using browser session cookies and session-bound CSRF on uploads", server.URL)
	return server
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	_, err := pool.Exec(t.Context(), sql, args...)
	must(t, err)
}

func teamDrive(t *testing.T, pool *pgxpool.Pool, owner, member string) (drive, root, grant string) {
	t.Helper()
	drive, root, grant = core.NewID(), core.NewID(), core.NewID()
	must(t, pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO oxi_go.drives(id,root_id,name,kind) VALUES($1,$2,'Operations Team','shared')`, []any{drive, root}},
			{`INSERT INTO oxi_go.nodes(id,drive_id,kind,name,owner_id) VALUES($1,$2,'folder','Operations Team',$3)`, []any{root, drive, owner}},
			{`INSERT INTO oxi_go.drive_quota(id) VALUES($1)`, []any{drive}},
			{`INSERT INTO oxi_go.grants(id,node_id,user_id,level) VALUES($1,$2,$3,3),($4,$2,$5,2)`, []any{core.NewID(), root, owner, grant, member}},
		} {
			if _, err := tx.Exec(t.Context(), stmt.sql, stmt.args...); err != nil {
				return err
			}
		}
		return nil
	}))
	return
}

func TestOperationsPostgresHTTP(t *testing.T) {
	pool := database(t)
	server := fixture(t, pool)
	owner, member, anonymous := newBrowser(t, server.URL), newBrowser(t, server.URL), newBrowser(t, server.URL)
	setup := owner.call(t, http.MethodPost, "/api/setup", encode(t, map[string]string{
		"username": "ops-owner", "email": "ops-owner@example.invalid", "password": password,
	}), map[string]string{"Content-Type": "application/json"}, 201)
	var user core.User
	must(t, json.Unmarshal(setup.body, &user))
	memberID := core.NewID()
	exec(t, pool, `INSERT INTO oxi_go.users(id,username,email,password,role) VALUES($1,'ops-member','ops-member@example.invalid',$2,'user')`,
		memberID, core.HashPassword(password, nil))
	exec(t, pool, `INSERT INTO oxi_go.user_quota(id) VALUES($1)`, memberID)
	drive, root, grant := teamDrive(t, pool, user.ID, memberID)
	otherDrive, _, _ := teamDrive(t, pool, user.ID, memberID)
	owner.login(t, "ops-owner")
	member.login(t, "ops-member")
	coreStore := core.Store{Pool: pool}
	ownerPrincipal, memberPrincipal := owner.principal(t, coreStore), member.principal(t, coreStore)
	exec(t, pool, `UPDATE oxi_go.sessions SET scopes=array_append(scopes,'admin:ro') WHERE id=$1`, ownerPrincipal.SessionID)
	for _, path := range []string{listPath, exportPath} {
		anonymous.call(t, http.MethodGet, path, nil, nil, 401).expectError(t, "unauthenticated")
		member.call(t, http.MethodGet, path, nil, nil, 403).expectError(t, "forbidden")
		owner.call(t, http.MethodGet, path, nil, map[string]string{"Sec-Fetch-Site": "cross-site"}, 403).expectError(t, "forbidden")
	}
	exec(t, pool, `UPDATE oxi_go.sessions SET scopes=array_append(scopes,'fixture:drive_admin') WHERE id=$1`, memberPrincipal.SessionID)
	for _, path := range []string{listPath, exportPath} {
		member.call(t, http.MethodGet, path+"?drive_id="+drive, nil, nil, 403).expectError(t, "forbidden")
	}
	for _, query := range []string{"limit=201", "limit=2&limit=4", "drive_scope=mine", "actor_kind=user", "until=2025-01-01T00:00:00%2B00:00", "from=0001-01-01T00:00:00Z",
		"from=2025-01-01T00:00:00Z&until=2025-01-01T00:00:00Z", "from=2025-01-01T00:00:00.1234567Z"} {
		owner.call(t, http.MethodGet, listPath+"?"+query, nil, nil, 400).expectError(t, "invalid_request")
	}
	const name = `=report, 2026.txt`
	reports, err := coreStore.CreateFolder(t.Context(), ownerPrincipal, root, "Reports")
	must(t, err)
	firstID := owner.stage(t, reports.ID, name, "first fixture bytes", contract.UploadReceipt{}, 201)
	first := owner.complete(t, firstID, 200)
	if replay := owner.complete(t, firstID, 200); replay != first || first.SHA256 != sha256.Sum256([]byte("first fixture bytes")) {
		t.Fatalf("unexpected upload/replay: %+v %+v", first, replay)
	}
	secondID := member.stage(t, reports.ID, name, "replacement fixture bytes", first, 201)
	second := member.complete(t, secondID, 200)
	if second.File.ID != first.File.ID || second.VersionID == first.VersionID || second.SHA256 != sha256.Sum256([]byte("replacement fixture bytes")) {
		t.Fatalf("unexpected replacement: %+v", second)
	}
	t.Logf("published file=%s upload=%s replacement=%s original SHA256=%x replacement SHA256=%x", first.File.ID, firstID, secondID, first.SHA256[:], second.SHA256[:])
	failedID := owner.stage(t, root, "rollback.txt", "rollback fixture bytes", contract.UploadReceipt{}, 201)
	exec(t, pool, `ALTER TABLE oxi_go.operation_events ADD CONSTRAINT fixture_reject CHECK (target_name IS DISTINCT FROM 'rollback.txt')`)
	owner.complete(t, failedID, 503)
	var count int
	must(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM oxi_go.nodes WHERE drive_id=$1 AND name='rollback.txt'`, drive).Scan(&count))
	if count != 0 {
		t.Fatal("publication survived an operation insert failure")
	}
	var used int64
	must(t, pool.QueryRow(t.Context(), `SELECT used FROM oxi_go.drive_quota WHERE id=$1`, drive).Scan(&used))
	if used != second.SizeBytes {
		t.Fatalf("failed publication left quota usage %d", used)
	}
	exec(t, pool, `ALTER TABLE oxi_go.operation_events DROP CONSTRAINT fixture_reject`)
	assertChanges(t, pool, coreStore, memberPrincipal, drive, root, grant, second, member)
	var events operations.Page
	res := owner.get(t, listPath, url.Values{"drive_id": {drive}})
	must(t, json.Unmarshal(res.body, &events))
	if len(events.Items) != 2 || events.Items[0].OperationID != operations.OperationID(secondID) || events.Items[1].OperationID != operations.OperationID(firstID) ||
		events.Items[0].Action != operations.ContentReplaced || events.Items[1].Action != operations.UploadCommitted ||
		events.Items[0].Actor.ID != memberID || *events.Items[0].Actor.Name != "ops-member" || *events.Items[1].Target.Name != name ||
		events.Items[0].OccurredAt.Location() != time.UTC || bytes.Contains(res.body, []byte("fingerprint")) || bytes.Contains(res.body, []byte("object_key")) {
		t.Fatalf("unexpected event log %s", res.body)
	}
	assertDownloads(t, owner, member, drive, second)
	assertPages(t, pool, owner, member, user.ID, drive, otherDrive)
	assertActionMatrix(t, pool, user.ID, drive, string(first.File.ID), string(second.VersionID))
	params := url.Values{"drive_id": {drive}}
	owner.get(t, exportPath, params)
	exec(t, pool, `UPDATE oxi_go.users SET role='user' WHERE id=$1`, user.ID)
	for _, path := range []string{listPath, exportPath} {
		owner.call(t, http.MethodGet, path+"?snapshot="+url.QueryEscape(events.Snapshot)+"&drive_id="+drive, nil, nil, 403).expectError(t, "forbidden")
	}
}

func assertChanges(t *testing.T, pool *pgxpool.Pool, c core.Store, p contract.Principal, drive, root, grant string,
	file contract.UploadReceipt, member browser) {
	t.Helper()
	reader := pgoperations.ChangesReader{BeginRead: c.BeginRead}
	q := operations.ChangeQuery{From: time.Now().Add(-time.Hour), Until: time.Now().Add(time.Hour), Order: operations.Modifier, Limit: 1}
	read := func(query operations.ChangeQuery) operations.ChangePage {
		var page operations.ChangePage
		must(t, pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			var err error
			page, err = reader.Read(t.Context(), tx, p, query)
			if err != nil || len(page.Items) == 0 {
				return err
			}
			// Earlier Changes hydration put only the basename in the FileDto path.
			items, err := c.ChangesMetadata(t.Context(), tx, p, []string{string(file.File.ID)})
			if err == nil && items[string(file.File.ID)].Path != "/Reports/"+file.File.Name {
				return fmt.Errorf("nested Changes path = %q", items[string(file.File.ID)].Path)
			}
			return err
		}))
		return page
	}
	first := read(q)
	if len(first.Items) != 1 || first.Next == nil || first.Items[0].ModifierID != string(p.UserID) ||
		first.Items[0].FileID != string(file.File.ID) || first.Items[0].LaneTotal == nil || *first.Items[0].LaneTotal != 1 {
		t.Fatalf("incorrect first Changes lane: %+v", first)
	}
	q.After = first.Next
	second := read(q)
	if len(second.Items) != 1 || second.Next != nil || second.Items[0].ModifierID == string(p.UserID) ||
		second.Items[0].FileID != string(file.File.ID) || *second.Items[0].LaneTotal != 1 ||
		!second.Items[0].OccurredAt.Before(first.Items[0].OccurredAt) {
		t.Fatalf("incorrect second Changes lane: %+v", second)
	}
	q.Order, q.After, q.PersonID = operations.ChangedAt, nil, string(p.UserID)
	if page := read(q); len(page.Items) != 1 || page.Items[0].LaneTotal != nil {
		t.Fatalf("incorrect Changes person drill-in: %+v", page)
	}
	// Revoking access after the first page must hide current file touches and counts.
	must(t, pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `SELECT singleton FROM oxi_go.policy_fence FOR UPDATE`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `DELETE FROM oxi_go.grants WHERE id=$1`, grant)
		return err
	}))
	if page := read(q); len(page.Items) != 0 || page.Next != nil {
		t.Fatalf("revoked member sees Changes: %+v", page)
	}
	member.stage(t, root, "denied.txt", "never committed", contract.UploadReceipt{}, 404)
	var count int
	must(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM oxi_go.operation_events WHERE drive_id=$1`, drive).Scan(&count))
	if count != 2 {
		t.Fatalf("expected two committed content touches, got %d", count)
	}
	t.Log("Changes modifier pages returned one visible file per actor, drill-in omitted lane totals, and revocation hid both rows and counts")
}

func folderEvent(actor, drive, target string, key operations.OperationID, name string) operations.Append {
	actorName := "  +actor\tname"
	return operations.Append{Event: operations.Event{
		Actor: operations.Actor{Kind: operations.UserActor, ID: actor, Name: &actorName}, Action: operations.Renamed,
		DriveID: &drive, Target: operations.Target{Kind: operations.FolderTarget, ID: target, Name: &name}, OperationID: key,
	}, Fingerprint: sha256.Sum256([]byte(name))}
}

func appendEvent(t *testing.T, pool *pgxpool.Pool, event operations.Append) {
	t.Helper()
	must(t, pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		return pgoperations.Record(t.Context(), tx, event)
	}))
}

func assertPages(t *testing.T, pool *pgxpool.Pool, owner, member browser, actor, drive, otherDrive string) {
	t.Helper()
	ctx := t.Context()
	var root, otherRoot string
	must(t, pool.QueryRow(ctx, `SELECT root_id FROM oxi_go.drives WHERE id=$1`, drive).Scan(&root))
	must(t, pool.QueryRow(ctx, `SELECT root_id FROM oxi_go.drives WHERE id=$1`, otherDrive).Scan(&otherRoot))
	old := folderEvent(actor, drive, root, operations.OperationID(core.NewID()), "initial folder name")
	appendEvent(t, pool, old)
	appendEvent(t, pool, old)
	conflict := old
	conflict.Fingerprint = sha256.Sum256([]byte("different semantic command"))
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.nodes SET name='failed rename' WHERE id=$1`, root); err != nil {
			return err
		}
		return pgoperations.Record(ctx, tx, conflict)
	}); !errors.Is(err, operations.ErrConflict) {
		t.Fatalf("duplicate with different semantics error = %v", err)
	}
	var currentName string
	must(t, pool.QueryRow(ctx, `SELECT name FROM oxi_go.nodes WHERE id=$1`, root).Scan(&currentName))
	if currentName != "Operations Team" {
		t.Fatalf("conflict changed real state: %s", currentName)
	}
	other := folderEvent(actor, otherDrive, otherRoot, old.OperationID, "other drive & target in the same batch")
	appendEvent(t, pool, other)
	late := folderEvent(actor, drive, root, operations.OperationID(core.NewID()), "in flight at snapshot")
	tx, err := pool.Begin(ctx)
	must(t, err)
	defer tx.Rollback(ctx)
	must(t, pgoperations.Record(ctx, tx, late))
	const escaped = "\t=SUM(1,2),\"quarter\"\nnext line"
	committed := folderEvent(actor, drive, root, operations.OperationID(core.NewID()), escaped)
	appendEvent(t, pool, committed)
	params := url.Values{"actor_kind": {"user"}, "actor_id": {actor}, "drive_id": {drive}, "action": {"renamed"}, "limit": {"1"}}
	var first operations.Page
	must(t, json.Unmarshal(owner.get(t, listPath, params).body, &first))
	if len(first.Items) != 1 || first.Items[0].OperationID != committed.OperationID || first.NextCursor == nil || first.Snapshot == "" {
		t.Fatalf("incorrect first page: %+v", first)
	}
	must(t, tx.Commit(ctx))
	appended := folderEvent(actor, drive, root, operations.OperationID(core.NewID()), "after snapshot")
	appendEvent(t, pool, appended)
	params.Set("cursor", *first.NextCursor)
	owner.call(t, http.MethodGet, listPath+"?cursor="+url.QueryEscape(*first.NextCursor), nil, nil, 400).expectError(t, "invalid_request")
	member.call(t, http.MethodGet, exportPath+"?"+params.Encode(), nil, nil, 403).expectError(t, "forbidden")
	var second operations.Page
	must(t, json.Unmarshal(owner.get(t, listPath, params).body, &second))
	if len(second.Items) != 1 || second.Items[0].OperationID != old.OperationID || second.NextCursor != nil || second.Snapshot != first.Snapshot {
		t.Fatalf("late commit or new append shifted page two: %+v", second)
	}
	params.Del("cursor")
	params.Set("snapshot", first.Snapshot)
	export := owner.get(t, exportPath, params)
	rows, err := csv.NewReader(bytes.NewReader(export.body)).ReadAll()
	must(t, err)
	if len(rows) != 2 || rows[0][9] != "target_name" || rows[1][4] != "'  +actor\tname" || rows[1][9] != "'"+escaped ||
		rows[1][10] != string(committed.OperationID) || rows[1][1] != first.Items[0].OccurredAt.Format(time.RFC3339Nano) ||
		export.header.Get("X-Operations-Snapshot") != first.Snapshot || export.header.Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(export.header.Get("Content-Type"), "text/csv") || export.header.Get("Content-Disposition") != `attachment; filename="operations.csv"` {
		t.Fatalf("incorrect CSV data or headers: %q %v", export.body, export.header)
	}
	params.Del("snapshot")
	params.Set("cursor", export.header.Get("X-Operations-Next-Cursor"))
	continued := owner.get(t, exportPath, params)
	rows, err = csv.NewReader(bytes.NewReader(continued.body)).ReadAll()
	must(t, err)
	if len(rows) != 2 || rows[1][10] != string(old.OperationID) || continued.header.Get("X-Operations-Next-Cursor") != "" {
		t.Fatalf("incorrect continued export: %q", continued.body)
	}
	params.Del("cursor")
	params.Set("limit", "10")
	params.Set("from", second.Items[0].OccurredAt.Format(time.RFC3339Nano))
	params.Set("until", first.Items[0].OccurredAt.Format(time.RFC3339Nano))
	var bounded operations.Page
	must(t, json.Unmarshal(owner.get(t, listPath, params).body, &bounded))
	if len(bounded.Items) != 2 || bounded.Items[0].OperationID != late.OperationID || bounded.Items[1].OperationID != old.OperationID {
		t.Fatalf("incorrect half-open bounds: %+v", bounded)
	}
	params.Del("from")
	params.Del("until")
	params.Set("drive_id", otherDrive)
	must(t, json.Unmarshal(owner.get(t, listPath, params).body, &bounded))
	if len(bounded.Items) != 1 || bounded.Items[0].Target.ID != otherRoot || bounded.Items[0].OperationID != old.OperationID {
		t.Fatalf("other target of same batch missing: %+v", bounded)
	}
	t.Logf("same snapshot list/export omitted late %s and post-snapshot %s, fresh half-open view included late; escaped CSV SHA256=%x", late.OperationID, appended.OperationID, sha256.Sum256(export.body))
}

func assertActionMatrix(t *testing.T, pool *pgxpool.Pool, actor, drive, file, version string) {
	t.Helper()
	ctx := t.Context()
	batch := operations.OperationID(core.NewID())
	archive, group, grant, share := core.NewID(), core.NewID(), core.NewID(), core.NewID()
	var matrix = []struct {
		action  operations.Action
		kind    operations.TargetKind
		target  string
		drive   *string
		file    *string
		version *string
	}{
		{operations.VersionRestored, operations.FileTarget, file, &drive, &file, &version},
		{operations.Moved, operations.FileTarget, file, &drive, &file, nil},
		{operations.Copied, operations.FileTarget, file, &drive, &file, nil},
		{operations.Trashed, operations.FileTarget, file, &drive, &file, nil},
		{operations.Restored, operations.FileTarget, file, &drive, &file, nil},
		{operations.Purged, operations.FileTarget, file, &drive, &file, nil},
		{operations.DriveCreated, operations.DriveTarget, drive, &drive, nil, nil},
		{operations.DriveUpdated, operations.DriveTarget, drive, &drive, nil, nil},
		{operations.DriveDeleted, operations.DriveTarget, drive, &drive, nil, nil},
		{operations.GroupCreated, operations.GroupTarget, group, nil, nil, nil},
		{operations.GroupUpdated, operations.GroupTarget, group, nil, nil, nil},
		{operations.GroupDeleted, operations.GroupTarget, group, nil, nil, nil},
		{operations.MembershipChanged, operations.GroupTarget, group, nil, nil, nil},
		{operations.QuotaChanged, operations.DriveTarget, drive, &drive, nil, nil},
		{operations.GrantChanged, operations.GrantTarget, grant, &drive, &file, nil},
		{operations.GrantRevoked, operations.GrantTarget, grant, &drive, &file, nil},
		{operations.ShareCreated, operations.ShareTarget, share, &drive, &file, nil},
		{operations.ShareUpdated, operations.ShareTarget, share, &drive, &file, nil},
		{operations.ShareRevoked, operations.ShareTarget, share, &drive, &file, nil},
	}
	must(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for _, row := range matrix {
			event := operations.Append{Event: operations.Event{
				Actor: operations.Actor{Kind: operations.UserActor, ID: actor}, Action: row.action, DriveID: row.drive,
				Target: operations.Target{Kind: row.kind, ID: row.target}, OperationID: batch, FileID: row.file, VersionID: row.version,
			}, Fingerprint: sha256.Sum256([]byte(row.action))}
			if err := pgoperations.Record(ctx, tx, event); err != nil {
				return err
			}
		}
		return nil
	}))
	appendEvent(t, pool, operations.Append{Event: operations.Event{
		Actor: operations.Actor{Kind: operations.ShareActor, ID: share}, Action: operations.DownloadStarted, DriveID: &drive,
		Target: operations.Target{Kind: operations.FileTarget, ID: file}, OperationID: batch, FileID: &file, VersionID: &version,
	}, Fingerprint: sha256.Sum256([]byte(version))})
	appendEvent(t, pool, operations.Append{Event: operations.Event{
		Actor: operations.Actor{Kind: operations.UserActor, ID: actor}, Action: operations.DownloadStarted,
		Target: operations.Target{Kind: operations.ArchiveTarget, ID: archive}, OperationID: batch,
	}, Fingerprint: sha256.Sum256([]byte(archive))})
	var count, admitted int
	must(t, pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE action='download_started')
 FROM oxi_go.operation_events WHERE operation_id=$1`, batch).Scan(&count, &admitted))
	if count != len(matrix)+2 || admitted != 2 {
		t.Fatalf("operation action coverage: recorded %d total with %d admitted deliveries", count, admitted)
	}
	t.Logf("action seed %s persisted %d successful rows including one original intent and one ready ZIP fixture", batch, count)
}
