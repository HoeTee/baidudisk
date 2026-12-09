package download_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	dl "github.com/AtalayaLabs/OxiCloud/internal/download"
	pg "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	owner    = "70000000-0000-4000-8000-000000000001"
	stranger = "70000000-0000-4000-8000-000000000002"
	session  = "70000000-0000-4000-8000-000000000003"
	folder   = "70000000-0000-4000-8000-000000000004"
	fileA    = "70000000-0000-4000-8000-000000000005"
	fileB    = "70000000-0000-4000-8000-000000000006"
	v1       = "70000000-0000-4000-8000-000000000007"
	v2       = "70000000-0000-4000-8000-000000000008"
	vB       = "70000000-0000-4000-8000-000000000009"
)

const fixtureSQL = `
	CREATE SCHEMA oxi_go;
	CREATE TABLE oxi_go.fixture_fence (id int PRIMARY KEY);
	INSERT INTO oxi_go.fixture_fence VALUES (1);
	CREATE TABLE oxi_go.fixture_files (
		id uuid PRIMARY KEY, version uuid NOT NULL, name text NOT NULL,
		key text NOT NULL, size bigint NOT NULL, digest bytea NOT NULL, allowed boolean NOT NULL DEFAULT true
	);
	CREATE TABLE oxi_go.fixture_pins (owner uuid, version uuid, PRIMARY KEY (owner, version));
`

type catalog struct{}

func (catalog) BeginRead(ctx context.Context, tx pgx.Tx, p contract.Principal) error {
	if p.SessionID != session {
		return dl.ErrUnauthenticated
	}
	_, err := tx.Exec(ctx, `SELECT id FROM oxi_go.fixture_fence WHERE id=1 FOR SHARE`)
	return err
}

func (catalog) Roots(ctx context.Context, tx pgx.Tx, p contract.Principal, selection contract.CreateArchive) ([]dl.Node, error) {
	roots := []dl.Node{}
	for _, id := range selection.FolderIDs {
		if id != folder || p.UserID != owner {
			return nil, dl.ErrNotFound
		}
		roots = append(roots, dl.Node{Name: "目录", Folder: id})
	}
	for _, id := range selection.FileIDs {
		var name string
		err := tx.QueryRow(ctx, `SELECT name FROM oxi_go.fixture_files WHERE id=$1`, id).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, dl.ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		roots = append(roots, dl.Node{Name: name, File: id})
	}
	return roots, nil
}

func (catalog) Children(ctx context.Context, tx pgx.Tx, _ contract.Principal, _ contract.FolderID, max int) ([]dl.Node, error) {
	rows, err := tx.Query(ctx, `SELECT id,name FROM oxi_go.fixture_files ORDER BY id LIMIT $1`, max)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (dl.Node, error) {
		var child dl.Node
		err := row.Scan(&child.File, &child.Name)
		return child, err
	})
}

func capture(ctx context.Context, tx pgx.Tx, p contract.Principal, id contract.FileID) (dl.Entry, string, error) {
	entry := dl.Entry{Version: contract.Version{FileID: id, Object: contract.ObjectRef{Backend: "fixture"}, MIMEType: "text/plain"}}
	var name string
	var digest []byte
	if p.UserID != owner {
		return entry, "", dl.ErrNotFound
	}
	err := tx.QueryRow(ctx, `SELECT version,name,key,size,digest FROM oxi_go.fixture_files WHERE id=$1 AND allowed FOR SHARE`, id).
		Scan(&entry.Version.ID, &name, &entry.Version.Object.Key, &entry.Version.SizeBytes, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return entry, "", dl.ErrNotFound
	}
	copy(entry.SHA256[:], digest)
	return entry, name, err
}

func (catalog) CaptureSources(ctx context.Context, tx pgx.Tx, p contract.Principal, files []dl.SelectedFile) ([]dl.Entry, error) {
	entries := make([]dl.Entry, len(files))
	for i, file := range files {
		entry, _, err := capture(ctx, tx, p, file.ID)
		if err != nil {
			return nil, err
		}
		entries[i] = entry
	}
	return entries, nil
}

func (catalog) PinSources(ctx context.Context, tx pgx.Tx, job string, entries []dl.Entry) error {
	for _, entry := range entries {
		if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.fixture_pins VALUES ($1,$2) ON CONFLICT DO NOTHING`, job, entry.Version.ID); err != nil {
			return err
		}
	}
	return nil
}

func (catalog) AuthorizeSources(ctx context.Context, tx pgx.Tx, p contract.Principal, ids []contract.FileID) error {
	if p.UserID != owner {
		return dl.ErrNotFound
	}
	var count int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM oxi_go.fixture_files WHERE id=ANY($1::uuid[]) AND allowed`, ids).Scan(&count)
	if err == nil && count != len(ids) {
		return dl.ErrNotFound
	}
	return err
}

func (catalog) ReleaseSources(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `DELETE FROM oxi_go.fixture_pins WHERE owner=$1`, id)
	return err
}

func (c catalog) CaptureOriginal(ctx context.Context, tx pgx.Tx, p contract.Principal, file contract.FileID, pin string) (contract.Version, string, error) {
	entry, name, err := capture(ctx, tx, p, file)
	if err == nil {
		err = c.PinSources(ctx, tx, pin, []dl.Entry{entry})
	}
	return entry.Version, name, err
}

func (c catalog) ReleaseOriginal(ctx context.Context, tx pgx.Tx, pin string) error {
	return c.ReleaseSources(ctx, tx, pin)
}

func authenticate(r *http.Request, mutation bool) (contract.Principal, error) {
	user, err := r.Cookie("fixture_session")
	if err != nil || user.Value != owner && user.Value != stranger {
		return contract.Principal{}, dl.ErrUnauthenticated
	}
	if mutation && (r.Header.Get("Origin") != "http://"+r.Host || r.Header.Get("X-CSRF-Token") != "fixture-csrf") {
		return contract.Principal{}, dl.ErrForbidden
	}
	return contract.Principal{UserID: contract.UserID(user.Value), SessionID: session, Kind: contract.InternalUser}, nil
}

type objects struct {
	root          *os.Root
	block         atomic.Bool
	fault         atomic.Bool
	enter, resume chan struct{}
}

func (o *objects) Open(ctx context.Context, ref contract.ObjectRef) (contract.ReadSeekCloser, error) {
	if ref.Key == "v1" && o.block.CompareAndSwap(true, false) {
		close(o.enter)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-o.resume:
		}
	}
	f, err := o.root.Open(ref.Key)
	if err != nil {
		return nil, err
	}
	if ref.Key == "second" && o.fault.Load() {
		return &faulty{ReadSeekCloser: f}, nil
	}
	return f, nil
}

type faulty struct {
	contract.ReadSeekCloser
}

func (f *faulty) Read(p []byte) (int, error) {
	n, _ := f.ReadSeekCloser.Read(p[:1])
	return n, errors.New("injected source read fault")
}

func database(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("OXICLOUD_D1_TEST_DATABASE")
	if dsn == "" {
		t.Skip("set OXICLOUD_D1_TEST_DATABASE to a disposable loopback d1 database")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "d1" {
		t.Fatal("provide a dedicated loopback d1 database")
	}
	base, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	db := "d1_" + strings.ReplaceAll(dl.NewID(), "-", "")
	_, err = base.Exec(t.Context(), "CREATE DATABASE "+pgx.Identifier{db}.Sanitize())
	base.Close()
	must(t, err)
	cfg.ConnConfig.Database = db
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(t.Context(), fixtureSQL+pg.Schema)
	must(t, err)
	t.Logf("disposable PostgreSQL database %s at 127.0.0.1:%d", db, cfg.ConnConfig.Port)
	return pool
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func request(ctx context.Context, server *httptest.Server, method, path, who, body string, headers map[string]string) (response, error) {
	req, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
	if err != nil {
		return response{}, err
	}
	req.AddCookie(&http.Cookie{Name: "fixture_session", Value: who})
	req.Header.Set("Origin", server.URL)
	req.Header.Set("X-CSRF-Token", "fixture-csrf")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	r, err := server.Client().Do(req)
	if err != nil {
		return response{}, err
	}
	defer r.Body.Close()
	data, err := io.ReadAll(r.Body)
	return response{r.StatusCode, r.Header, data}, err
}

func check(t *testing.T, server *httptest.Server, method, path, who string, headers map[string]string, status int) response {
	t.Helper()
	got, err := request(t.Context(), server, method, path, who, "", headers)
	must(t, err)
	expectStatus(t, got, status)
	return got
}

func expectStatus(t *testing.T, got response, want int) {
	t.Helper()
	if got.status != want {
		t.Fatalf("status %d, want %d: %.256s", got.status, want, got.body)
	}
}

func parseStatus(t *testing.T, r response) contract.ArchiveStatus {
	t.Helper()
	var s contract.ArchiveStatus
	must(t, json.Unmarshal(r.body, &s))
	return s
}

func create(t *testing.T, server *httptest.Server, key, selection string, status int) contract.ArchiveStatus {
	t.Helper()
	got, err := request(t.Context(), server, "POST", "/api/web/archives", owner, selection, map[string]string{"Idempotency-Key": key})
	must(t, err)
	expectStatus(t, got, status)
	if status >= 400 {
		return contract.ArchiveStatus{ErrorType: parseStatus(t, got).ErrorType}
	}
	return parseStatus(t, got)
}

func poll(t *testing.T, server *httptest.Server, id string, state contract.ArchiveState) contract.ArchiveStatus {
	t.Helper()
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); time.Sleep(12 * time.Millisecond) {
		s := parseStatus(t, check(t, server, "GET", "/api/web/archives/"+id, owner, nil, 200))
		if s.State == state {
			return s
		}
		if s.State == contract.ArchiveFailed || s.State == contract.ArchiveReady {
			t.Fatalf("archive reached %s, want %s (%s)", s.State, state, s.ErrorType)
		}
	}
	t.Fatalf("archive did not reach %s", state)
	return contract.ArchiveStatus{}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func serverFor(t *testing.T, svc *dl.Service, wrap func(http.Handler) http.Handler) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	dl.Register(mux, svc)
	var handler http.Handler = mux
	if wrap != nil {
		handler = wrap(handler)
	}
	s := httptest.NewServer(handler)
	s.Client().Timeout = 5 * time.Second
	t.Cleanup(s.Close)
	return s
}

type pausedBody struct {
	http.ResponseWriter
	ctx     context.Context
	started chan struct{}
	resume  chan struct{}
	once    sync.Once
}

func (w *pausedBody) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	select {
	case <-w.ctx.Done():
		return 0, w.ctx.Err()
	case <-w.resume:
		return w.ResponseWriter.Write(p)
	}
}

func TestPostgresDownloadLifecycle(t *testing.T) {
	pool := database(t)
	initial := []byte("version one\x00\n")
	current := []byte("replacement version with different bytes\n")
	second := []byte("second object!\x00")
	objectDir, archiveDir := t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(objectDir)
	must(t, err)
	t.Cleanup(func() { root.Close() })
	objects := &objects{root: root, enter: make(chan struct{}), resume: make(chan struct{})}
	for key, data := range map[string][]byte{"v1": initial, "v2": current, "second": second} {
		must(t, root.WriteFile(key, data, 0600))
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(t.Context(), sql, args...)
		must(t, err)
	}
	seed := func(id, version, name, key string, body []byte) {
		digest := sha256.Sum256(body)
		exec(`INSERT INTO oxi_go.fixture_files (id,version,name,key,size,digest) VALUES ($1,$2,$3,$4,$5,$6)`,
			id, version, name, key, len(body), digest[:])
	}
	seed(fileA, v1, "原件.txt", "v1", initial)
	seed(fileB, vB, "b.txt", "second", second)
	store := pg.Store{Pool: pool, Catalog: catalog{}}
	limits := dl.DefaultLimits()
	limits.MaxArtifactBytes = 1 << 20
	limits.MaxWorkspaceBytes = 2 << 20
	limits.MaxJobs = 1
	archiveStarted, archiveResume := make(chan struct{}), make(chan struct{})
	open := func(work bool) (*httptest.Server, func()) {
		t.Helper()
		svc, err := dl.Open(t.Context(), archiveDir, authenticate, pg.Originals(pool, catalog{}), objects, store, limits)
		must(t, err)
		if other, err := dl.Open(t.Context(), archiveDir, authenticate, pg.Originals(pool, catalog{}), objects, store, limits); err == nil {
			other.Close()
			t.Fatal("second process acquired the workspace lock")
		}
		httpServer := serverFor(t, svc, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-D1-Pause") == "body" {
					w = &pausedBody{ResponseWriter: w, ctx: r.Context(), started: archiveStarted, resume: archiveResume}
				}
				next.ServeHTTP(w, r)
			})
		})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		if work {
			go func() { defer close(done); svc.Run(ctx) }()
		} else {
			close(done)
		}
		stop := sync.OnceFunc(func() {
			httpServer.Close()
			cancel()
			<-done
			must(t, svc.Close())
		})
		t.Cleanup(stop)
		return httpServer, stop
	}
	server, stop := open(false)
	path := "/api/files/" + fileA + "?original=true"
	oldETag := contract.VersionID(v1).ETag()
	first := check(t, server, "GET", path, owner, nil, 200)
	_, disposition, err := mime.ParseMediaType(first.header.Get("Content-Disposition"))
	must(t, err)
	if !bytes.Equal(first.body, initial) || disposition["filename"] != "原件.txt" ||
		!strings.Contains(first.header.Get("Content-Disposition"), "filename*=UTF-8''%E5%8E%9F%E4%BB%B6.txt") ||
		first.header.Get("ETag") != oldETag || first.header.Get("Content-Type") != "text/plain" ||
		first.header.Get("Content-Encoding") != "" || first.header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("unexpected original response: %v %q", first.header, first.body)
	}
	partial := check(t, server, "GET", path, owner, map[string]string{"Range": "bytes=1-4", "If-Range": oldETag}, 206)
	if !bytes.Equal(partial.body, initial[1:5]) || partial.header.Get("Content-Range") != "bytes 1-4/13" {
		t.Fatalf("wrong original range %v %q", partial.header, partial.body)
	}
	tail := check(t, server, "GET", path, owner, map[string]string{"Range": "bytes=-4"}, 206)
	if !bytes.Equal(tail.body, initial[9:]) || tail.header.Get("Content-Range") != "bytes 9-12/13" {
		t.Fatalf("wrong suffix range %v %q", tail.header, tail.body)
	}
	check(t, server, "GET", path, owner, map[string]string{"If-None-Match": oldETag}, 304)
	check(t, server, "HEAD", path, owner, map[string]string{"If-None-Match": oldETag}, 304)
	unsatisfied := check(t, server, "GET", path, owner, map[string]string{"Range": "bytes=999-"}, 416)
	if unsatisfied.header.Get("Content-Range") != "bytes */13" || unsatisfied.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("wrong unsatisfied range headers: %v", unsatisfied.header)
	}
	ignored := check(t, server, "GET", path, owner, map[string]string{"Range": "bytes=0-1,2-3"}, 200)
	if !bytes.Equal(ignored.body, initial) {
		t.Fatal("multi-range did not produce full original")
	}

	objects.block.Store(true)
	type result struct {
		response
		err error
	}
	inflight := make(chan result, 1)
	go func() {
		got, err := request(t.Context(), server, "GET", path, owner, "", nil)
		inflight <- result{got, err}
	}()
	select {
	case <-objects.enter:
	case <-time.After(4 * time.Second):
		t.Fatal("original download did not reach object open")
	}
	selection := fmt.Sprintf(`{"folder_ids":[%q]}`, folder)
	key := dl.NewID()
	queued := create(t, server, key, selection, 202)
	if queued.State != contract.ArchiveQueued {
		t.Fatalf("new archive state %s", queued.State)
	}
	content := "/api/web/archives/" + queued.ID + "/content"
	check(t, server, "GET", content, owner, nil, 409)
	check(t, server, "GET", content, stranger, nil, 404)
	replay := create(t, server, key, fmt.Sprintf(`{"file_ids":[],"folder_ids":[%q,%q]}`, folder, folder), 200)
	if replay.ID != queued.ID {
		t.Fatal("normalized selection did not replay the same job")
	}
	direct := fmt.Sprintf(`{"file_ids":[%q]}`, fileB)
	if r := create(t, server, key, direct, 409); r.ErrorType != "idempotency_conflict" {
		t.Fatalf("changed selection error %s", r.ErrorType)
	}
	if r := create(t, server, dl.NewID(), direct, 429); r.ErrorType != "busy" {
		t.Fatalf("queue admitted an extra active job: %s", r.ErrorType)
	}
	var strongPins int
	must(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM oxi_go.fixture_pins WHERE version=$1`, v1).Scan(&strongPins))
	if strongPins != 2 {
		t.Fatalf("expected live response and queued archive pins, got %d", strongPins)
	}
	replacementHash := sha256.Sum256(current)
	exec(`UPDATE oxi_go.fixture_files SET version=$2,key='v2',size=$3,digest=$4 WHERE id=$1`,
		fileA, v2, len(current), replacementHash[:])
	close(objects.resume)
	old := <-inflight
	must(t, old.err)
	expectStatus(t, old.response, 200)
	if !bytes.Equal(old.body, initial) || old.header.Get("ETag") != oldETag {
		t.Fatalf("in-flight original changed version: %v %q", old.header, old.body)
	}
	for _, stale := range []string{oldETag, "W/" + contract.VersionID(v2).ETag(), "Wed, 21 Oct 2015 07:28:00 GMT"} {
		full := check(t, server, "GET", path, owner, map[string]string{"Range": "bytes=0-3", "If-Range": stale}, 200)
		if !bytes.Equal(full.body, current) || full.header.Get("ETag") != contract.VersionID(v2).ETag() {
			t.Fatalf("stale If-Range omitted current original: %v %q", full.header, full.body)
		}
	}
	t.Logf("original 200/206/304/416, stale/weak/date If-Range; in-flight sha256=%x replacement sha256=%x", sha256.Sum256(old.body), replacementHash)

	// Restart before preparation. The DB and source pins must keep the queued
	// archive's older version even after current metadata has changed.
	stop()
	server, stop = open(true)
	ready := poll(t, server, queued.ID, contract.ArchiveReady)
	if ready.DownloadURL != content || ready.SizeBytes == nil {
		t.Fatalf("unusable ready status: %+v", ready)
	}
	pack := check(t, server, "GET", content, owner, nil, 200)
	if int64(len(pack.body)) != *ready.SizeBytes || pack.header.Get("ETag") != ready.ETag {
		t.Fatalf("artifact headers differ from ready status: %v", pack.header)
	}
	r, err := zip.NewReader(bytes.NewReader(pack.body), int64(len(pack.body)))
	must(t, err)
	wantNames := []string{"目录/b.txt", "目录/原件.txt"}
	wantBytes := [][]byte{second, initial}
	if len(r.File) != len(wantNames) {
		t.Fatalf("archive entries %d, want %d", len(r.File), len(wantNames))
	}
	for i, file := range r.File {
		f, err := file.Open()
		must(t, err)
		data, err := io.ReadAll(f)
		must(t, errors.Join(err, f.Close()))
		digest := sha256.Sum256(data)
		if file.Name != wantNames[i] || digest != sha256.Sum256(wantBytes[i]) {
			t.Fatalf("ZIP entry %s sha256 %x", file.Name, digest)
		}
		t.Logf("ZIP entry %s sha256=%x", file.Name, digest)
	}
	slice := check(t, server, "GET", content, owner, map[string]string{"Range": "bytes=1-9", "If-Range": ready.ETag}, 206)
	if !bytes.Equal(slice.body, pack.body[1:10]) {
		t.Fatal("ZIP range returned different bytes")
	}
	check(t, server, "GET", content, owner, map[string]string{"If-None-Match": ready.ETag}, 304)
	check(t, server, "HEAD", content, owner, nil, 200)
	check(t, server, "HEAD", content, owner, map[string]string{"Range": "bytes=999999-"}, 416)
	t.Logf("ready ZIP sha256=%x bytes=%d", sha256.Sum256(pack.body), len(pack.body))

	changeGrant := func(allowed bool) {
		must(t, pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `SELECT id FROM oxi_go.fixture_fence WHERE id=1 FOR UPDATE`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `UPDATE oxi_go.fixture_files SET allowed=$2 WHERE id=$1`, fileB, allowed)
			return err
		}))
	}
	changeGrant(false)
	for _, tc := range []struct {
		method  string
		headers map[string]string
	}{
		{"GET", nil}, {"HEAD", nil}, {"GET", map[string]string{"Range": "bytes=0-7"}},
		{"GET", map[string]string{"If-None-Match": ready.ETag}},
		{"HEAD", map[string]string{"Range": "bytes=0-7", "If-None-Match": ready.ETag}},
	} {
		denied := check(t, server, tc.method, content, owner, tc.headers, 404)
		if denied.header.Get("ETag") != "" || denied.header.Get("Content-Disposition") != "" || denied.header.Get("Content-Range") != "" {
			t.Fatalf("revoked request exposed artifact headers: %v", denied.header)
		}
	}
	changeGrant(true)
	stop()
	server, stop = open(true)
	cached := check(t, server, "GET", content, owner, nil, 200)
	if !bytes.Equal(cached.body, pack.body) || cached.header.Get("ETag") != ready.ETag {
		t.Fatal("ready ZIP changed across restart")
	}
	t.Log("real PostgreSQL grant change hid artifact on GET, HEAD, Range and cached requests")

	objects.fault.Store(true)
	faultKey := dl.NewID()
	failure := create(t, server, faultKey, selection, 202)
	failed := poll(t, server, failure.ID, contract.ArchiveFailed)
	if failed.ErrorType != "archive_source_unavailable" || failed.DownloadURL != "" {
		t.Fatalf("fault leaked an artifact: %+v", failed)
	}
	check(t, server, "GET", "/api/web/archives/"+failed.ID+"/content", owner, nil, 409)
	awaitRemoved(t, filepath.Join(archiveDir, failed.ID+".part"))
	objects.fault.Store(false)
	t.Log("injected mid-read error failed the entire package and removed the private partial")

	// Expiry must deny new headers without removing an artifact leased by
	// a response that had already passed authorization.
	reading := make(chan result, 1)
	go func() {
		got, err := request(t.Context(), server, "GET", content, owner, "", map[string]string{"X-D1-Pause": "body"})
		reading <- result{got, err}
	}()
	select {
	case <-archiveStarted:
	case <-time.After(4 * time.Second):
		t.Fatal("archive download did not start")
	}
	exec(`UPDATE oxi_go.archive_jobs SET expires_at=now()-interval '1 second' WHERE id=$1`, queued.ID)
	check(t, server, "GET", "/api/web/archives/"+queued.ID, owner, nil, 410)
	check(t, server, "HEAD", content, owner, map[string]string{"Range": "bytes=0-7", "If-None-Match": ready.ETag}, 410)
	time.Sleep(1100 * time.Millisecond)
	publishedPath := filepath.Join(archiveDir, queued.ID+".zip")
	_, err = os.Stat(publishedPath)
	must(t, err)
	close(archiveResume)
	finished := <-reading
	must(t, finished.err)
	expectStatus(t, finished.response, 200)
	if !bytes.Equal(finished.body, pack.body) {
		t.Fatal("expiring archive interrupted a leased response")
	}
	awaitRemoved(t, publishedPath)
	t.Log("expired archive gave 410 while an earlier response finished, then removed the ZIP")
	stop()

	server, stop = open(false)
	interrupted := create(t, server, dl.NewID(), direct, 202)
	claimed, err := store.Claim(t.Context())
	must(t, err)
	if claimed.ID != interrupted.ID {
		t.Fatalf("claimed %s, want %s", claimed.ID, interrupted.ID)
	}
	pending := filepath.Join(archiveDir, claimed.ID+".part")
	must(t, os.WriteFile(pending, []byte("interrupted private output"), 0600))
	stop()
	server, stop = open(true)
	defer stop()
	poll(t, server, interrupted.ID, contract.ArchiveFailed)
	awaitRemoved(t, pending)
	waitUntil(t, func() bool {
		var pins int
		must(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM oxi_go.fixture_pins WHERE owner=$1`, interrupted.ID).Scan(&pins))
		return pins == 0
	}, "interrupted archive pins were not cleaned up")
	empty := dl.NewID()
	must(t, root.WriteFile("empty", nil, 0600))
	seed(empty, dl.NewID(), "empty.txt", "empty", nil)
	emptyPath := "/api/files/" + empty + "?original=true"
	check(t, server, "GET", emptyPath, owner, nil, 200)
	if result := check(t, server, "GET", emptyPath, owner, map[string]string{"Range": "bytes=0-"}, 416); result.header.Get("Content-Range") != "bytes */0" {
		t.Fatalf("empty original gave wrong unsatisfied range: %v", result.header)
	}
}

func awaitRemoved(t *testing.T, path string) {
	t.Helper()
	waitUntil(t, func() bool {
		_, err := os.Stat(path)
		return errors.Is(err, os.ErrNotExist)
	}, "workspace entry was not removed: "+path)
}

func waitUntil(t *testing.T, predicate func() bool, message string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if predicate() {
			return
		}
	}
	t.Fatal(message)
}
