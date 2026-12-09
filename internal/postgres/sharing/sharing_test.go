package sharing_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/media"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	pgsharing "github.com/AtalayaLabs/OxiCloud/internal/postgres/sharing"
	pgteam "github.com/AtalayaLabs/OxiCloud/internal/postgres/team"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const fixturePassword = "R3S synthetic fixture password"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func decode[T any](t *testing.T, data []byte) (result T) {
	t.Helper()
	must(t, json.Unmarshal(data, &result))
	return
}

type fixture struct {
	t                  *testing.T
	db                 *pgxpool.Pool
	store              core.Store
	objects            *objectstore.Local
	base, owner, drive string
	root, folder       string
	file, empty, peer  string
	archiveDir         string
	pinned, release    chan struct{}
}

var sample = []byte("R3S original bytes\nSecond line.\n")

type pausedArchive struct {
	http.ResponseWriter
	pinned, release chan struct{}
	once            sync.Once
}

func (w *pausedArchive) Write(data []byte) (int, error) {
	w.once.Do(func() {
		close(w.pinned)
		<-w.release
	})
	return w.ResponseWriter.Write(data)
}

func start(t *testing.T, public bool) fixture {
	t.Helper()
	dsn := os.Getenv("OXICLOUD_R3S_TEST_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_R3S_TEST_PG to the synthetic r3s loopback database")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "r3s" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("fixture requires the isolated r3s loopback database")
	}
	admin, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(admin.Close)
	name := "r3s_" + strings.ReplaceAll(core.NewID(), "-", "")
	quoted := pgx.Identifier{name}.Sanitize()
	_, err = admin.Exec(t.Context(), "CREATE DATABASE "+quoted)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := admin.Exec(ctx, "DROP DATABASE "+quoted)
		must(t, err)
	})
	cfg.ConnConfig.Database = name
	db, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(db.Close)
	f := fixture{t: t, db: db, store: core.Store{Pool: db, BrowserIdentity: true}}
	dir := t.TempDir()
	paths := migrations.Paths{Objects: filepath.Join(dir, "objects"), Staging: filepath.Join(dir, "uploads"), Archives: filepath.Join(dir, "archives")}
	f.archiveDir, f.pinned, f.release = paths.Archives, make(chan struct{}), make(chan struct{})
	for _, path := range []string{paths.Objects, paths.Staging, paths.Archives} {
		must(t, os.Mkdir(path, 0700))
	}
	must(t, migrations.ApplyR3I3Fixture(t.Context(), db, paths, false))
	f.store.PublicSharing = public
	f.exec(pgsharing.Schema)
	// Revision 13 lands public_links.mode after the sharing tables, so the
	// fixture installs the two in the ledger's order.
	f.exec(pgteam.HandoffSchemaSQL)
	f.objects, err = objectstore.New(paths.Objects)
	must(t, err)
	t.Cleanup(func() { must(t, f.objects.Close()) })
	owner, err := f.store.Setup(t.Context(), "r3s-owner", "r3s-owner@example.invalid", core.HashPassword(fixturePassword, nil))
	must(t, err)
	f.owner = owner.ID
	must(t, db.QueryRow(t.Context(), "SELECT id,root_id FROM oxi_go.drives WHERE default_for=$1", owner.ID).Scan(&f.drive, &f.root))
	var postgres string
	must(t, db.QueryRow(t.Context(), "SHOW server_version").Scan(&postgres))
	t.Logf("PostgreSQL %s at 127.0.0.1:%d, fresh %s", postgres, cfg.ConnConfig.Port, name)
	f.folder = core.NewID()
	f.exec(`INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id) VALUES($1,$2,$3,'folder','共享资料',$4)`,
		f.folder, f.drive, f.root, f.owner)
	f.file = f.publish(f.folder, "原件.txt", sample)
	f.empty = f.publish(f.folder, "空.txt", nil)
	f.peer = f.publish(f.root, "private.txt", []byte("outside the link"))
	api, err := webbase.New(f.store, "r3s-fixture", "")
	must(t, err)
	catalog := f.store.Sharing()
	browser, err := sharing.NewBrowser(catalog.Links, sha256.Sum256([]byte("synthetic fixture ring")), false)
	must(t, err)
	auth := func(r *http.Request, mutation bool) (contract.Principal, error) {
		if public && (r.URL.Query().Has("share") || r.Header.Get("Cookie") != "" && !strings.Contains(r.Header.Get("Cookie"), "oxicloud_session=")) {
			return browser.Visitor(r, mutation)
		}
		return api.AuthenticateDownload(r, mutation)
	}
	pin := pgdownload.Originals(db, catalog)
	jobs := catalog.Archives()
	delivery := core.ShareDelivery{Catalog: catalog, Jobs: jobs}
	archives, err := download.Open(t.Context(), paths.Archives, auth, pin, f.objects, jobs, download.DefaultLimits())
	must(t, err)
	t.Cleanup(func() { must(t, archives.Close()) })
	if public {
		archives.AllowPrincipal(func(p contract.Principal, _ *http.Request) bool { return p.Kind == sharing.VisitorKind })
	}
	archives.SetDeliveryAdmission(delivery.Admit)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		archives.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-stopped })
	original := http.NewServeMux()
	download.Register(original, archives)
	mux := http.NewServeMux()
	api.Register(mux, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if public && r.URL.Query().Has("share") && strings.HasPrefix(r.URL.Path, "/api/files/") {
			r = r.Clone(r.Context())
			q := r.URL.Query()
			q.Set("original", "true")
			r.URL.RawQuery = q.Encode()
		}
		bound, err := sharing.BindIntent(r)
		if err == nil && public && sharing.RequestIntent(bound.Context()) != "" {
			var p contract.Principal
			p, err = auth(bound, false)
			if err == nil {
				target := sharing.IntentTarget{FileID: contract.FileID(r.PathValue("id"))}
				if strings.HasSuffix(r.URL.Path, "/content") {
					target = sharing.IntentTarget{ArchiveID: r.PathValue("id")}
				}
				err = delivery.CheckIntent(bound.Context(), p, target)
			}
		}
		if err != nil {
			sharing.WriteError(w, r, contract.Principal{}, err)
			return
		}
		original.ServeHTTP(w, bound)
	}))
	team.Register(mux, core.TeamStore{Store: f.store, Record: core.RecordTeamOperation}, api.AuthenticateUpload)
	browser.RegisterOwner(mux, api.AuthenticateDownload)
	uploadCatalog, err := pgupload.New(db, catalog, catalog, f.store, objectstore.Backend, pgupload.DefaultLimits())
	must(t, err)
	uploadCatalog.RequireContinuationAuthorization()
	uploads, err := upload.NewService(uploadCatalog, f.objects, paths.Staging, upload.DefaultConfig())
	must(t, err)
	upload.Register(mux, uploads, func(r *http.Request, mutation bool) (contract.Principal, error) {
		if !public || !(r.URL.Query().Has("share") || r.Header.Get("Cookie") != "" && !strings.Contains(r.Header.Get("Cookie"), "oxicloud_session=")) {
			return api.AuthenticateUpload(r, mutation)
		}
		if mutation && !api.SameOrigin(r) {
			return contract.Principal{}, upload.ErrForbidden
		}
		p, err := browser.Visitor(r, mutation)
		switch {
		case errors.Is(err, download.ErrForbidden):
			err = upload.ErrForbidden
		case errors.Is(err, download.ErrNotFound):
			err = upload.ErrNotFound
		}
		return p, err
	})
	box := core.ShareUpload{Catalog: catalog, Uploads: uploads}
	publicResources := http.NewServeMux()
	if public {
		browser.RegisterPublic(mux, delivery.Mint)
		browser.RegisterPublicUpload(mux, box.Create)
		rep, err := media.New(media.Config{Authenticate: auth,
			Pin: pgdownload.Originals(db, core.SharePreviewCatalog{SharingCatalog: catalog}), Objects: f.objects, Concurrency: 2})
		must(t, err)
		media.Register(mux, rep)
		mux.HandleFunc("GET /r3s-fixture", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><title>R3S transfer fixture</title><a id="original">Save original</a> <a id="archive">Save ZIP</a>`)
		})
		publicResources.HandleFunc("GET /api/folders/{id}/resources", func(w http.ResponseWriter, r *http.Request) {
			p, err := browser.Visitor(r, false)
			if err == nil {
				var page core.Page
				page, err = catalog.PublicListing(r.Context(), p, r.PathValue("id"), core.PageQuery{Limit: 2})
				if err == nil {
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(page)
					return
				}
			}
			sharing.WriteError(w, r, p, err)
		})
		publicResources.HandleFunc("GET /api/files/{id}", func(w http.ResponseWriter, r *http.Request) {
			p, err := browser.Visitor(r, false)
			if err == nil {
				var item core.Item
				item, err = catalog.PublicMetadata(r.Context(), p, sharing.Target{ID: r.PathValue("id"), Kind: "file"})
				if err == nil {
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(item)
					return
				}
			}
			sharing.WriteError(w, r, p, err)
		})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !public && r.Header.Get("X-R3S-Pause") == "1" && strings.HasSuffix(r.URL.Path, "/content") {
			w = &pausedArchive{ResponseWriter: w, pinned: f.pinned, release: f.release}
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err == nil && public && q.Has("share") &&
			(q.Get("metadata") == "true" || strings.HasSuffix(r.URL.Path, "/resources")) {
			publicResources.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.base = server.URL
	t.Logf("loopback HTTP %s", f.base)
	return f
}

func (f fixture) exec(query string, args ...any) {
	f.t.Helper()
	_, err := f.db.Exec(f.t.Context(), query, args...)
	must(f.t, err)
}

func (f fixture) publish(folder, name string, data []byte) string {
	f.t.Helper()
	file := core.NewID()
	f.publishVersion(file, folder, name, data)
	return file
}

func (f fixture) publishVersion(file, folder, name string, data []byte) {
	f.t.Helper()
	version := core.NewID()
	ref := contract.ObjectRef{Backend: objectstore.Backend, Key: core.NewID()}
	hash := sha256.Sum256(data)
	ctx := f.t.Context()
	must(f.t, f.objects.Put(ctx, contract.ObjectSpec{Ref: ref, SizeBytes: int64(len(data)), SHA256: hash}, bytes.NewReader(data)))
	must(f.t, pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
		queries := []struct {
			query string
			args  []any
		}{
			{`INSERT INTO oxi_go.objects(backend,key,size,sha256) VALUES($1,$2,$3,$4)`, []any{ref.Backend, ref.Key, len(data), hash[:]}},
			{`INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id,current_version)
 VALUES($1,$2,$3,'file',$4,$5,$6) ON CONFLICT(id) DO UPDATE SET current_version=excluded.current_version`,
				[]any{file, f.drive, folder, name, f.owner, version}},
			{`INSERT INTO oxi_go.versions(id,file_id,backend,object_key,mime) VALUES($1,$2,$3,$4,'text/plain')`, []any{version, file, ref.Backend, ref.Key}},
		}
		for _, q := range queries {
			if _, err := tx.Exec(ctx, q.query, q.args...); err != nil {
				return err
			}
		}
		return nil
	}))
}

func (f fixture) client() *http.Client {
	jar, err := cookiejar.New(nil)
	must(f.t, err)
	return &http.Client{Jar: jar, Timeout: 15 * time.Second}
}

func (f fixture) send(c *http.Client, method, path string, body any, headers map[string]string) (*http.Response, []byte, error) {
	if body == nil {
		return f.stream(c, method, path, "", nil, headers)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	return f.stream(c, method, path, "application/json", bytes.NewReader(encoded), headers)
}

// stream sends a body send cannot: an upload part is application/octet-stream
// and every byte of it is hashed.
func (f fixture) stream(c *http.Client, method, path, contentType string, reader io.Reader, headers map[string]string) (*http.Response, []byte, error) {
	r, err := http.NewRequestWithContext(f.t.Context(), method, f.base+path, reader)
	if err != nil {
		return nil, nil, err
	}
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	r.Header.Set("Origin", f.base)
	for _, cookie := range c.Jar.Cookies(r.URL) {
		if cookie.Name == "oxicloud_csrf" {
			r.Header.Set("X-CSRF-Token", cookie.Value)
		}
	}
	for key, value := range headers {
		r.Header.Set(key, value)
	}
	response, err := c.Do(r)
	if err != nil {
		return nil, nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	return response, data, err
}

func (f fixture) request(c *http.Client, method, path string, status int, body any, headers map[string]string) ([]byte, http.Header) {
	f.t.Helper()
	r, data, err := f.send(c, method, path, body, headers)
	must(f.t, err)
	if r.StatusCode != status {
		f.t.Fatalf("%s %s => %d, expected %d: %.300s", method, path, r.StatusCode, status, data)
	}
	f.t.Logf("%s %s => %d (%d bytes)", method, strings.Split(path, "?")[0], status, len(data))
	return data, r.Header
}

func (f fixture) login(username string) *http.Client {
	c := f.client()
	f.request(c, "POST", "/api/auth/login", 200, map[string]string{"username": username, "password": fixturePassword}, nil)
	return c
}

func (f fixture) create(c *http.Client, id, kind string, extra map[string]any) sharing.Link {
	body := map[string]any{"item_id": id, "item_type": kind}
	for key, value := range extra {
		body[key] = value
	}
	data, _ := f.request(c, "POST", "/api/shares", 201, body, nil)
	return decode[sharing.Link](f.t, data)
}

func (f fixture) archive(c *http.Client, link string, selection contract.CreateArchive) contract.ArchiveStatus {
	f.t.Helper()
	q := ""
	if link != "" {
		q = "?share=" + link
	}
	data, _ := f.request(c, "POST", "/api/web/archives"+q, 202, selection, map[string]string{"Idempotency-Key": core.NewID()})
	job := decode[contract.ArchiveStatus](f.t, data)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		data, _ = f.request(c, "GET", "/api/web/archives/"+job.ID+q, 200, nil, nil)
		job = decode[contract.ArchiveStatus](f.t, data)
		if job.State == contract.ArchiveReady {
			return job
		}
		if job.State == contract.ArchiveFailed {
			f.t.Fatal("archive preparation failed")
		}
	}
	f.t.Fatal("archive never became ready")
	return job
}

func checkZIP(t *testing.T, data []byte, expected map[string][]byte) {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	must(t, err)
	if len(z.File) != len(expected) {
		t.Fatalf("ZIP has %d entries, want %d", len(z.File), len(expected))
	}
	for _, entry := range z.File {
		want, ok := expected[entry.Name]
		if !ok {
			t.Fatalf("unexpected ZIP entry %q", entry.Name)
		}
		reader, err := entry.Open()
		must(t, err)
		body, err := io.ReadAll(reader)
		must(t, err)
		must(t, reader.Close())
		if sha256.Sum256(body) != sha256.Sum256(want) {
			t.Fatalf("ZIP entry %q has different bytes", entry.Name)
		}
		t.Logf("ZIP entry %q SHA-256 %x", entry.Name, sha256.Sum256(body))
	}
}

func TestReadyArchiveRechecksChildGrant(t *testing.T) {
	f := start(t, false)
	owner := f.login("r3s-owner")
	memberID := core.NewID()
	f.exec(`INSERT INTO oxi_go.users(id,username,email,password,role)
 VALUES($1,'r3s-reader','r3s-reader@example.invalid',$2,'user')`, memberID, core.HashPassword(fixturePassword, nil))
	f.exec(`INSERT INTO oxi_go.user_quota(id) VALUES($1)`, memberID)
	member := f.login("r3s-reader")
	groupData, _ := f.request(owner, "POST", "/api/groups", 201, map[string]string{"name": "R3S child group"}, nil)
	group := decode[struct{ ID string }](t, groupData).ID
	f.request(owner, "POST", "/api/groups/"+group+"/members", 201, map[string]string{"user_id": memberID}, nil)
	grant := func(file string, subject team.Subject) string {
		body := team.GrantInput{Resource: team.Resource{Type: "file", ID: file}, Subject: subject, Role: "viewer"}
		data, _ := f.request(owner, "POST", "/api/grants", 201, body, nil)
		result := decode[struct {
			Grants []team.Grant `json:"grants"`
		}](t, data)
		if len(result.Grants) != 1 {
			t.Fatal("grant creation did not return exactly one grant")
		}
		return result.Grants[0].ID
	}
	childGroup := team.Subject{Type: "group", ID: group}
	doomed := grant(f.file, childGroup)
	grant(f.empty, team.Subject{Type: "user", ID: memberID})
	selection := contract.CreateArchive{FileIDs: []contract.FileID{contract.FileID(f.file), contract.FileID(f.empty)}}
	job := f.archive(member, "", selection)
	data, headers := f.request(member, "GET", job.DownloadURL, 200, nil, nil)
	checkZIP(t, data, map[string][]byte{"原件.txt": sample, "空.txt": nil})
	etag := headers.Get("ETag")
	pinned := make(chan []byte, 1)
	var release sync.Once
	unpause := func() { release.Do(func() { close(f.release) }) }
	defer unpause()
	go func() {
		response, body, err := f.send(member, "GET", job.DownloadURL, nil, map[string]string{"X-R3S-Pause": "1"})
		if err != nil || response.StatusCode != 200 {
			body = nil
		}
		pinned <- body
	}()
	select {
	case <-f.pinned:
	case <-time.After(5 * time.Second):
		t.Fatal("previously admitted archive did not start streaming")
	}
	f.request(owner, "DELETE", "/api/grants/"+doomed, 204, nil, nil)
	for _, attempt := range []struct {
		method string
		header map[string]string
	}{{"GET", nil}, {"HEAD", nil}, {"GET", map[string]string{"Range": "bytes=0-3"}}, {"GET", map[string]string{"If-None-Match": etag}}} {
		_, h := f.request(member, attempt.method, job.DownloadURL, 404, nil, attempt.header)
		if h.Get("ETag") != "" || h.Get("Content-Disposition") != "" {
			t.Fatal("ready archive disclosed a validator or name after child grant removal")
		}
	}
	f.request(member, "GET", "/api/web/archives/"+job.ID, 404, nil, nil)
	unpause()
	if snapshot := <-pinned; !bytes.Equal(snapshot, data) {
		t.Fatal("previously pinned admitted response changed after child grant removal")
	}
	grant(f.file, childGroup)
	fresh := f.archive(member, "", selection)
	data, _ = f.request(member, "GET", fresh.DownloadURL, 200, nil, nil)
	checkZIP(t, data, map[string][]byte{"原件.txt": sample, "空.txt": nil})
	f.exec("UPDATE oxi_go.archive_jobs SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", job.ID)
	f.request(member, "GET", job.DownloadURL, 410, nil, nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var cleaned bool
		must(t, f.db.QueryRow(t.Context(), "SELECT cleaned FROM oxi_go.archive_jobs WHERE id=$1", job.ID).Scan(&cleaned))
		if cleaned {
			if _, err := os.Stat(filepath.Join(f.archiveDir, job.ID+".zip")); !os.IsNotExist(err) {
				t.Fatalf("expired ZIP still occupies workspace: %v", err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("archive worker did not release the expired ZIP")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// A collected failure still returns its terminal state with source checks enabled.
	f.exec("UPDATE oxi_go.archive_jobs SET state='failed', expires_at=clock_timestamp()+interval '1 hour' WHERE id=$1 AND cleaned", job.ID)
	body, _ := f.request(member, "GET", "/api/web/archives/"+job.ID, 200, nil, nil)
	failed := decode[contract.ArchiveStatus](t, body)
	if failed.State != contract.ArchiveFailed || failed.ErrorType != "archive_source_unavailable" || failed.DownloadURL != "" {
		t.Fatalf("unexpected collected archive failure: %+v", failed)
	}
	f.request(member, "GET", job.DownloadURL, 409, nil, nil)
	t.Log("admitted ZIP preserved its bytes and the expired artifact released workspace")
}

func TestPublicLinksAndLogicalDelivery(t *testing.T) {
	f := start(t, true)
	owner, visitor := f.login("r3s-owner"), f.client()
	password := map[string]string{"password": fixturePassword}
	file := f.create(owner, f.file, "file", map[string]any{"password": fixturePassword, "max_downloads": 2})
	folder := f.create(owner, f.folder, "folder", map[string]any{"password": fixturePassword})
	preview := f.create(owner, f.file, "file", map[string]any{"preview_only": true})
	original := func(id, share string) string { return "/api/files/" + id + "?original=true&share=" + share }
	previewURL := func(id, share string) string { return "/api/web/files/" + id + "/preview?share=" + share }
	public := func(link sharing.Link) string { return "/api/s/" + link.Token }
	for _, link := range []sharing.Link{file, folder} {
		data, _ := f.request(visitor, "GET", public(link), 401, nil, nil)
		if !bytes.Contains(data, []byte(`"requiresPassword":true`)) || bytes.Contains(data, []byte(link.Target.ID)) {
			t.Fatal("password challenge disclosed protected metadata")
		}
		f.request(visitor, "POST", public(link)+"/verify", 401, map[string]string{"password": "wrong"}, nil)
		f.request(visitor, "POST", public(link)+"/verify", 200, password, nil)
	}
	f.request(visitor, "GET", public(preview), 200, nil, nil)
	list, _ := f.request(visitor, "GET", "/api/folders/"+f.folder+"/resources?share="+folder.ID, 200, nil, nil)
	if bytes.Contains(list, []byte(f.peer)) || !bytes.Contains(list, []byte(f.file)) {
		t.Fatal("folder did not project only its scoped children")
	}
	f.request(visitor, "GET", original(f.peer, folder.ID), 404, nil, nil)
	meta, _ := f.request(visitor, "GET", "/api/files/"+f.file+"?metadata=true&share="+file.ID, 200, nil, nil)
	if bytes.Contains(meta, []byte(f.folder)) || !bytes.Contains(meta, []byte(f.file)) {
		t.Fatal("file link metadata exposed the parent outside its scope")
	}
	f.request(visitor, "GET", "/api/files/"+f.peer+"?metadata=true&share="+folder.ID, 404, nil, nil)
	_, h := f.request(visitor, "GET", previewURL(f.file, preview.ID), 200, nil, nil)
	f.request(visitor, "GET", previewURL(f.file, preview.ID), 304, nil, map[string]string{"If-None-Match": h.Get("ETag")})
	f.request(visitor, "GET", original(f.file, preview.ID), 403, nil, nil)
	_, h = f.request(visitor, "HEAD", original(f.file, file.ID), 200, nil, nil)
	fileETag := h.Get("ETag")
	f.request(visitor, "GET", original(f.file, file.ID), 304, nil, map[string]string{"If-None-Match": fileETag})
	f.request(visitor, "GET", original(f.file, file.ID), 416, nil, map[string]string{"Range": "bytes=99999-"})
	assertCount := func(link sharing.Link, want int) {
		var count, events int
		must(t, f.db.QueryRow(t.Context(), `SELECT download_count,
 (SELECT count(*) FROM oxi_go.operation_events WHERE actor_kind='share' AND actor_id=$1 AND action='download_started')
 FROM oxi_go.public_links WHERE id=$1`, link.ID).Scan(&count, &events))
		if count != want || events != want {
			t.Fatalf("link %s count/events %d/%d, expected %d", link.ID, count, events, want)
		}
		t.Logf("link %s count=%d and durable operations=%d", link.ID, count, events)
	}
	assertCount(file, 0)
	assertCount(preview, 0)
	intent := func(link sharing.Link, key string, target sharing.IntentTarget) sharing.Intent {
		data, _ := f.request(visitor, "POST", public(link)+"/downloads", 200, map[string]any{
			"idempotency_key": key, "file_id": target.FileID, "archive_id": target.ArchiveID,
		}, nil)
		return decode[sharing.Intent](t, data)
	}
	target := sharing.IntentTarget{FileID: contract.FileID(f.file)}
	key := core.NewID()
	a := intent(file, key, target)
	if replay := intent(file, key, target); replay.ID != a.ID {
		t.Fatal("intent creation did not replay")
	}
	data, _ := f.request(visitor, "GET", a.URL, 200, nil, nil)
	if !bytes.Equal(data, sample) {
		t.Fatal("original bytes differ from fixture")
	}
	b, c := intent(file, core.NewID(), target), intent(file, core.NewID(), target)
	statuses := make(chan int, 2)
	for _, candidate := range []sharing.Intent{b, c} {
		go func() {
			r, _, err := f.send(visitor, "GET", candidate.URL, nil, nil)
			if err != nil {
				statuses <- 0
			} else {
				statuses <- r.StatusCode
			}
		}()
	}
	x, y := <-statuses, <-statuses
	if !((x == 200 && y == 403) || (x == 403 && y == 200)) {
		t.Fatalf("final available admission returned %d and %d", x, y)
	}
	t.Logf("concurrent last-slot admissions returned %d and %d", x, y)
	data, _ = f.request(visitor, "GET", a.URL, 206, nil, map[string]string{"Range": "bytes=2-6"})
	if !bytes.Equal(data, sample[2:7]) {
		t.Fatal("Range retry bytes differ from admitted version")
	}
	assertCount(file, 2)
	forged := original(f.file, file.ID) + "&intent=" + core.NewID()
	f.request(visitor, "GET", forged, 404, nil, nil)
	other := f.client()
	f.request(other, "POST", public(file)+"/verify", 200, password, nil)
	f.request(other, "GET", a.URL, 404, nil, map[string]string{"Range": "bytes=2-6"})
	f.request(other, "GET", a.URL, 404, nil, map[string]string{"If-None-Match": fileETag})
	f.request(other, "HEAD", a.URL, 404, nil, nil)
	// An overwrite can have identical bytes but is a distinct immutable
	// version. Neither Range nor validators may reuse the old intent for it.
	f.publishVersion(f.file, f.folder, "原件.txt", sample)
	f.request(visitor, "GET", a.URL, 404, nil, map[string]string{"Range": "bytes=2-6"})
	_, h = f.request(visitor, "HEAD", a.URL, 404, nil, nil)
	if h.Get("ETag") != "" {
		t.Fatal("stale intent exposed the replacement validator")
	}
	assertCount(file, 2)
	job := f.archive(visitor, folder.ID, contract.CreateArchive{FolderIDs: []contract.FolderID{contract.FolderID(f.folder)}})
	zipIntent := intent(folder, core.NewID(), sharing.IntentTarget{ArchiveID: job.ID})
	data, _ = f.request(visitor, "GET", zipIntent.URL, 200, nil, nil)
	checkZIP(t, data, map[string][]byte{"共享资料/原件.txt": sample, "共享资料/空.txt": nil})
	f.request(visitor, "GET", zipIntent.URL, 206, nil, map[string]string{"Range": "bytes=0-3"})
	assertCount(folder, 1)
	selections := contract.CreateArchive{FileIDs: []contract.FileID{contract.FileID(f.file), contract.FileID(f.empty)}}
	selected := f.archive(visitor, folder.ID, selections)
	data, _ = f.request(visitor, "GET", selected.DownloadURL, 200, nil, nil)
	checkZIP(t, data, map[string][]byte{"原件.txt": sample, "空.txt": nil})
	assertCount(folder, 2)
	f.request(visitor, "GET", "/api/web/archives/"+job.ID+"?share="+file.ID, 404, nil, nil)
	f.request(owner, "DELETE", "/api/shares/"+file.ID, 204, nil, nil)
	f.request(visitor, "GET", public(file), 404, nil, nil)
	_, h = f.request(visitor, "GET", a.URL, 404, nil, map[string]string{"If-None-Match": fileETag})
	if h.Get("ETag") != "" {
		t.Fatal("revoked original disclosed a validator")
	}
	f.request(visitor, "HEAD", a.URL, 404, nil, nil)
	f.request(visitor, "GET", previewURL(f.file, preview.ID), 200, nil, nil)
	f.request(visitor, "GET", public(folder), 200, nil, nil)
	f.exec("UPDATE oxi_go.public_links SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", folder.ID)
	f.request(visitor, "GET", public(folder), 410, nil, nil)
	f.request(visitor, "GET", "/api/web/archives/"+job.ID+"?share="+folder.ID, 404, nil, nil)
	f.request(visitor, "GET", zipIntent.URL, 404, nil, map[string]string{"If-None-Match": job.ETag})
	f.request(visitor, "GET", previewURL(f.file, preview.ID), 200, nil, nil)
	f.publicBrowser(owner)
}

func TestOwnerUpdatesAndCurrentPublicPolicy(t *testing.T) {
	f := start(t, true)
	owner, visitor := f.login("r3s-owner"), f.client()
	path := "/api/shares"
	wrong := map[string]any{"item_id": f.file, "item_type": "file", "max_downloads": 0}
	f.request(owner, "POST", path, 400, wrong, nil)
	link := f.create(owner, f.file, "file", map[string]any{"item_name": "Synthetic handout", "max_downloads": 3})
	public := "/api/s/" + link.Token
	detail := path + "/" + link.ID
	if link.Name != "Synthetic handout" {
		t.Fatal("owner-assigned label was dropped")
	}
	list, _ := f.request(owner, "GET", path+"?page=1&per_page=1", 200, nil, nil)
	if links := decode[[]sharing.Link](t, list); len(links) != 1 || links[0].ID != link.ID {
		t.Fatal("owner list omitted the requested link")
	}
	f.request(visitor, "GET", public, 200, nil, nil)
	f.request(visitor, "GET", detail, 401, nil, nil)
	expires := time.Now().Add(time.Hour).Unix()
	body := map[string]any{"expires_at": expires, "password": fixturePassword, "max_downloads": nil}
	data, _ := f.request(owner, "PUT", detail, 200, body, nil)
	updated := decode[sharing.Link](t, data)
	if !updated.HasPassword || updated.MaxDownloads != nil || updated.Expires == nil || updated.Expires.Unix() != expires {
		t.Fatal("update did not set password, clear limit and parse epoch expiry independently")
	}
	f.request(visitor, "GET", public, 401, nil, nil)
	content := "/api/files/" + f.file + "?original=true&share=" + link.ID
	f.request(visitor, "HEAD", content, 404, nil, nil)
	f.request(visitor, "POST", public+"/verify", 200, map[string]string{"password": fixturePassword}, nil)
	f.request(visitor, "HEAD", content, 200, nil, nil)
	data, _ = f.request(visitor, "GET", "/api/files/"+f.file+"?share="+link.ID, 200, nil, nil)
	if !bytes.Equal(data, sample) {
		t.Fatal("legacy original URL returned different bytes")
	}
	data, _ = f.request(visitor, "GET", public, 200, nil, nil)
	if decode[sharing.Link](t, data).DownloadCount != 1 {
		t.Fatal("legacy original URL was not charged once")
	}
	// The stock dialog reads drive policies before enabling link creation.
	drives, _ := f.request(owner, "GET", "/api/drives", 200, nil, nil)
	if !bytes.Contains(bytes.ReplaceAll(drives, []byte(" "), nil), []byte(`"forbid_public_links":false`)) {
		t.Fatalf("enabled sharing did not expose the current drive policy: %s", drives)
	}
	f.exec("UPDATE oxi_go.drives SET forbid_public_links=true WHERE id=$1", f.drive)
	drives, _ = f.request(owner, "GET", "/api/drives", 200, nil, nil)
	if !bytes.Contains(bytes.ReplaceAll(drives, []byte(" "), nil), []byte(`"forbid_public_links":true`)) {
		t.Fatalf("drive policy change not visible: %s", drives)
	}
	f.request(visitor, "GET", public, 404, nil, nil)
	f.request(visitor, "HEAD", content, 404, nil, nil)
	f.request(owner, "POST", path, 403, map[string]any{"item_id": f.file, "item_type": "file"}, nil)
	f.exec("UPDATE oxi_go.drives SET forbid_public_links=false, require_public_link_password=true, max_public_link_days=1 WHERE id=$1", f.drive)
	f.request(owner, "PUT", detail, 403, map[string]any{"password": nil}, nil)
	f.request(owner, "PUT", detail, 403, map[string]any{"expires_at": nil}, nil)
	f.request(visitor, "GET", public, 200, nil, nil)
	f.request(owner, "DELETE", detail, 204, nil, nil)
	f.request(owner, "GET", detail, 404, nil, nil)
}

// Regression pin: a collection box takes files and shows nothing. The owner
// may open one on a folder only; the visitor's session is pinned to the
// link's folder with keep-both, so a drop named like an existing entry lands
// beside it instead of over it; the bytes are charged to the link's creator
// and refused past that quota; and the very visit that mints the session
// cannot list, read or download anything through the same credential.
func TestUploadOnlyCollectionBox(t *testing.T) {
	f := start(t, true)
	owner, visitor := f.login("r3s-owner"), f.client()
	path := "/api/shares"
	box := func(item, kind, mode string) map[string]any {
		return map[string]any{"item_id": item, "item_type": kind, "mode": mode}
	}
	// Only a folder can collect uploads, and the mode is a closed set.
	f.request(owner, "POST", path, 400, box(f.file, "file", sharing.ModeUploadOnly), nil)
	f.request(owner, "POST", path, 400, box(f.folder, "folder", "collect"), nil)
	data, _ := f.request(owner, "POST", path, 201, box(f.folder, "folder", sharing.ModeUploadOnly), nil)
	link := decode[sharing.Link](t, data)
	if link.Mode != sharing.ModeUploadOnly || link.Kind != "folder" || link.Target.ID != f.folder || link.Token == "" {
		t.Fatalf("owner DTO %+v", link)
	}
	// A file link cannot be turned into a box afterwards either.
	handout := f.create(owner, f.file, "file", nil)
	f.request(owner, "PUT", path+"/"+handout.ID, 400, map[string]any{"mode": sharing.ModeUploadOnly}, nil)
	public := "/api/s/" + link.Token
	data, _ = f.request(visitor, "GET", public, 200, nil, nil)
	opened := decode[sharing.Link](t, data)
	if opened.Mode != sharing.ModeUploadOnly || opened.Target.ID != f.folder || opened.Token != "" || opened.Creator != "" {
		t.Fatalf("visitor DTO %+v", opened)
	}
	// The visit reads nothing: no listing, no metadata, no original, no intent.
	share := "?share=" + link.ID
	f.request(visitor, "GET", "/api/folders/"+f.folder+"/resources"+share, 404, nil, nil)
	f.request(visitor, "GET", "/api/files/"+f.file+"?metadata=true"+share, 404, nil, nil)
	f.request(visitor, "GET", "/api/files/"+f.file+"?original=true"+share, 404, nil, nil)
	f.request(visitor, "POST", public+"/downloads", 404, map[string]any{"idempotency_key": core.NewID(), "file_id": f.file}, nil)
	// The box obeys the drive policy: a read-only drive cannot collect (the
	// write-level grant refuses the create as "not found", and a live visit
	// reads the policy refusal the same way, never as a hint that the box
	// exists), and forbid_public_links covers it like any other public link.
	f.exec("UPDATE oxi_go.drives SET writable=false WHERE id=$1", f.drive)
	f.request(owner, "POST", path, 404, box(f.folder, "folder", sharing.ModeUploadOnly), nil)
	f.request(visitor, "GET", public, 404, nil, nil)
	f.request(visitor, "POST", public+"/uploads", 404, map[string]any{"name": "notes.txt", "size_bytes": 0, "sha256": digest(nil)}, map[string]string{"Idempotency-Key": core.NewID()})
	f.exec("UPDATE oxi_go.drives SET writable=true, forbid_public_links=true WHERE id=$1", f.drive)
	f.request(owner, "POST", path, 403, box(f.folder, "folder", sharing.ModeUploadOnly), nil)
	f.request(visitor, "GET", public, 404, nil, nil)
	f.exec("UPDATE oxi_go.drives SET forbid_public_links=false WHERE id=$1", f.drive)
	f.request(visitor, "GET", public, 200, nil, nil)

	mint := func(name string, content []byte) (contract.UploadStatus, map[string]any, map[string]string) {
		t.Helper()
		declaration := map[string]any{"name": name, "size_bytes": len(content), "sha256": digest(content)}
		headers := map[string]string{"Idempotency-Key": core.NewID()}
		data, _ := f.request(visitor, "POST", public+"/uploads", 201, declaration, headers)
		return decode[contract.UploadStatus](t, data), declaration, headers
	}
	put := func(session string, content []byte) contract.Part {
		t.Helper()
		r, data, err := f.stream(visitor, "PUT", "/api/web/uploads/"+session+"/parts/0", "application/octet-stream",
			bytes.NewReader(content), map[string]string{"X-Part-SHA256": digest(content)})
		must(t, err)
		if r.StatusCode != 200 {
			t.Fatalf("part => %d: %.300s", r.StatusCode, data)
		}
		return decode[contract.Part](t, data)
	}
	quota := func() int64 {
		var used int64
		must(t, f.db.QueryRow(t.Context(), `SELECT used FROM oxi_go.user_quota WHERE id=$1`, f.owner).Scan(&used))
		return used
	}
	// The name collides with the fixture file on purpose: the session must be
	// pinned to the link's folder with keep-both, which the visitor never
	// chose, and the drop must land beside the file, never over it.
	var before, after string
	must(t, f.db.QueryRow(t.Context(), `SELECT current_version::text FROM oxi_go.nodes WHERE id=$1`, f.file).Scan(&before))
	used := quota()
	content := []byte("dropped through the collection box\n")
	session, declaration, headers := mint("原件.txt", content)
	if session.State != contract.Uploading || session.Receipt != nil || len(session.MissingRanges) != 1 || session.MissingRanges[0].First != 0 {
		t.Fatalf("session %+v", session)
	}
	var folder, conflict, fileID string
	must(t, f.db.QueryRow(t.Context(), `SELECT folder_id::text,conflict,coalesce(file_id::text,'') FROM oxi_go.upload_sessions WHERE id=$1`, session.ID).Scan(&folder, &conflict, &fileID))
	if folder != f.folder || conflict != string(contract.KeepBoth) || fileID != "" {
		t.Fatalf("session pinned to %s/%s/%s", folder, conflict, fileID)
	}
	// The same key replays the same session as 200, like the ordinary route.
	data, _ = f.request(visitor, "POST", public+"/uploads", 200, declaration, headers)
	if decode[contract.UploadStatus](t, data).ID != session.ID {
		t.Fatal("key replay minted a second session")
	}
	// A visitor cannot smuggle a destination or a conflict policy either.
	for _, body := range []map[string]any{
		{"name": "notes.txt", "size_bytes": len(content), "sha256": digest(content), "folder_id": f.root},
		{"name": "notes.txt", "size_bytes": len(content), "sha256": digest(content), "conflict": "replace"},
		{"name": "notes.txt", "size_bytes": len(content), "sha256": digest(content), "file_id": f.file},
	} {
		f.request(visitor, "POST", public+"/uploads", 400, body, map[string]string{"Idempotency-Key": core.NewID()})
	}
	if part := put(session.ID, content); part.Index != 0 || part.SizeBytes != int64(len(content)) {
		t.Fatalf("part %+v", part)
	}
	data, _ = f.request(visitor, "POST", "/api/web/uploads/"+session.ID+"/complete", 200, nil, nil)
	receipt := decode[contract.UploadReceipt](t, data)
	if receipt.File.Name != "原件 (2).txt" || receipt.File.ID == "" || string(receipt.File.ID) == f.file || receipt.SizeBytes != int64(len(content)) {
		t.Fatalf("receipt %+v", receipt)
	}
	var parent, holder string
	must(t, f.db.QueryRow(t.Context(), `SELECT current_version::text FROM oxi_go.nodes WHERE id=$1`, f.file).Scan(&after))
	must(t, f.db.QueryRow(t.Context(), `SELECT parent_id::text,owner_id::text FROM oxi_go.nodes WHERE id=$1`, string(receipt.File.ID)).Scan(&parent, &holder))
	if after != before || parent != f.folder || holder != f.owner {
		t.Fatalf("drop replaced %s (%s -> %s) or landed in %s under %s", f.file, before, after, parent, holder)
	}
	if delta := quota() - used; delta != int64(len(content)) {
		t.Fatalf("drop charged the creator %d bytes, expected %d", delta, len(content))
	}
	// The bytes are charged to the creator, so the creator's quota refuses
	// the next drop: a visitor cannot borrow space the creator does not have.
	f.exec("UPDATE oxi_go.user_quota SET quota=used WHERE id=$1", f.owner)
	second, _, _ := mint("second.txt", content)
	put(second.ID, content)
	data, _ = f.request(visitor, "POST", "/api/web/uploads/"+second.ID+"/complete", 507, nil, nil)
	if !bytes.Contains(data, []byte(`"error_type":"quota_exceeded"`)) {
		t.Fatalf("quota refusal => %s", data)
	}
}

func digest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func (f fixture) publicBrowser(owner *http.Client) {
	dir := os.Getenv("OXICLOUD_R3S_BROWSER_EVIDENCE")
	if dir == "" {
		f.t.Log("browser evidence disabled without OXICLOUD_R3S_BROWSER_EVIDENCE")
		return
	}
	file := f.create(owner, f.file, "file", map[string]any{"password": fixturePassword})
	folder := f.create(owner, f.folder, "folder", map[string]any{"password": fixturePassword})
	args := []string{filepath.Join("testdata", "browser.cjs"), f.base, dir, file.Token, folder.Token, f.file, f.folder}
	cmd := exec.CommandContext(f.t.Context(), "node", args...)
	out, err := cmd.CombinedOutput()
	f.t.Logf("Edge witness: %s", out)
	must(f.t, err)
	original, err := os.ReadFile(filepath.Join(dir, "original.txt"))
	must(f.t, err)
	if !bytes.Equal(original, sample) {
		f.t.Fatal("saved native original differs from source")
	}
	data, err := os.ReadFile(filepath.Join(dir, "archive.zip"))
	must(f.t, err)
	checkZIP(f.t, data, map[string][]byte{"共享资料/原件.txt": sample, "共享资料/空.txt": nil})
	f.t.Logf("native original SHA-256 %x, native ZIP SHA-256 %x", sha256.Sum256(original), sha256.Sum256(data))
}
