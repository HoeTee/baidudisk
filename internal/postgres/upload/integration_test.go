package pgupload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const uploadPath = "/api/web/uploads"

type harness struct {
	db     *pgxpool.Pool
	dsn    string
	stage  string
	disk   fixtureDisk
	config upload.Config
	limits Limits
}

type actor struct {
	user    contract.UserID
	session contract.SessionID
	folder  contract.FolderID
}

func TestPostgreSQLUploadAgreement(t *testing.T) {
	dsn := os.Getenv("OXICLOUD_U1_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set OXICLOUD_U1_TEST_DATABASE_URL to a new disposable loopback fixture database")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	host := net.ParseIP(config.ConnConfig.Host)
	if host == nil || !host.IsLoopback() || !strings.HasPrefix(config.ConnConfig.Database, "u1_fixture") {
		t.Fatal("fixture requires a loopback IP and a database named u1_fixture*")
	}
	db, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, sql := range []string{"CREATE SCHEMA oxi_go", SchemaSQL, fixtureSQL} {
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Fatalf("fixture requires a fresh dedicated database: %v", err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	h := harness{db: db, dsn: dsn, stage: t.TempDir(), disk: fixtureDisk{root: t.TempDir()},
		config: upload.DefaultConfig(), limits: DefaultLimits()}
	h.config.PartSize = 4
	t.Run("staging_capacity_and_object_failure", h.stagingAndDiskFailure)
	t.Run("wire_geometry_digest_and_caller", h.wireGeometry)
	t.Run("lost_response_new_instance_cleared_staging", h.lostResponse)
	t.Run("namespace_conflicts_and_replace_cas", h.namespace)
	t.Run("quota_contention_and_atomic_database_failure", h.quotaAndDBFailure)
	t.Run("sql_retry_and_uncertain_commit_receipt_resolution", h.retryAndUncertain)
	t.Run("revocation_cancellation_db_time_and_attempt_fencing", h.revocationAndCleanup)
}

func (h harness) newActor(t *testing.T, quota int64) actor {
	t.Helper()
	var a actor
	err := h.db.QueryRow(t.Context(), `INSERT INTO u1_fixture.sessions (id,owner_id)
		VALUES (gen_random_uuid(),gen_random_uuid()) RETURNING id::text,owner_id::text`).Scan(&a.session, &a.user)
	if err != nil {
		t.Fatal(err)
	}
	err = h.db.QueryRow(t.Context(), `INSERT INTO u1_fixture.folders (id) VALUES (gen_random_uuid()) RETURNING id::text`).Scan(&a.folder)
	if err != nil {
		t.Fatal(err)
	}
	h.sql(t, `INSERT INTO u1_fixture.grants (folder_id,owner_id) VALUES ($1,$2)`, a.folder, a.user)
	h.sql(t, `INSERT INTO u1_fixture.quota (kind,id,capacity) VALUES ('drive',$1,$3), ('user',$2,$3)`, a.folder, a.user, quota)
	return a
}

func (h harness) sql(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := h.db.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func (h harness) newService(t *testing.T, disk fixtureDisk) (*upload.Service, *http.ServeMux) {
	t.Helper()
	core := fixtureCore{}
	store, err := New(h.db, core, core, core, "fixture-local", h.limits)
	if err != nil {
		t.Fatal(err)
	}
	return h.serviceWithRepository(t, store, disk)
}

func (h harness) serviceWithRepository(t *testing.T, repository upload.Repository, disk fixtureDisk) (*upload.Service, *http.ServeMux) {
	t.Helper()
	svc, err := upload.NewService(repository, disk, h.stage, h.config)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	upload.Register(mux, svc, func(r *http.Request, mutation bool) (contract.Principal, error) {
		cookie, err := r.Cookie("u1_fixture_session")
		if err != nil || !upload.IsUUID(cookie.Value) {
			return contract.Principal{}, upload.ErrUnauthenticated
		}
		if mutation && (r.Header.Get("Origin") != "http://"+r.Host || r.Header.Get("X-CSRF-Token") != cookie.Value) {
			return contract.Principal{}, upload.ErrForbidden
		}
		var p contract.Principal
		err = h.db.QueryRow(r.Context(), `SELECT owner_id::text FROM u1_fixture.sessions WHERE id = $1`, cookie.Value).Scan(&p.UserID)
		if err == pgx.ErrNoRows {
			return p, upload.ErrUnauthenticated
		}
		p.SessionID, p.Kind = contract.SessionID(cookie.Value), contract.InternalUser
		return p, err
	})
	return svc, mux
}

func start(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	server.Client().Timeout = 10 * time.Second
	t.Cleanup(server.Close)
	return server
}

type wire struct {
	code    int
	headers http.Header
	body    []byte
	err     error
}

func request(server *httptest.Server, a actor, method, path string, body []byte, headers map[string]string) wire {
	req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(body))
	if err != nil {
		return wire{err: err}
	}
	req.AddCookie(&http.Cookie{Name: "u1_fixture_session", Value: string(a.session)})
	req.Header.Set("Origin", server.URL)
	req.Header.Set("X-CSRF-Token", string(a.session))
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		return wire{err: err}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return wire{resp.StatusCode, resp.Header, data, err}
}

func declaration(a actor, name, content string, conflict contract.ConflictPolicy) contract.CreateUpload {
	return contract.CreateUpload{FolderID: a.folder, Name: name, SizeBytes: int64(len(content)),
		SHA256: sha256.Sum256([]byte(content)), Conflict: conflict}
}

func createRequest(server *httptest.Server, a actor, key string, input contract.CreateUpload) wire {
	body, _ := json.Marshal(input)
	return request(server, a, "POST", uploadPath, body, map[string]string{"Idempotency-Key": key, "Content-Type": "application/json"})
}

func (h harness) key(t *testing.T) string {
	t.Helper()
	var key string
	if err := h.db.QueryRow(t.Context(), "SELECT gen_random_uuid()::text").Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

func put(server *httptest.Server, a actor, id string, idx int, body string) wire {
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	return request(server, a, "PUT", fmt.Sprintf("%s/%s/parts/%d", uploadPath, id, idx),
		[]byte(body), map[string]string{"Content-Type": "application/octet-stream", "X-Part-SHA256": digest})
}

func complete(server *httptest.Server, a actor, id string) wire {
	return request(server, a, "POST", uploadPath+"/"+id+"/complete", nil, nil)
}

func expect(t *testing.T, result wire, code int, errorType string) {
	t.Helper()
	if result.err != nil || result.code != code || result.headers.Get("Cache-Control") != "no-store" ||
		result.headers.Get("Content-Type") != "application/json" {
		t.Fatalf("wanted %d %s with private JSON, got %d %s (%v) %v", code, errorType, result.code, result.body, result.err, result.headers)
	}
	if errorType != "" {
		var failure struct {
			Type string `json:"error_type"`
		}
		if json.Unmarshal(result.body, &failure) != nil || failure.Type != errorType {
			t.Fatalf("wanted error %s, got %s", errorType, result.body)
		}
	}
}

func decode[T any](t *testing.T, result wire, code int) T {
	t.Helper()
	expect(t, result, code, "")
	var value T
	if err := json.Unmarshal(result.body, &value); err != nil {
		t.Fatalf("decode %s: %v", result.body, err)
	}
	return value
}

func (h harness) stageFile(t *testing.T, server *httptest.Server, a actor, input contract.CreateUpload, content string) string {
	t.Helper()
	status := decode[contract.UploadStatus](t, createRequest(server, a, h.key(t), input), 201)
	for offset, index := 0, 0; offset < len(content); offset, index = offset+int(status.PartSize), index+1 {
		part := content[offset:min(offset+int(status.PartSize), len(content))]
		expect(t, put(server, a, status.ID, index, part), 200, "")
	}
	return status.ID
}

func (h harness) assertUsage(t *testing.T, a actor, usage, files, events int64) {
	t.Helper()
	var drive, user, actualFiles, actualEvents int64
	err := h.db.QueryRow(t.Context(), `SELECT
		(SELECT usage FROM u1_fixture.quota WHERE kind='drive' AND id=$1),
		(SELECT usage FROM u1_fixture.quota WHERE kind='user' AND id=$2),
		(SELECT count(*) FROM u1_fixture.files WHERE folder=$1),
		(SELECT count(*) FROM u1_fixture.usage_events e JOIN u1_fixture.versions v ON v.id=e.version
		 JOIN u1_fixture.files f ON v.file_id=f.id WHERE f.folder=$1)`, a.folder, a.user).
		Scan(&drive, &user, &actualFiles, &actualEvents)
	if err != nil || drive != usage || user != usage || actualFiles != files || actualEvents != events {
		t.Fatalf("wanted usage %d, files %d, events %d. Got quotas %d/%d, files %d, events %d, err %v",
			usage, files, events, drive, user, actualFiles, actualEvents, err)
	}
}

func (h harness) assertVersion(t *testing.T, receipt contract.UploadReceipt, content string, current bool) {
	t.Helper()
	var ref contract.ObjectRef
	var entered contract.VersionID
	var preparation bool
	err := h.db.QueryRow(t.Context(), `SELECT v.backend,v.object_key,f.current_version::text,o.preparing
		FROM u1_fixture.versions v JOIN u1_fixture.files f ON f.id=v.file_id
		JOIN u1_fixture.objects o ON (v.backend,v.object_key)=(o.backend,o.key) WHERE v.id=$1 AND v.file_id=$2`,
		receipt.VersionID, receipt.File.ID).Scan(&ref.Backend, &ref.Key, &entered, &preparation)
	if err != nil || preparation || (entered == receipt.VersionID) != current {
		t.Fatalf("invalid version registry reference: %v %t %s", err, preparation, entered)
	}
	file, err := h.disk.Open(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	actual, err := io.ReadAll(file)
	if err != nil || string(actual) != content || receipt.SHA256 != sha256.Sum256(actual) ||
		receipt.SizeBytes != int64(len(actual)) || receipt.File.Size != int64(len(actual)) {
		t.Fatalf("invalid original for %s: got %q, err %v", receipt.VersionID, actual, err)
	}
}

func (h harness) wireGeometry(t *testing.T) {
	a, stranger := h.newActor(t, 100), h.newActor(t, 100)
	_, mux := h.newService(t, h.disk)
	server := start(t, mux)
	key := h.key(t)
	input := declaration(a, "Café.txt", "abcdEFGHij", contract.Fail)
	created := decode[contract.UploadStatus](t, createRequest(server, a, key, input), 201)
	if !upload.IsUUID(created.ID) || created.State != contract.Uploading || created.PartSize != 4 ||
		created.SizeBytes != 10 || created.SHA256 != input.SHA256 || created.ExpiresAt.IsZero() ||
		!reflect.DeepEqual(created.Parts, []contract.Part{}) ||
		!reflect.DeepEqual(created.MissingRanges, []contract.PartRange{{First: 0, Last: 2}}) {
		t.Fatalf("invalid create status: %+v", created)
	}
	input.Name = "Café.txt"
	if replay := decode[contract.UploadStatus](t, createRequest(server, a, key, input), 200); replay.ID != created.ID {
		t.Fatal("canonically equivalent create produced a different task")
	}
	input.Name = "different.txt"
	expect(t, createRequest(server, a, key, input), 409, "idempotency_conflict")
	expect(t, createRequest(server, stranger, key, input), 404, "not_found")
	expect(t, request(server, stranger, "GET", uploadPath+"/"+created.ID, nil, nil), 404, "not_found")
	expect(t, request(server, actor{}, "GET", uploadPath+"/"+created.ID, nil, nil), 401, "unauthenticated")
	expect(t, request(server, a, "GET", uploadPath+"/bad", nil, nil), 400, "invalid_request")
	expect(t, request(server, a, "DELETE", uploadPath+"/"+created.ID, nil, map[string]string{"X-CSRF-Token": "mismatch"}), 403, "forbidden")
	expect(t, request(server, a, "POST", uploadPath+"/"+created.ID+"/complete", []byte("{}"), nil), 400, "invalid_request")
	expect(t, complete(server, a, created.ID), 409, "parts_missing")
	part := decode[contract.Part](t, put(server, a, created.ID, 1, "EFGH"), 200)
	if part != (contract.Part{Index: 1, SizeBytes: 4, SHA256: sha256.Sum256([]byte("EFGH"))}) {
		t.Fatalf("incorrect part acknowledgment: %+v", part)
	}
	if replay := decode[contract.Part](t, put(server, a, created.ID, 1, "EFGH"), 200); replay != part {
		t.Fatalf("incorrect replay: %+v", replay)
	}
	expect(t, put(server, a, created.ID, 1, "XXXX"), 409, "part_conflict")
	expect(t, put(server, a, created.ID, 0, "abc"), 422, "digest_mismatch")
	expect(t, put(server, a, created.ID, 0, "abcde"), 422, "digest_mismatch")
	expect(t, put(server, a, created.ID, 3, "a"), 400, "invalid_request")
	status := decode[contract.UploadStatus](t, request(server, a, "GET", uploadPath+"/"+created.ID, nil, nil), 200)
	if status.ConfirmedBytes != 4 || !slices.Equal(status.Parts, []contract.Part{part}) ||
		!slices.Equal(status.MissingRanges, []contract.PartRange{{First: 0, Last: 0}, {First: 2, Last: 2}}) {
		t.Fatalf("bad resume geometry: %+v", status)
	}
	// Independently valid parts with the wrong suffix cannot publish mixed bytes.
	expect(t, put(server, a, created.ID, 0, "abcd"), 200, "")
	expect(t, put(server, a, created.ID, 2, "zz"), 200, "")
	expect(t, complete(server, a, created.ID), 422, "digest_mismatch")
	h.assertUsage(t, a, 0, 0, 0)
	expect(t, request(server, a, "DELETE", uploadPath+"/"+created.ID, nil, nil), 200, "")
	empty := h.stageFile(t, server, a, declaration(a, "空.txt", "", contract.Fail), "")
	expect(t, put(server, a, empty, 0, ""), 400, "invalid_request")
	receipt := decode[contract.UploadReceipt](t, complete(server, a, empty), 200)
	h.assertVersion(t, receipt, "", true)
	h.assertUsage(t, a, 0, 1, 1)
}

func (h harness) lostResponse(t *testing.T) {
	a := h.newActor(t, 100)
	_, mux := h.newService(t, h.disk)
	committed := make(chan *httptest.ResponseRecorder, 1)
	server := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/complete") {
			mux.ServeHTTP(w, r)
			return
		}
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, r)
		committed <- recorder
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	content := "durable bytes and trailing \x00"
	key := h.key(t)
	input := declaration(a, "原件.txt", content, contract.Fail)
	status := decode[contract.UploadStatus](t, createRequest(server, a, key, input), 201)
	for offset, index := 0, 0; offset < len(content); offset, index = offset+4, index+1 {
		expect(t, put(server, a, status.ID, index, content[offset:min(offset+4, len(content))]), 200, "")
	}
	lost := complete(server, a, status.ID)
	if lost.err == nil {
		t.Fatalf("expected TCP response loss, got %+v", lost)
	}
	var first wire
	select {
	case recorder := <-committed:
		first = wire{code: recorder.Code, headers: recorder.Header(), body: recorder.Body.Bytes()}
	case <-time.After(time.Second):
		t.Fatal("server never produced first completion")
	}
	receipt := decode[contract.UploadReceipt](t, first, 200)
	if receipt.File.Name != input.Name {
		t.Fatalf("published filename was changed: %s", receipt.File.Name)
	}
	h.assertUsage(t, a, int64(len(content)), 1, 1)
	h.assertVersion(t, receipt, content, true)
	server.Close()
	h2 := h
	db, err := pgxpool.New(t.Context(), h.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h2.db = db
	h2.config.PartSize, h2.config.MaxFileBytes = 2, 4
	restarted, mux := h2.newService(t, h2.disk)
	if err := restarted.Sweep(t.Context(), 100); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.stage, "uploads-v1", status.ID)); !os.IsNotExist(err) {
		t.Fatalf("staging still present after restart sweep: %v", err)
	}
	newServer := start(t, mux)
	replay := complete(newServer, a, status.ID)
	expect(t, replay, 200, "")
	if !bytes.Equal(first.body, replay.body) {
		t.Fatalf("receipt differs after restart: %s vs %s", first.body, replay.body)
	}
	queried := decode[contract.UploadStatus](t, request(newServer, a, "GET", uploadPath+"/"+status.ID, nil, nil), 200)
	createdAgain := decode[contract.UploadStatus](t, createRequest(newServer, a, key, input), 200)
	cancelledTooLate := decode[contract.UploadStatus](t, request(newServer, a, "DELETE", uploadPath+"/"+status.ID, nil, nil), 200)
	for _, result := range []contract.UploadStatus{queried, createdAgain, cancelledTooLate} {
		if result.State != contract.Committed || result.ID != status.ID || result.PartSize != 4 || result.Receipt == nil ||
			!reflect.DeepEqual(*result.Receipt, receipt) {
			t.Fatalf("status did not return the stored receipt: %+v", result)
		}
	}
	h2.assertUsage(t, a, int64(len(content)), 1, 1)
	h2.assertVersion(t, receipt, content, true)
	h2.sql(t, `UPDATE u1_fixture.sessions SET revoked = true WHERE id = $1`, a.session)
	expect(t, complete(newServer, a, status.ID), 401, "unauthenticated")
	t.Logf("dropped TCP response, rebuilt pool/service, swept staging, replayed file=%s version=%s sha256=%x usage=%d events=1",
		receipt.File.ID, receipt.VersionID, receipt.SHA256, len(content))
}

func raceCompletion(server *httptest.Server, a actor, first, second string) []wire {
	started := make(chan struct{})
	results := make(chan wire, 2)
	for _, id := range []string{first, second} {
		go func() {
			<-started
			results <- complete(server, a, id)
		}()
	}
	close(started)
	return []wire{<-results, <-results}
}

func (h harness) namespace(t *testing.T) {
	a := h.newActor(t, 100)
	service, mux := h.newService(t, h.disk)
	server := start(t, mux)
	fail := declaration(a, "notes.txt", "old!", contract.Fail)
	first := h.stageFile(t, server, a, fail, "old!")
	second := h.stageFile(t, server, a, fail, "old!")
	var old contract.UploadReceipt
	results := raceCompletion(server, a, first, second)
	for _, result := range results {
		if result.code == 200 {
			old = decode[contract.UploadReceipt](t, result, 200)
		} else {
			expect(t, result, 409, "name_conflict")
		}
	}
	if results[0].code == results[1].code {
		t.Fatalf("same-name fail returned %d twice", results[0].code)
	}
	h.assertUsage(t, a, 4, 1, 1)
	h.assertVersion(t, old, "old!", true)

	keep := declaration(a, "notes.txt", "copy", contract.KeepBoth)
	first = h.stageFile(t, server, a, keep, "copy")
	second = h.stageFile(t, server, a, keep, "copy")
	names := make(map[string]bool)
	for _, result := range raceCompletion(server, a, first, second) {
		copied := decode[contract.UploadReceipt](t, result, 200)
		names[copied.File.Name] = true
		h.assertVersion(t, copied, "copy", true)
	}
	if len(names) != 2 || !names["notes (2).txt"] || !names["notes (3).txt"] {
		t.Fatalf("unexpected keep-both names: %v", names)
	}
	h.sql(t, `INSERT INTO u1_fixture.slots (folder,name) VALUES ($1, 'folder-name')`, a.folder)
	folderConflict := h.stageFile(t, server, a, declaration(a, "folder-name", "", contract.Fail), "")
	expect(t, complete(server, a, folderConflict), 409, "name_conflict")
	h.assertUsage(t, a, 12, 3, 3)

	replace := declaration(a, "notes.txt", "fresh", contract.Replace)
	replace.FileID, replace.BaseVersion = old.File.ID, old.VersionID
	first = h.stageFile(t, server, a, replace, "fresh")
	replace.SHA256 = sha256.Sum256([]byte("other"))
	second = h.stageFile(t, server, a, replace, "other")
	var winner contract.UploadReceipt
	results = raceCompletion(server, a, first, second)
	for _, result := range results {
		if result.code == 200 {
			winner = decode[contract.UploadReceipt](t, result, 200)
		} else {
			expect(t, result, 412, "stale_version")
		}
	}
	if results[0].code == results[1].code || winner.File.ID != old.File.ID || winner.VersionID == old.VersionID ||
		winner.File.CreatedAt != old.File.CreatedAt {
		t.Fatalf("incorrect replace compare-and-swap: %+v", winner)
	}
	expected := "fresh"
	if winner.SHA256 == sha256.Sum256([]byte("other")) {
		expected = "other"
	}
	if err := service.Sweep(t.Context(), 100); err != nil {
		t.Fatal(err)
	}
	h.assertVersion(t, winner, expected, true)
	h.assertVersion(t, old, "old!", false)
	h.assertUsage(t, a, 13, 3, 4)
	t.Logf("same-name fail had one conflict, keep-both created %v, concurrent replace retained old bytes and single new version", names)
}

func (h harness) quotaAndDBFailure(t *testing.T) {
	a := h.newActor(t, 5)
	_, mux := h.newService(t, h.disk)
	server := start(t, mux)
	first := h.stageFile(t, server, a, declaration(a, "first", "abcd", contract.Fail), "abcd")
	second := h.stageFile(t, server, a, declaration(a, "second", "abcd", contract.Fail), "abcd")
	results := raceCompletion(server, a, first, second)
	var winner contract.UploadReceipt
	for _, result := range results {
		if result.code == 200 {
			winner = decode[contract.UploadReceipt](t, result, 200)
		} else {
			expect(t, result, 507, "quota_exceeded")
		}
	}
	if results[0].code == results[1].code {
		t.Fatalf("quota contention returned %d twice", results[0].code)
	}
	h.assertUsage(t, a, 4, 1, 1)
	h.assertVersion(t, winner, "abcd", true)
	update := declaration(a, winner.File.Name, "new", contract.Replace)
	update.FileID, update.BaseVersion = winner.File.ID, winner.VersionID
	next := h.stageFile(t, server, a, update, "new")
	h.sql(t, `UPDATE u1_fixture.folders SET denied_commit = true WHERE id = $1`, a.folder)
	expect(t, complete(server, a, next), 503, "unavailable")
	h.assertUsage(t, a, 4, 1, 1)
	h.assertVersion(t, winner, "abcd", true)
	h.sql(t, `UPDATE u1_fixture.folders SET denied_commit = false WHERE id = $1`, a.folder)
	result := decode[contract.UploadReceipt](t, complete(server, a, next), 200)
	h.assertVersion(t, result, "new", true)
	h.assertVersion(t, winner, "abcd", false)
	h.assertUsage(t, a, 3, 1, 2)
	t.Log("one quota winner, PostgreSQL constraint failure rolled back replacement/versions/usage, retry replaced exactly once")
}

type retryCatalog struct {
	fixtureCore
	calls atomic.Int32
}

func (c *retryCatalog) PublishUpload(ctx context.Context, tx pgx.Tx, p Publication) (contract.PublishedFile, contract.VersionID, error) {
	file, version, err := c.fixtureCore.PublishUpload(ctx, tx, p)
	if err == nil && c.calls.Add(1) == 1 {
		_, err = tx.Exec(ctx, `DO $$ BEGIN RAISE EXCEPTION USING ERRCODE = '40001', MESSAGE = 'fixture retry'; END $$`)
	}
	return file, version, err
}

type lostCommitAck struct{ upload.Repository }

func (w lostCommitAck) Finalize(ctx context.Context, p contract.Principal, attempt upload.Completion, mime string) (contract.UploadReceipt, error) {
	_, err := w.Repository.Finalize(ctx, p, attempt, mime)
	if err == nil {
		err = upload.ErrUncertainCommit
	}
	return contract.UploadReceipt{}, err
}

func (h harness) retryAndUncertain(t *testing.T) {
	a := h.newActor(t, 100)
	catalog := &retryCatalog{}
	repository, err := New(h.db, catalog, catalog, catalog, "fixture-local", h.limits)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	disk := h.disk
	disk.after = func(context.Context, contract.ObjectSpec) error {
		writes.Add(1)
		return nil
	}
	_, mux := h.serviceWithRepository(t, lostCommitAck{repository}, disk)
	server := start(t, mux)
	id := h.stageFile(t, server, a, declaration(a, "retry.txt", "whole", contract.Fail), "whole")
	receipt := decode[contract.UploadReceipt](t, complete(server, a, id), 200)
	replay := decode[contract.UploadReceipt](t, complete(server, a, id), 200)
	if receipt != replay || catalog.calls.Load() != 2 || writes.Load() != 1 {
		t.Fatalf("wrong retry, or ambiguous commit did not resolve by receipt: callbacks %d, object writes %d",
			catalog.calls.Load(), writes.Load())
	}
	h.assertUsage(t, a, 5, 1, 1)
	h.assertVersion(t, receipt, "whole", true)
}

func (h harness) blockPut(t *testing.T) (*upload.Service, *httptest.Server, <-chan contract.ObjectSpec, func()) {
	t.Helper()
	entered := make(chan contract.ObjectSpec, 1)
	unblock := make(chan struct{})
	disk := h.disk
	disk.after = func(ctx context.Context, spec contract.ObjectSpec) error {
		select {
		case entered <- spec:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-unblock:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	service, mux := h.newService(t, disk)
	server := start(t, mux)
	release := func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
	}
	t.Cleanup(release)
	return service, server, entered, release
}

func asyncComplete(server *httptest.Server, a actor, id string) <-chan wire {
	response := make(chan wire, 1)
	go func() { response <- complete(server, a, id) }()
	return response
}

func waitFor[T any](t *testing.T, response <-chan T) T {
	t.Helper()
	select {
	case value := <-response:
		return value
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for request phase")
		var zero T
		return zero
	}
}

func (h harness) changeGrant(t *testing.T, a actor, canUpload bool) {
	t.Helper()
	tx, err := h.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `SELECT id FROM u1_fixture.policy WHERE id = 1 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `UPDATE u1_fixture.grants SET can_upload = $2 WHERE folder_id = $1`, a.folder, canUpload); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (h harness) revocationAndCleanup(t *testing.T) {
	t.Run("revoked continuation", func(t *testing.T) {
		a := h.newActor(t, 100)
		core := fixtureCore{}
		store, err := New(h.db, core, core, core, "fixture-local", h.limits)
		if err != nil {
			t.Fatal(err)
		}
		store.RequireContinuationAuthorization()
		_, mux := h.serviceWithRepository(t, store, h.disk)
		server := httptest.NewServer(mux)
		defer server.Close()
		input := declaration(a, "unfinished.txt", "data", contract.Fail)
		key := h.key(t)
		status := decode[contract.UploadStatus](t, createRequest(server, a, key, input), 201)
		path := uploadPath + "/" + status.ID
		// A valid session and a known upload ID used to reveal status after its destination grant was revoked.
		h.changeGrant(t, a, false)
		expect(t, request(server, a, "GET", path, nil, nil), 403, "forbidden")
		expect(t, request(server, a, "DELETE", path, nil, nil), 403, "forbidden")
		expect(t, createRequest(server, a, key, input), 403, "forbidden")
		expect(t, complete(server, a, status.ID), 403, "forbidden")
		h.changeGrant(t, a, true)
		replay := decode[contract.UploadStatus](t, createRequest(server, a, key, input), 200)
		if replay.ID != status.ID || replay.State != contract.Uploading {
			t.Fatalf("temporarily revoked upload changed: %+v", replay)
		}
	})
	t.Run("grant revoked after physical put", func(t *testing.T) {
		a := h.newActor(t, 100)
		_, server, entered, release := h.blockPut(t)
		id := h.stageFile(t, server, a, declaration(a, "private.txt", "data", contract.Fail), "data")
		response := asyncComplete(server, a, id)
		waitFor(t, entered)
		pending := complete(server, a, id)
		status := decode[contract.UploadStatus](t, pending, 202)
		if status.State != contract.Committing || status.ID != id || pending.headers.Get("Retry-After") == "" {
			t.Fatalf("incorrect concurrent completion: %+v", pending)
		}
		h.changeGrant(t, a, false)
		release()
		expect(t, waitFor(t, response), 403, "forbidden")
		h.assertUsage(t, a, 0, 0, 0)
	})
	t.Run("cancellation during physical put", func(t *testing.T) {
		a := h.newActor(t, 100)
		service, server, entered, release := h.blockPut(t)
		id := h.stageFile(t, server, a, declaration(a, "cancel.txt", "data", contract.Fail), "data")
		response := asyncComplete(server, a, id)
		spec := waitFor(t, entered)
		status := decode[contract.UploadStatus](t, request(server, a, "DELETE", uploadPath+"/"+id, nil, nil), 200)
		if status.State != contract.UploadCancelled {
			t.Fatalf("cancellation lost arbitration: %+v", status)
		}
		if err := service.Sweep(t.Context(), 100); err != nil {
			t.Fatal(err)
		}
		var preparing bool
		err := h.db.QueryRow(t.Context(), `SELECT preparing FROM u1_fixture.objects WHERE (backend,key)=($1,$2)`,
			spec.Ref.Backend, spec.Ref.Key).Scan(&preparing)
		if err != nil || !preparing {
			t.Fatalf("cleanup unfenced a running object writer: %t %v", preparing, err)
		}
		release()
		expect(t, waitFor(t, response), 409, "upload_cancelled")
		if err := service.Sweep(t.Context(), 100); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(h.stage, "uploads-v1", id)); !os.IsNotExist(err) {
			t.Fatalf("cancelled staging survived cleanup: %v", err)
		}
		h.assertUsage(t, a, 0, 0, 0)
	})
	t.Run("db-time expiry and crash recovery", func(t *testing.T) {
		a := h.newActor(t, 100)
		_, mux := h.newService(t, h.disk)
		server := start(t, mux)
		id := h.stageFile(t, server, a, declaration(a, "expire.txt", "data", contract.Fail), "data")
		core := fixtureCore{}
		store, err := New(h.db, core, core, core, "fixture-local", h.limits)
		if err != nil {
			t.Fatal(err)
		}
		principal := contract.Principal{UserID: a.user, SessionID: a.session, Kind: contract.InternalUser}
		attempt, err := store.Claim(t.Context(), principal, id, h.key(t), time.Minute)
		if err != nil || attempt.Attempt == nil {
			t.Fatalf("fixture could not persist abandoned attempt: %+v, %v", attempt, err)
		}
		if err := h.disk.Put(t.Context(), attempt.Attempt.Object, strings.NewReader("data")); err != nil {
			t.Fatal(err)
		}
		h.sql(t, `UPDATE oxi_go.upload_sessions SET expires_at = clock_timestamp() - interval '1 second' WHERE id = $1`, id)
		expect(t, request(server, a, "GET", uploadPath+"/"+id, nil, nil), 410, "upload_expired")
		expect(t, complete(server, a, id), 410, "upload_expired")
		server.Close()
		restarted, _ := h.newService(t, h.disk)
		if err := restarted.Sweep(t.Context(), 100); err != nil {
			t.Fatal(err)
		}
		var expired, released, preparing bool
		err = h.db.QueryRow(t.Context(), `SELECT state = 'expired', staging_released,
			(SELECT preparing FROM u1_fixture.objects WHERE key=$2) FROM oxi_go.upload_sessions WHERE id=$1`,
			id, attempt.Attempt.Object.Ref.Key).Scan(&expired, &released, &preparing)
		if err != nil || !expired || !released || preparing {
			t.Fatalf("orphan recovery failed: %t %t %t %v", expired, released, preparing, err)
		}
		if _, err := os.Stat(filepath.Join(h.stage, "uploads-v1", id)); !os.IsNotExist(err) {
			t.Fatalf("expired staging survived cleanup: %v", err)
		}
		h.assertUsage(t, a, 0, 0, 0)
	})
	t.Run("stale worker cannot publish after new claim", func(t *testing.T) {
		a := h.newActor(t, 100)
		_, first, beforeFirst, releaseFirst := h.blockPut(t)
		_, second, beforeSecond, releaseSecond := h.blockPut(t)
		id := h.stageFile(t, first, a, declaration(a, "fenced.txt", "data", contract.Fail), "data")
		firstResult := asyncComplete(first, a, id)
		stale := waitFor(t, beforeFirst)
		h.sql(t, `UPDATE oxi_go.upload_attempts SET lease_until = clock_timestamp() - interval '1 second' WHERE upload_id = $1`, id)
		secondResult := asyncComplete(second, a, id)
		current := waitFor(t, beforeSecond)
		if stale.Ref == current.Ref {
			t.Fatal("a takeover reused the stale generation")
		}
		releaseFirst()
		expect(t, waitFor(t, firstResult), 429, "busy")
		h.assertUsage(t, a, 0, 0, 0)
		releaseSecond()
		receipt := decode[contract.UploadReceipt](t, waitFor(t, secondResult), 200)
		h.assertVersion(t, receipt, "data", true)
		h.assertUsage(t, a, 4, 1, 1)
	})
}

func (h harness) stagingAndDiskFailure(t *testing.T) {
	h.limits = Limits{StagingBytes: 8, PartSlots: 2, Sessions: 1}
	a := h.newActor(t, 100)
	service, mux := h.newService(t, h.disk)
	server := start(t, mux)
	expect(t, createRequest(server, a, h.key(t), declaration(a, "large.txt", "123456789", contract.Fail)), 507, "staging_full")
	first := h.stageFile(t, server, a, declaration(a, "first.txt", "12345678", contract.Fail), "12345678")
	expect(t, request(server, a, "DELETE", uploadPath+"/"+first, nil, nil), 200, "")
	next := declaration(a, "object-failure.txt", "abcd", contract.Fail)
	key := h.key(t)
	expect(t, createRequest(server, a, key, next), 507, "staging_full")
	if err := service.Sweep(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	second := decode[contract.UploadStatus](t, createRequest(server, a, key, next), 201)
	expect(t, put(server, a, second.ID, 0, "abcd"), 200, "")
	badDisk := fixtureDisk{root: filepath.Join(h.disk.root, "missing", "objects")}
	_, broken := h.newService(t, badDisk)
	expect(t, complete(start(t, broken), a, second.ID), 503, "unavailable")
	h.assertUsage(t, a, 0, 0, 0)
	success := decode[contract.UploadReceipt](t, complete(server, a, second.ID), 200)
	h.assertVersion(t, success, "abcd", true)
	h.assertUsage(t, a, 4, 1, 1)
	if err := service.Sweep(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	h.assertVersion(t, success, "abcd", true)

	h.limits = Limits{StagingBytes: 8, PartSlots: 1, Sessions: 10}
	h.config.MaxFileBytes = 6
	_, limited := h.newService(t, h.disk)
	limitedServer := start(t, limited)
	expect(t, createRequest(limitedServer, a, h.key(t), declaration(a, "two-parts.txt", "12345", contract.Fail)), 507, "staging_full")
	expect(t, createRequest(limitedServer, a, h.key(t), declaration(a, "over-limit.txt", "1234567", contract.Fail)), 413, "size_limit")
}
