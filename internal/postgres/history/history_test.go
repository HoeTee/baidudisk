package history_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/history"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	pghistory "github.com/AtalayaLabs/OxiCloud/internal/postgres/history"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func database(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("OXICLOUD_R3F_TEST_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_R3F_TEST_PG to the dedicated local history fixture")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.User != "r3f_test" || cfg.ConnConfig.Database != "r3f_history" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("history fixture requires isolated r3f_test/r3f_history loopback database")
	}
	admin, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(admin.Close)
	name := "r3f_" + strings.ReplaceAll(core.NewID(), "-", "")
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
	var server, db string
	must(t, pool.QueryRow(t.Context(), `SELECT current_setting('server_version'),current_database()`).Scan(&server, &db))
	t.Logf("PostgreSQL %s on loopback port %d, fresh database %s", server, cfg.ConnConfig.Port, db)
	return pool
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (r response) check(t *testing.T, status int, errorType string) {
	t.Helper()
	if r.status != status {
		t.Fatalf("HTTP %d want %d: %s", r.status, status, r.body)
	}
	if errorType != "" {
		var payload map[string]string
		decode(t, r, &payload)
		if payload["error_type"] != errorType || r.header.Get("Cache-Control") != "no-store" {
			t.Fatalf("expected %s with no-store, got %s %v", errorType, r.body, r.header)
		}
	}
}

func decode(t *testing.T, r response, dest any) {
	t.Helper()
	must(t, json.Unmarshal(r.body, dest))
}

type actor struct {
	server *httptest.Server
	client *http.Client
}

func newActor(t *testing.T, s *httptest.Server) actor {
	t.Helper()
	jar, err := cookiejar.New(nil)
	must(t, err)
	return actor{s, &http.Client{Jar: jar, Timeout: 20 * time.Second}}
}

func (a actor) request(method, path string, body io.Reader, headers map[string]string) (response, error) {
	req, err := http.NewRequest(method, a.server.URL+path, body)
	if err != nil {
		return response{}, err
	}
	if method != "GET" && method != "HEAD" {
		req.Header.Set("Origin", a.server.URL)
		for _, c := range a.client.Jar.Cookies(req.URL) {
			if c.Name == "oxicloud_csrf" {
				req.Header.Set("X-CSRF-Token", c.Value)
			}
		}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := a.client.Do(req)
	if err != nil {
		return response{}, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	return response{res.StatusCode, res.Header, raw}, err
}

func (a actor) call(t *testing.T, method, path string, body io.Reader, headers map[string]string) response {
	t.Helper()
	r, err := a.request(method, path, body, headers)
	must(t, err)
	return r
}

func jsonBody(v any) io.Reader {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return bytes.NewReader(b)
}

var jsonHeaders = map[string]string{"Content-Type": "application/json"}

func (a actor) publish(t *testing.T, name, data string, root contract.FolderID, previous contract.UploadReceipt) contract.UploadReceipt {
	t.Helper()
	digest := sha256.Sum256([]byte(data))
	decl := contract.CreateUpload{FolderID: root, Name: name, SizeBytes: int64(len(data)), SHA256: digest, Conflict: contract.Fail}
	if previous.VersionID != "" {
		decl.Conflict, decl.BaseVersion, decl.FileID = contract.Replace, previous.VersionID, previous.File.ID
	}
	const uploads = "/api/web/uploads"
	created := a.call(t, "POST", uploads, jsonBody(decl), map[string]string{"Content-Type": "application/json", "Idempotency-Key": core.NewID()})
	created.check(t, 201, "")
	var status contract.UploadStatus
	decode(t, created, &status)
	if len(data) != 0 {
		a.call(t, "PUT", uploads+"/"+status.ID+"/parts/0", strings.NewReader(data), map[string]string{
			"Content-Type": "application/octet-stream", "X-Part-SHA256": fmt.Sprintf("%x", digest),
		}).check(t, 200, "")
	}
	complete := a.call(t, "POST", uploads+"/"+status.ID+"/complete", nil, nil)
	complete.check(t, 200, "")
	var receipt contract.UploadReceipt
	decode(t, complete, &receipt)
	if receipt.SHA256 != digest || receipt.SizeBytes != int64(len(data)) || receipt.VersionID == previous.VersionID {
		t.Fatalf("bad upload receipt %+v", receipt)
	}
	return receipt
}

type openPause struct {
	contract.ObjectReader
	request chan contract.ObjectRef
	resume  chan struct{}
}

func (r openPause) Open(ctx context.Context, ref contract.ObjectRef) (contract.ReadSeekCloser, error) {
	select {
	case r.request <- ref:
		select {
		case <-r.resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	default:
	}
	return r.ObjectReader.Open(ctx, ref)
}

func TestHistoryPostgresHTTP(t *testing.T) {
	pool := database(t)
	ctx := t.Context()
	paths := migrations.Paths{Objects: t.TempDir(), Staging: t.TempDir(), Archives: t.TempDir()}
	must(t, migrations.ApplyR2Fixture(ctx, pool, paths))
	objects, err := objectstore.New(paths.Objects)
	must(t, err)
	t.Cleanup(func() { must(t, objects.Close()) })
	store := core.Store{Pool: pool}
	repo, err := pgupload.New(pool, store, store, store, objectstore.Backend, pgupload.DefaultLimits())
	must(t, err)
	uploads, err := upload.NewService(repo, objects, paths.Staging, upload.DefaultConfig())
	must(t, err)
	api, err := webbase.New(store, "r3f-history-fixture", "")
	must(t, err)
	archive, err := download.Open(ctx, paths.Archives, api.AuthenticateDownload, pgdownload.Originals(pool, store), objects, pgdownload.Store{Pool: pool, Catalog: store}, download.DefaultLimits())
	must(t, err)
	t.Cleanup(func() { must(t, archive.Close()) })
	must(t, store.RecoverOriginalPins(ctx))
	originals, mux := http.NewServeMux(), http.NewServeMux()
	download.Register(originals, archive)
	api.Register(mux, originals)
	upload.Register(mux, uploads, api.AuthenticateUpload)
	pause := openPause{ObjectReader: objects, request: make(chan contract.ObjectRef), resume: make(chan struct{})}
	history.Register(mux, pghistory.Store{Core: store}, api.AuthenticateDownload, pause)
	server := httptest.NewServer(mux)
	t.Cleanup(func() {
		close(pause.resume)
		server.CloseClientConnections()
		server.Close()
	})
	t.Logf("actual loopback HTTP %s with Web cookie and CSRF authentication", server.URL)
	owner, member, anonymous := newActor(t, server), newActor(t, server), newActor(t, server)
	password := "fixture-password-0a299e"
	ownerAuth := map[string]string{"username": "history-owner", "email": "history-owner@example.invalid", "password": password}
	var ownerUser core.User
	setup := owner.call(t, "POST", "/api/setup", jsonBody(ownerAuth), jsonHeaders)
	setup.check(t, 201, "")
	decode(t, setup, &ownerUser)
	owner.call(t, "POST", "/api/auth/login", jsonBody(ownerAuth), jsonHeaders).check(t, 200, "")
	memberID, drive, root, memberGrant := core.NewID(), core.NewID(), core.NewID(), core.NewID()
	must(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for _, row := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO oxi_go.users(id,username,email,password,role) VALUES($1,'history-member','history-member@example.invalid',$2,'user')`, []any{memberID, core.HashPassword(password, nil)}},
			{`INSERT INTO oxi_go.user_quota(id) VALUES($1)`, []any{memberID}},
			{`INSERT INTO oxi_go.drives(id,root_id,name,kind) VALUES($1,$2,'History Team','shared')`, []any{drive, root}},
			{`INSERT INTO oxi_go.nodes(id,drive_id,kind,name,owner_id) VALUES($1,$2,'folder','History Team',$3)`, []any{root, drive, ownerUser.ID}},
			{`INSERT INTO oxi_go.drive_quota(id) VALUES($1)`, []any{drive}},
			{`INSERT INTO oxi_go.grants(id,node_id,user_id,level) VALUES($1,$2,$3,3),($4,$2,$5,2)`, []any{core.NewID(), root, ownerUser.ID, memberGrant, memberID}},
		} {
			if _, err := tx.Exec(ctx, row.query, row.args...); err != nil {
				return err
			}
		}
		return nil
	}))
	member.call(t, "POST", "/api/auth/login", jsonBody(map[string]string{"username": "history-member", "password": password}), jsonHeaders).check(t, 200, "")
	const name, oldBytes, newBytes = "历史.txt", "first revision has more bytes", "\x00\xff\x01short"
	v1 := owner.publish(t, name, oldBytes, contract.FolderID(root), contract.UploadReceipt{})
	var schemaInstalled bool
	must(t, pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM information_schema.columns WHERE table_schema='oxi_go' AND table_name='versions' AND column_name='created_at')`).Scan(&schemaInstalled))
	if !schemaInstalled {
		_, err = pool.Exec(ctx, pghistory.Schema)
		must(t, err)
	}
	v2 := owner.publish(t, name, newBytes, contract.FolderID(root), v1)
	if v1.File.MIMEType == v2.File.MIMEType {
		t.Fatal("fixture needs distinguishable original MIME types")
	}
	file := "/api/files/" + string(v1.File.ID)
	versions := file + "/versions"
	content := func(id contract.VersionID) string { return versions + "/" + string(id) + "/content" }
	restorePath := versions + "/" + string(v1.VersionID) + "/restore"
	restoreBody := func() io.Reader { return jsonBody(map[string]contract.VersionID{"base_version": v2.VersionID}) }
	list := func(actor actor, query string) history.Page {
		t.Helper()
		r := actor.call(t, "GET", versions+query, nil, nil)
		r.check(t, 200, "")
		var page history.Page
		decode(t, r, &page)
		if r.header.Get("Cache-Control") != "no-store" {
			t.Fatal("history metadata is cacheable")
		}
		return page
	}
	page := list(member, "")
	if page.Current.ID != v2.VersionID || page.Current.CreatedAt == nil || len(page.Retained) != 1 || page.Retained[0].ID != v1.VersionID || !schemaInstalled && page.Retained[0].CreatedAt != nil {
		t.Fatalf("v2 head or retained version changed during migration: %+v", page)
	}
	assertBytes := func(r response, want string, id contract.VersionID) {
		t.Helper()
		r.check(t, 200, "")
		if sha256.Sum256(r.body) != sha256.Sum256([]byte(want)) || r.header.Get("ETag") != id.ETag() || r.header.Get("Content-Length") != fmt.Sprint(len(want)) || r.header.Get("Content-Type") != http.DetectContentType([]byte(want)) {
			t.Fatalf("incorrect immutable bytes or headers: %q %v", r.body, r.header)
		}
		_, params, err := mime.ParseMediaType(r.header.Get("Content-Disposition"))
		must(t, err)
		if params["filename"] != name {
			t.Fatalf("wrong original name %q", params["filename"])
		}
		t.Logf("%s bytes=%d sha256=%x", id, len(r.body), sha256.Sum256(r.body))
	}
	assertBytes(member.call(t, "GET", content(v1.VersionID), nil, nil), oldBytes, v1.VersionID)
	assertBytes(member.call(t, "GET", content(v2.VersionID), nil, nil), newBytes, v2.VersionID)
	assertBytes(owner.call(t, "GET", file+"?original=true", nil, nil), newBytes, v2.VersionID)
	head := member.call(t, "HEAD", content(v1.VersionID), nil, nil)
	head.check(t, 200, "")
	if len(head.body) != 0 || head.header.Get("Content-Length") != fmt.Sprint(len(oldBytes)) {
		t.Fatalf("bad HEAD: %#v", head)
	}
	member.call(t, "GET", content(v1.VersionID), nil, map[string]string{"If-None-Match": v1.VersionID.ETag()}).check(t, 304, "")
	partial := member.call(t, "GET", content(v1.VersionID), nil, map[string]string{"Range": "bytes=1-3", "If-Range": v1.VersionID.ETag()})
	partial.check(t, 206, "")
	if string(partial.body) != oldBytes[1:4] || partial.header.Get("Content-Range") != fmt.Sprintf("bytes 1-3/%d", len(oldBytes)) {
		t.Fatalf("bad ranged response: %#v", partial)
	}
	assertBytes(member.call(t, "GET", content(v1.VersionID), nil, map[string]string{"Range": "bytes=1-3", "If-Range": v2.VersionID.ETag()}), oldBytes, v1.VersionID)
	unsat := member.call(t, "GET", content(v1.VersionID), nil, map[string]string{"Range": "bytes=999-"})
	unsat.check(t, 416, "")
	if unsat.header.Get("Content-Range") != fmt.Sprintf("bytes */%d", len(oldBytes)) || unsat.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("bad unsatisfiable response: %#v", unsat)
	}
	member.call(t, "GET", versions+"?limit=101", nil, nil).check(t, 400, "invalid_request")
	member.call(t, "POST", restorePath, restoreBody(), map[string]string{"Content-Type": "application/json", "Origin": "http://invalid.example"}).check(t, 403, "forbidden")
	anonymous.call(t, "GET", versions, nil, nil).check(t, 401, "unauthenticated")
	other := owner.publish(t, "other.txt", "", contract.FolderID(root), contract.UploadReceipt{})
	member.call(t, "GET", content(other.VersionID), nil, nil).check(t, 404, "not_found")
	member.call(t, "POST", versions+"/"+string(other.VersionID)+"/restore", restoreBody(), jsonHeaders).check(t, 404, "not_found")
	member.call(t, "GET", versions+"?cursor="+url.QueryEscape(string(other.VersionID)), nil, nil).check(t, 404, "not_found")

	assertCatalog := func(head contract.VersionID, usage, versionCount int) {
		t.Helper()
		var version contract.VersionID
		var uq, dq, count, pins int
		must(t, pool.QueryRow(ctx, `SELECT n.current_version,u.used,d.used,
 (SELECT count(*) FROM oxi_go.versions WHERE file_id=n.id),
 (SELECT count(*) FROM oxi_go.object_pins)
 FROM oxi_go.nodes n JOIN oxi_go.user_quota u ON u.id=n.owner_id JOIN oxi_go.drive_quota d ON d.id=n.drive_id WHERE n.id=$1`, v1.File.ID).Scan(&version, &uq, &dq, &count, &pins))
		if version != head || uq != usage || dq != usage || count != versionCount || pins != 0 {
			t.Fatalf("unexpected head=%s user=%d drive=%d count=%d pins=%d", version, uq, dq, count, pins)
		}
		t.Logf("head=%s user=%d drive=%d versions=%d pins=%d", version, uq, dq, count, pins)
	}
	exec := func(sql string, args ...any) { t.Helper(); _, err := pool.Exec(ctx, sql, args...); must(t, err) }
	assertCatalog(v2.VersionID, len(newBytes), 2)
	// User quota fails after the drive charge would have been updated.
	exec(`UPDATE oxi_go.user_quota SET quota=used WHERE id=$1`, ownerUser.ID)
	member.call(t, "POST", restorePath, restoreBody(), jsonHeaders).check(t, 507, "quota_exceeded")
	assertCatalog(v2.VersionID, len(newBytes), 2)
	exec(`UPDATE oxi_go.user_quota SET quota=1099511627776 WHERE id=$1`, ownerUser.ID)
	// Append failure follows the quota and head writes in the real publication transaction.
	exec(`CREATE FUNCTION oxi_go.r3f_fault() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture append failure'; END; $$;
 CREATE TRIGGER r3f_fault BEFORE INSERT ON oxi_go.versions FOR EACH ROW EXECUTE FUNCTION oxi_go.r3f_fault()`)
	member.call(t, "POST", restorePath, restoreBody(), jsonHeaders).check(t, 503, "unavailable")
	exec(`DROP TRIGGER r3f_fault ON oxi_go.versions`)
	assertCatalog(v2.VersionID, len(newBytes), 2)

	type requestResult struct {
		response
		err error
	}
	// Catch a grant expiring while restore is already waiting on the generation.
	func() {
		blocker, err := pool.Begin(ctx)
		must(t, err)
		defer blocker.Rollback(ctx)
		var pid int
		must(t, blocker.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
		var key string
		must(t, blocker.QueryRow(ctx, `SELECT o.key FROM oxi_go.objects o JOIN oxi_go.versions v
 ON (o.backend,o.key)=(v.backend,v.object_key) WHERE v.id=$1 FOR UPDATE OF o`, v1.VersionID).Scan(&key))
		exec(`UPDATE oxi_go.grants SET expires_at=clock_timestamp()+interval '5 seconds' WHERE id=$1`, memberGrant)
		waiting := make(chan requestResult, 1)
		go func() {
			r, err := member.request("POST", restorePath, restoreBody(), jsonHeaders)
			waiting <- requestResult{r, err}
		}()
		deadline := time.Now().Add(4 * time.Second)
		for {
			var blockedBeforeExpiry bool
			must(t, pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity
 WHERE $1=ANY(pg_blocking_pids(pid)) AND query LIKE 'SELECT deleting FROM oxi_go.objects%')
 AND (SELECT expires_at>clock_timestamp() FROM oxi_go.grants WHERE id=$2)`, pid, memberGrant).Scan(&blockedBeforeExpiry))
			if blockedBeforeExpiry {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("restore did not reach the object lock while grant was valid")
			}
			time.Sleep(10 * time.Millisecond)
		}
		_, err = blocker.Exec(ctx, `SELECT pg_sleep_until(expires_at+interval '20 milliseconds') FROM oxi_go.grants WHERE id=$1`, memberGrant)
		must(t, err)
		must(t, blocker.Commit(ctx))
		denied := <-waiting
		must(t, denied.err)
		denied.check(t, 404, "not_found")
		exec(`UPDATE oxi_go.grants SET expires_at=NULL WHERE id=$1`, memberGrant)
		assertCatalog(v2.VersionID, len(newBytes), 2)
		t.Log("grant expired while restore waited on its object lock, then restore rolled back")
	}()

	start := make(chan struct{})
	race := make(chan requestResult, 2)
	for range 2 {
		go func() {
			<-start
			r, err := member.request("POST", restorePath, restoreBody(), jsonHeaders)
			race <- requestResult{r, err}
		}()
	}
	close(start)
	a, b := <-race, <-race
	must(t, a.err)
	must(t, b.err)
	if a.status == 412 {
		a, b = b, a
	}
	a.check(t, 200, "")
	b.check(t, 412, "stale_version")
	var v3 history.Restored
	decode(t, a.response, &v3)
	if v3.VersionID == "" || v3.VersionID == v1.VersionID || v3.VersionID == v2.VersionID || v3.File.ID != v1.File.ID || v3.File.FolderID != v1.File.FolderID || v3.File.Name != name || v3.SourceVersion != v1.VersionID || v3.File.Size != int64(len(oldBytes)) {
		t.Fatalf("bad restore result: %+v", v3)
	}
	t.Log("same-base restore race: one 200 and one 412 stale_version")
	assertCatalog(v3.VersionID, len(oldBytes), 3)
	page = list(member, "?limit=1")
	if page.Current.ID != v3.VersionID || len(page.Retained) != 1 || page.Retained[0].ID != v2.VersionID || page.NextCursor == nil {
		t.Fatalf("bad first history page %+v", page)
	}
	page = list(member, "?limit=1&cursor="+url.QueryEscape(string(*page.NextCursor)))
	if page.Current.ID != v3.VersionID || len(page.Retained) != 1 || page.Retained[0].ID != v1.VersionID || page.NextCursor != nil {
		t.Fatalf("bad terminal history page %+v", page)
	}
	assertBytes(owner.call(t, "GET", file+"?original=true", nil, nil), oldBytes, v3.VersionID)

	// An open historical stream has the same durable pin and GC fence as current originals.
	observedPin := make(chan contract.ObjectRef, 1)
	go func() {
		select {
		case ref := <-pause.request:
			observedPin <- ref
		case <-ctx.Done():
		}
	}()
	stream := make(chan requestResult, 1)
	go func() {
		r, err := member.request("GET", content(v2.VersionID), nil, nil)
		stream <- requestResult{r, err}
	}()
	var protected contract.ObjectRef
	select {
	case protected = <-observedPin:
	case <-time.After(5 * time.Second):
		t.Fatal("no live original pin observed")
	}
	var pins, sharedObjects int
	must(t, pool.QueryRow(ctx, `SELECT count(*) FROM oxi_go.object_pins WHERE kind='original' AND backend=$1 AND object_key=$2`, protected.Backend, protected.Key).Scan(&pins))
	must(t, pool.QueryRow(ctx, `SELECT count(DISTINCT (backend,object_key)) FROM oxi_go.versions WHERE file_id=$1`, v1.File.ID).Scan(&sharedObjects))
	if pins != 1 || sharedObjects != 2 {
		t.Fatalf("pins=%d physical generations for three revisions=%d", pins, sharedObjects)
	}
	orphan := contract.ObjectSpec{Ref: contract.ObjectRef{Backend: objectstore.Backend, Key: core.NewID()}, SizeBytes: 0, SHA256: sha256.Sum256(nil)}
	must(t, objects.Put(ctx, orphan, strings.NewReader("")))
	exec(`INSERT INTO oxi_go.objects(backend,key,size,sha256) VALUES($1,$2,0,$3)`, orphan.Ref.Backend, orphan.Ref.Key, orphan.SHA256[:])
	must(t, store.Collect(ctx, objects, 20))
	var orphanRows int
	must(t, pool.QueryRow(ctx, `SELECT count(*) FROM oxi_go.objects WHERE backend=$1 AND key=$2`, orphan.Ref.Backend, orphan.Ref.Key).Scan(&orphanRows))
	if leaked, err := objects.Open(ctx, orphan.Ref); err == nil || orphanRows != 0 {
		if leaked != nil {
			leaked.Close()
		}
		t.Fatal("unreferenced generation survived collection")
	}
	select {
	case pause.resume <- struct{}{}:
	case <-time.After(5 * time.Second):
		t.Fatal("history stream did not wait on the pin gate")
	}
	read := <-stream
	must(t, read.err)
	assertBytes(read.response, newBytes, v2.VersionID)
	assertBytes(owner.call(t, "GET", content(v1.VersionID), nil, nil), oldBytes, v1.VersionID)
	assertBytes(owner.call(t, "GET", file+"?original=true", nil, nil), oldBytes, v3.VersionID)
	t.Log("GC removed an unreferenced generation while a historical original was pinned and preserved the retained/live bytes")

	assertDenied := func(a actor, code int, errorType string) {
		t.Helper()
		a.call(t, "GET", versions, nil, nil).check(t, code, errorType)
		a.call(t, "GET", content(v1.VersionID), nil, map[string]string{"Range": "bytes=0-1"}).check(t, code, errorType)
		a.call(t, "HEAD", content(v1.VersionID), nil, map[string]string{"If-None-Match": v1.VersionID.ETag()}).check(t, code, "")
		a.call(t, "POST", restorePath, restoreBody(), jsonHeaders).check(t, code, errorType)
	}
	changePolicy := func(query string, args ...any) {
		t.Helper()
		must(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT singleton FROM oxi_go.policy_fence FOR UPDATE`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, query, args...)
			return err
		}))
	}
	changePolicy(`UPDATE oxi_go.grants SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, memberGrant)
	assertDenied(member, 404, "not_found")
	changePolicy(`UPDATE oxi_go.grants SET expires_at=NULL,level=1 WHERE id=$1`, memberGrant)
	list(member, "")
	member.call(t, "POST", restorePath, restoreBody(), jsonHeaders).check(t, 403, "forbidden")
	changePolicy(`DELETE FROM oxi_go.grants WHERE id=$1`, memberGrant)
	assertDenied(member, 404, "not_found")
	changePolicy(`UPDATE oxi_go.nodes SET trashed=true WHERE id=$1`, v1.File.ID)
	assertDenied(owner, 404, "not_found")
	must(t, store.Collect(ctx, objects, 20))
	assertCatalog(v3.VersionID, len(oldBytes), 3)
	changePolicy(`UPDATE oxi_go.nodes SET trashed=false WHERE id=$1`, v1.File.ID)
	assertBytes(owner.call(t, "GET", content(v2.VersionID), nil, nil), newBytes, v2.VersionID)
	t.Log("expired grant, read-only grant, revoked grant and trash all enforced the current policy")
}
