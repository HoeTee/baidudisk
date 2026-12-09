package fileops_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/fileops"
	"github.com/AtalayaLabs/OxiCloud/internal/history"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	pgfileops "github.com/AtalayaLabs/OxiCloud/internal/postgres/fileops"
	pghistory "github.com/AtalayaLabs/OxiCloud/internal/postgres/history"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/server"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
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
	if os.Getenv("OXICLOUD_R3N_TEST") != "1" {
		t.Skip("set OXICLOUD_R3N_TEST=1 to run the owned PostgreSQL and loopback HTTP fixture")
	}
	dsn := os.Getenv("OXICLOUD_R3N_TEST_PG")
	if dsn == "" {
		t.Fatal("OXICLOUD_R3N_TEST=1 requires OXICLOUD_R3N_TEST_PG")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.User != "r3n_fixture" ||
		cfg.ConnConfig.Database != "r3n_fileops" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("fixture requires the owned r3n_fixture/r3n_fileops loopback database")
	}
	admin, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(admin.Close)
	name := "r3n_" + strings.ReplaceAll(core.NewID(), "-", "")
	quoted := pgx.Identifier{name}.Sanitize()
	_, err = admin.Exec(t.Context(), "CREATE DATABASE "+quoted)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := admin.Exec(ctx, "DROP DATABASE "+quoted)
		must(t, err)
	})
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(pool.Close)
	var version string
	must(t, pool.QueryRow(t.Context(), "SHOW server_version").Scan(&version))
	t.Logf("PostgreSQL %s on 127.0.0.1:%d, fresh synthetic database %s", version, cfg.ConnConfig.Port, name)
	return pool
}

type fixture struct {
	pool    *pgxpool.Pool
	store   core.Store
	objects *objectstore.Local
	enabled *httptest.Server
	off     *httptest.Server
}

func start(t *testing.T) fixture {
	t.Helper()
	pool := database(t)
	parent := os.Getenv("OXICLOUD_R3N_TEST_ARTIFACTS")
	if parent == "" {
		parent = t.TempDir()
	}
	root, err := os.MkdirTemp(parent, "fixture-")
	must(t, err)
	paths := migrations.Paths{
		Objects: filepath.Join(root, "objects"), Staging: filepath.Join(root, "staging"), Archives: filepath.Join(root, "archives"),
	}
	for _, directory := range []string{paths.Objects, paths.Staging, paths.Archives} {
		must(t, os.Mkdir(directory, 0700))
	}
	ctx := t.Context()
	must(t, migrations.Apply(ctx, pool, paths))
	must(t, migrations.Ready(ctx, pool, paths))
	objects, err := objectstore.New(paths.Objects)
	must(t, err)
	t.Cleanup(func() { must(t, objects.Close()) })
	store := core.Store{Pool: pool, BrowserIdentity: true}
	api, err := webbase.New(store, "r3n-fixture", "")
	must(t, err)
	repo, err := pgupload.New(pool, store, store, store, objectstore.Backend, pgupload.DefaultLimits())
	must(t, err)
	repo.RequireContinuationAuthorization()
	uploads, err := upload.NewService(repo, objects, paths.Staging, upload.DefaultConfig())
	must(t, err)
	jobs := pgdownload.Store{Pool: pool, Catalog: store, RequireStatusSources: true}
	archives, err := download.Open(ctx, paths.Archives, api.AuthenticateDownload, pgdownload.Originals(pool, store), objects, jobs, download.DefaultLimits())
	must(t, err)
	t.Cleanup(func() { must(t, archives.Close()) })
	admission := store.DeliveryAdmission(jobs)
	archives.SetDeliveryAdmission(admission)
	originals := http.NewServeMux()
	download.Register(originals, archives)
	launch := func(enabled bool) *httptest.Server {
		probe := func(ctx context.Context) error { return migrations.Ready(ctx, pool, paths) }
		app := server.Handler(server.Identity{Version: "r3n-fixture"}, probe, func(mux *http.ServeMux) {
			api.Register(mux, originals)
			upload.Register(mux, uploads, api.AuthenticateUpload)
			team.Register(mux, core.TeamStore{Store: store, Record: core.RecordTeamOperation}, api.AuthenticateUpload)
			history.RegisterWithAdmission(mux, pghistory.Store{Core: store}, api.AuthenticateDownload, objects, admission)
			if enabled {
				fileops.Register(mux, pgfileops.Store{Store: store}, api.AuthenticateDownload)
			}
		}, nil)
		httpServer := httptest.NewServer(app)
		t.Cleanup(httpServer.Close)
		return httpServer
	}
	off := launch(false)
	enabled := launch(true)
	t.Logf("enabled HTTP %s, disabled HTTP %s, roots %s", enabled.URL, off.URL, root)
	return fixture{pool, store, objects, enabled, off}
}

type client struct {
	server *httptest.Server
	http   *http.Client
}

type reply struct {
	status int
	header http.Header
	body   []byte
}

func browser(t *testing.T, s *httptest.Server) client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	must(t, err)
	return client{s, &http.Client{Jar: jar, Timeout: 15 * time.Second}}
}

func (a client) request(method, path string, body any, headers map[string]string) (reply, error) {
	var input io.Reader
	switch v := body.(type) {
	case io.Reader:
		input = v
	case nil:
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return reply{}, err
		}
		input = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, a.server.URL+path, input)
	if err != nil {
		return reply{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != "GET" && method != "HEAD" {
		req.Header.Set("Origin", a.server.URL)
		for _, cookie := range a.http.Jar.Cookies(req.URL) {
			if cookie.Name == "oxicloud_csrf" {
				req.Header.Set("X-CSRF-Token", cookie.Value)
			}
		}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := a.http.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return reply{res.StatusCode, res.Header, b}, err
}

func (a client) call(t *testing.T, method, path string, body any, status int) reply {
	t.Helper()
	result, err := a.request(method, path, body, nil)
	must(t, err)
	result.check(t, status)
	return result
}

func (r reply) check(t *testing.T, status int) {
	t.Helper()
	if r.status != status {
		t.Fatalf("HTTP %d, expected %d, body %s", r.status, status, r.body)
	}
}

func parse[T any](t *testing.T, r reply) T {
	t.Helper()
	var v T
	must(t, json.Unmarshal(r.body, &v))
	return v
}

func (a client) folder(t *testing.T, parent, name string) string {
	t.Helper()
	r := a.call(t, "POST", "/api/folders", map[string]string{"parent_id": parent, "name": name}, 201)
	return parse[core.Item](t, r).ID
}

func (a client) publish(t *testing.T, folder, name, data string, previous contract.UploadReceipt) contract.UploadReceipt {
	t.Helper()
	digest := sha256.Sum256([]byte(data))
	d := contract.CreateUpload{FolderID: contract.FolderID(folder), Name: name, SizeBytes: int64(len(data)), SHA256: digest, Conflict: contract.Fail}
	if previous.VersionID != "" {
		d.Conflict, d.BaseVersion, d.FileID = contract.Replace, previous.VersionID, previous.File.ID
	}
	const base = "/api/web/uploads"
	created, err := a.request("POST", base, d, map[string]string{"Idempotency-Key": core.NewID()})
	must(t, err)
	created.check(t, 201)
	session := parse[contract.UploadStatus](t, created)
	if len(data) > 0 {
		part, err := a.request("PUT", base+"/"+session.ID+"/parts/0", strings.NewReader(data), map[string]string{
			"Content-Type": "application/octet-stream", "X-Part-SHA256": fmt.Sprintf("%x", digest),
		})
		must(t, err)
		part.check(t, 200)
	}
	r := a.call(t, "POST", base+"/"+session.ID+"/complete", nil, 200)
	return parse[contract.UploadReceipt](t, r)
}
