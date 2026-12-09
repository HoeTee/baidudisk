package operationsadmin_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	admin "github.com/AtalayaLabs/OxiCloud/internal/operationsadmin"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	pgadmin "github.com/AtalayaLabs/OxiCloud/internal/postgres/operationsadmin"
	"github.com/AtalayaLabs/OxiCloud/internal/server"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const password = "R3O fixture password only"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func poolForTest(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("OXICLOUD_R3O_TEST_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_R3O_TEST_PG for the isolated fixture")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "r3o" || cfg.ConnConfig.TLSConfig != nil ||
		len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected a dedicated r3o database on loopback")
	}
	root, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(root.Close)
	cfg = cfg.Copy()
	cfg.ConnConfig.Database = "r3o_" + strings.ReplaceAll(core.NewID(), "-", "")
	name := pgx.Identifier{cfg.ConnConfig.Database}.Sanitize()
	_, err = root.Exec(t.Context(), "CREATE DATABASE "+name)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, err := root.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		if err != nil {
			t.Error(err)
		}
	})
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(pool.Close)
	t.Logf("isolated PostgreSQL 127.0.0.1:%d/%s", cfg.ConnConfig.Port, cfg.ConnConfig.Database)
	return pool
}

type faultStore struct {
	*objectstore.Local
	deleteFault bool
	failKey     string
}

func (s *faultStore) Delete(ctx context.Context, ref contract.ObjectRef) error {
	err := s.Local.Delete(ctx, ref)
	if s.deleteFault && ref.Key == s.failKey && err == nil {
		s.deleteFault = false
		return errors.New("synthetic lost delete acknowledgement with private-path-marker")
	}
	return err
}

type fixture struct {
	t                       *testing.T
	pool                    *pgxpool.Pool
	core                    core.Store
	store                   pgadmin.Store
	objects                 *faultStore
	jobs                    []admin.Job
	mux                     *http.ServeMux
	status                  http.HandlerFunc
	http                    *httptest.Server
	owner, operator, member string
	paths                   migrations.Paths
	themes                  *admin.Themes
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, pool: poolForTest(t), operator: core.NewID(), member: core.NewID()}
	f.paths = migrations.Paths{Objects: t.TempDir(), Staging: t.TempDir(), Archives: t.TempDir()}
	must(t, migrations.Apply(t.Context(), f.pool, f.paths))
	f.core = core.Store{Pool: f.pool, BrowserIdentity: true}
	hash := core.HashPassword(password, nil)
	owner, err := f.core.Setup(t.Context(), "r3o-owner", "r3o-owner@example.invalid", hash)
	must(t, err)
	f.owner = string(owner.ID)
	f.exec(`INSERT INTO oxi_go.users(id,username,email,password,role) VALUES
	  ($1,'r3o-operator','r3o-operator@example.invalid',$3,'admin'),
	  ($2,'r3o-member','r3o-member@example.invalid',$3,'user')`, f.operator, f.member, hash)
	f.exec(`INSERT INTO oxi_go.user_quota(id) VALUES($1),($2)`, f.operator, f.member)
	local, err := objectstore.New(f.paths.Objects)
	must(t, err)
	t.Cleanup(func() { must(t, local.Close()) })
	f.objects = &faultStore{Local: local}
	f.store = pgadmin.Store{Pool: f.pool, Publish: core.PublishOperationsAdmin}
	f.jobs = append(core.OperationsObjectJobs(objectstore.Backend, f.objects), pgadmin.HistoryCleanup())
	themeRoot := t.TempDir()
	must(t, os.Mkdir(filepath.Join(themeRoot, "witness"), 0o700))
	must(t, os.Mkdir(filepath.Join(themeRoot, "invalid"), 0o700))
	must(t, os.WriteFile(filepath.Join(themeRoot, "witness", "index.css"), []byte(":root { --r3o-witness: rgb(21, 87, 123); }"), 0o600))
	must(t, os.WriteFile(filepath.Join(themeRoot, "invalid", "index.css"), []byte("<html>bad acknowledgment</html>"), 0o600))
	root, err := os.OpenRoot(themeRoot)
	must(t, err)
	t.Cleanup(func() { must(t, root.Close()) })
	f.themes, err = admin.NewThemes([]byte(":root { --r3o-witness: rgb(1, 2, 3); }"), root.FS(), false)
	must(t, err)
	f.mux = http.NewServeMux()
	base, err := webbase.New(f.core, "r3o-fixture", "")
	must(t, err)
	base.SetR3Capabilities(webbase.R3Capabilities{RegistrationEnabled: func(context.Context) (bool, error) { return false, nil }})
	base.Register(f.mux, http.NotFoundHandler())
	f.status = base.OperationsStatus(f.store)
	base.RegisterAdminDashboard(f.mux, core.LifecycleStore{Store: f.core, DisableRegistration: true}, func() int { return 0 })
	admin.HTTP{Authenticate: base.OperationsAdminAccess, Store: f.store, Registry: f.jobs, Settings: f.store, Themes: f.themes,
		Diagnostics: &admin.Diagnostics{
			Notify:  admin.NotifyInfo{MinSeverity: "data_loss", Sinks: []string{"smtp", "webhook"}},
			SMTP:    admin.SMTPInfo{Enabled: true, Host: "smtp.example.invalid", Port: 2525, TLS: "required", From: "sender@example.invalid", UserState: "configured"},
			Webhook: admin.WebhookInfo{Enabled: true, Host: "https://hooks.example.invalid/private-path-marker", Format: "generic"},
			Storage: admin.StorageInfo{CurrentBackend: objectstore.Backend},
			SampleStorage: func(ctx context.Context) (admin.StorageSample, error) {
				return f.core.OperationsStorageSample(ctx, objectstore.Backend)
			},
			TestSMTP: func(_ context.Context, address string) (int, error) {
				if address != "synthetic@example.invalid" {
					return 550, errors.New("private-path-marker")
				}
				return 250, nil
			},
			TestWebhook: func(context.Context) (int, error) { return 204, nil },
		}}.Register(f.mux)
	f.mux.HandleFunc("GET /themes/active.css", f.themes.Stylesheet(f.store))
	f.mux.HandleFunc("GET /health", admin.Liveness)
	return f
}

func (f *fixture) start(handler http.Handler) {
	f.http = httptest.NewServer(handler)
	f.t.Cleanup(f.http.Close)
}

func (f *fixture) exec(sql string, args ...any) {
	f.t.Helper()
	_, err := f.pool.Exec(f.t.Context(), sql, args...)
	must(f.t, err)
}

type session struct {
	f      *fixture
	client *http.Client
	csrf   string
}

func (f *fixture) login(user string) session {
	f.t.Helper()
	jar, err := cookiejar.New(nil)
	must(f.t, err)
	s := session{f: f, client: &http.Client{Jar: jar, Timeout: 7 * time.Second}}
	s.call("POST", "/api/auth/login", map[string]string{"username": "r3o-" + user, "password": password}, 200)
	target, err := url.Parse(f.http.URL)
	must(f.t, err)
	for _, cookie := range jar.Cookies(target) {
		if cookie.Name == "oxicloud_csrf" {
			s.csrf = cookie.Value
		}
	}
	if s.csrf == "" {
		f.t.Fatal("no signed CSRF token")
	}
	return s
}

func (s session) call(method, path string, body any, want int) []byte {
	t := s.f.t
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		must(t, err)
	}
	r, err := http.NewRequestWithContext(t.Context(), method, s.f.http.URL+path, bytes.NewReader(data))
	must(t, err)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", s.f.http.URL)
	r.Header.Set("X-CSRF-Token", s.csrf)
	res, err := s.client.Do(r)
	must(t, err)
	defer res.Body.Close()
	data, err = io.ReadAll(res.Body)
	must(t, err)
	if res.StatusCode != want || bytes.Contains(data, []byte("private-path-marker")) {
		t.Fatalf("%s %s expected %d, got %d %s", method, path, want, res.StatusCode, data)
	}
	t.Logf("%s %s -> %d", method, path, want)
	return data
}

func fromJSON[T any](t *testing.T, data []byte) T {
	t.Helper()
	var result T
	must(t, json.Unmarshal(data, &result))
	return result
}

func (s session) trigger(name string) string {
	r := fromJSON[map[string]any](s.f.t, s.call("POST", "/api/admin/jobs/"+name, nil, 202))
	return r["run_id"].(string)
}

func (f *fixture) advance() {
	f.t.Helper()
	// Each call acquires a new transaction and does not depend on any previous worker.
	s := pgadmin.Store{Pool: f.pool, Publish: core.PublishOperationsAdmin}
	did, err := s.Advance(f.t.Context(), f.jobs)
	must(f.t, err)
	if !did {
		f.t.Fatal("expected one work item")
	}
}

func (f *fixture) advanceInNewProcess() {
	f.t.Helper()
	binary, err := os.Executable()
	must(f.t, err)
	dsn, err := url.Parse(os.Getenv("OXICLOUD_R3O_TEST_PG"))
	must(f.t, err)
	dsn.Path = "/" + f.pool.Config().ConnConfig.Database
	command := exec.CommandContext(f.t.Context(), binary, "-test.run=^TestOperationsRestartChild$", "-test.v")
	command.Env = append(os.Environ(), "OXICLOUD_R3O_CHILD_DB="+dsn.String(), "OXICLOUD_R3O_CHILD_OBJECTS="+f.paths.Objects)
	output, err := command.CombinedOutput()
	f.t.Logf("fresh worker process\n%s", output)
	must(f.t, err)
}

func TestOperationsRestartChild(t *testing.T) {
	dsn, dir := os.Getenv("OXICLOUD_R3O_CHILD_DB"), os.Getenv("OXICLOUD_R3O_CHILD_OBJECTS")
	if dsn == "" || dir == "" {
		t.Skip("child of the isolated restart test")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if cfg.ConnConfig.Host != "127.0.0.1" || !strings.HasPrefix(cfg.ConnConfig.Database, "r3o_") ||
		cfg.ConnConfig.TLSConfig != nil || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected an isolated R3O child database")
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	defer pool.Close()
	var bound string
	must(t, pool.QueryRow(t.Context(), `SELECT objects FROM oxi_go.installation WHERE singleton`).Scan(&bound))
	if bound != dir {
		t.Fatal("child object directory differs from the catalog binding")
	}
	objects, err := objectstore.New(dir)
	must(t, err)
	defer objects.Close()
	store := pgadmin.Store{Pool: pool, Publish: core.PublishOperationsAdmin}
	did, err := store.Advance(t.Context(), core.OperationsObjectJobs(objectstore.Backend, objects))
	must(t, err)
	if !did {
		t.Fatal("the new process did not claim the staged job")
	}
}

func (f *fixture) addObject(key string, body string, onDisk bool) contract.ObjectRef {
	f.t.Helper()
	ref := contract.ObjectRef{Backend: objectstore.Backend, Key: key}
	spec := contract.ObjectSpec{Ref: ref, SizeBytes: int64(len(body)), SHA256: sha256.Sum256([]byte(body))}
	f.exec(`INSERT INTO oxi_go.objects(backend,key,size,sha256) VALUES($1,$2,$3,$4)`, ref.Backend, key, spec.SizeBytes, spec.SHA256[:])
	if onDisk {
		must(f.t, f.objects.Put(f.t.Context(), spec, strings.NewReader(body)))
	}
	return ref
}

func TestRecoverableJobsPostgresHTTP(t *testing.T) {
	f := newFixture(t)
	f.start(f.mux)
	owner, operator, member := f.login("owner"), f.login("operator"), f.login("member")
	member.call("GET", "/api/admin/jobs", nil, 403)
	member.call("POST", "/api/admin/jobs/dedup_gc/trigger", nil, 403)
	bad := owner
	bad.csrf = strings.Repeat("0", 64)
	bad.call("POST", "/api/admin/jobs/dedup_gc/trigger", nil, 403)
	var userScopes []string
	must(t, f.pool.QueryRow(t.Context(), `UPDATE oxi_go.sessions SET scopes=array_remove(scopes,'admin:rw') || ARRAY['admin:ro']
		WHERE user_id=$1 RETURNING scopes`, f.operator).Scan(&userScopes))
	operator.call("GET", "/api/admin/jobs", nil, 200)
	operator.call("POST", "/api/admin/jobs/dedup_gc/trigger", nil, 403)
	f.exec(`UPDATE oxi_go.sessions SET scopes=array_remove(scopes,'admin:ro') || ARRAY['admin:rw'] WHERE user_id=$1`, f.operator)
	owner.call("POST", "/api/admin/jobs/runs/purge", nil, 404)
	owner.call("POST", "/api/admin/jobs/blobs_consistency/trigger?repair=true", nil, 400)
	owner.call("GET", "/api/admin/dashboard", nil, 200)
	owner.call("GET", "/api/admin/jobs", nil, 200)

	old := f.addObject("10000000-0000-4000-8000-000000000001", "old orphan", true)
	fault := f.addObject("10000000-0000-4000-8000-000000000002", "fault orphan", true)
	current := f.addObject(core.NewID(), "current", true)
	historical := f.addObject(core.NewID(), "retained", true)
	missing := f.addObject(core.NewID(), "missing", false)
	editor := f.addObject(core.NewID(), "editor", true)
	upload := f.addObject(core.NewID(), "upload", true)
	archive := f.addObject(core.NewID(), "archive", true)
	f.exec(`ALTER TABLE oxi_go.object_pins DROP CONSTRAINT object_pins_kind_check;
	 ALTER TABLE oxi_go.object_pins ADD CHECK (kind IN ('archive','upload','original','editor'))`)
	f.exec(`INSERT INTO oxi_go.object_pins(kind,holder,backend,object_key) VALUES
	 ('editor',gen_random_uuid(),$1,$2),('upload',gen_random_uuid(),$1,$3),('archive',gen_random_uuid(),$1,$4)`, editor.Backend, editor.Key, upload.Key, archive.Key)
	f.exec(`INSERT INTO oxi_go.objects(backend,key,size,sha256) VALUES('other-owner',gen_random_uuid(),0,decode(repeat('00',32),'hex'))`)
	must(t, os.WriteFile(filepath.Join(f.paths.Objects, "unregistered"), []byte("leave untouched"), 0o600))
	var drive, root string
	must(t, f.pool.QueryRow(t.Context(), `SELECT id,root_id FROM oxi_go.drives WHERE default_for=$1`, f.owner).Scan(&drive, &root))
	file, missingFile, head, history, missingHead := core.NewID(), core.NewID(), core.NewID(), core.NewID(), core.NewID()
	must(t, pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id,current_version)
		  VALUES($1,$3,$4,'file','current',$5,$6),($2,$3,$4,'file','missing',$5,$7)`, file, missingFile, drive, root, f.owner, head, missingHead); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `INSERT INTO oxi_go.versions(id,file_id,backend,object_key,mime) VALUES
		 ($1,$4,$6,$7,'text/plain'),($2,$4,$6,$8,'text/plain'),($3,$5,$6,$9,'text/plain')`, head, history, missingHead, file, missingFile, current.Backend, current.Key, historical.Key, missing.Key)
		return err
	}))
	f.exec(`UPDATE oxi_go.user_quota SET used=14 WHERE id=$1`, f.owner)
	f.exec(`UPDATE oxi_go.drive_quota SET used=14 WHERE id=$1`, drive)
	before := f.objectCounts(drive)
	sample := fromJSON[admin.StorageInfo](t, owner.call("GET", "/api/admin/settings/storage", nil, 200))
	if sample.StorageSample == nil || sample.TotalBlobs != 3 || sample.TotalBytes != 22 {
		t.Fatal(sample.StorageSample)
	}

	job := "/api/admin/jobs/dedup_gc"
	id := owner.trigger("dedup_gc/trigger")
	owner.call("POST", job+"/trigger", nil, 409)
	// Both admins see one deployment-wide collector. Consistency and
	// history still use operator ownership below.
	operator.call("GET", job+"/runs/"+id, nil, 200)
	operator.call("GET", job+"/runs/"+id+"/findings", nil, 200)
	operator.call("POST", job+"/trigger", nil, 409)
	if rows := fromJSON[[]admin.Run](t, operator.call("GET", job+"/runs", nil, 200)); len(rows) != 1 || rows[0].ID != id {
		t.Fatal(rows)
	}
	f.advance()
	f.advance()
	first := fromJSON[admin.Run](t, owner.call("GET", job+"/runs/"+id, nil, 200))
	if first.Stats.Scanned != 1 || first.CursorHex == "" {
		t.Fatal(first)
	}
	f.advance()
	staged := fromJSON[admin.Run](t, owner.call("GET", job+"/runs/"+id, nil, 200))
	if staged.StagedAt == nil || !staged.Progress.After(first.Progress) {
		t.Fatal(staged)
	}
	f.objects.failKey, f.objects.deleteFault = fault.Key, true
	f.advance()
	failed := fromJSON[admin.Run](t, owner.call("GET", job+"/runs/"+id, nil, 200))
	if failed.State != admin.Paused || failed.ErrorReason != "backend_unavailable" || failed.Stats.Failures != 1 ||
		failed.CursorHex != first.CursorHex || !failed.Progress.Equal(staged.Progress) {
		t.Fatal(failed)
	}
	var deleted bool
	must(t, f.pool.QueryRow(t.Context(), `SELECT deleting FROM oxi_go.objects WHERE backend=$1 AND key=$2`, fault.Backend, fault.Key).Scan(&deleted))
	if !deleted {
		t.Fatal("lost durable deletion stage")
	}
	if id != owner.trigger("dedup_gc/trigger") {
		t.Fatal("retry started a new run")
	}
	f.advanceInNewProcess()
	owner.call("POST", job+"/pause", nil, 200)
	if id != owner.trigger("dedup_gc/trigger") {
		t.Fatal("manual pause lost run")
	}
	f.advance()
	final := fromJSON[admin.Run](t, owner.call("GET", job+"/runs/"+id, nil, 200))
	if final.State != admin.Completed || final.Stats.Scanned != 2 || final.StagedAt != nil {
		t.Fatal(final)
	}
	for _, ref := range []contract.ObjectRef{old, fault} {
		_, err := f.objects.Open(t.Context(), ref)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	for _, ref := range []contract.ObjectRef{current, historical, editor, upload, archive} {
		r, err := f.objects.Open(t.Context(), ref)
		must(t, err)
		must(t, r.Close())
	}
	after := f.objectCounts(drive)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("changed reachability or quota: %v -> %v", before, after)
	}
	if _, err := os.Stat(filepath.Join(f.paths.Objects, "unregistered")); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO oxi_go.objects(backend,key,size,sha256)
	  SELECT $1,gen_random_uuid(),0,decode(repeat('00',32),'hex') FROM generate_series(1,80)`, objectstore.Backend)
	pressureID := owner.trigger("dedup_gc/trigger")
	for range 160 {
		f.advance()
	}
	pressure := fromJSON[admin.Run](t, owner.call("GET", job+"/runs/"+pressureID, nil, 200))
	if pressure.State != admin.Running || pressure.Stats.Scanned != 80 || pressure.CursorHex == "" {
		t.Fatal(pressure)
	}
	f.advance()
	repeatID := owner.trigger("dedup_gc/trigger")
	f.advance()
	repeat := fromJSON[admin.Run](t, owner.call("GET", job+"/runs/"+repeatID, nil, 200))
	if repeat.State != admin.Completed || repeat.Stats.Scanned != 0 {
		t.Fatal(repeat)
	}
	t.Log("80 registry deletions at 160 bounded stages with visible progress, then zero on repeat")

	checkJob := "/api/admin/jobs/blobs_consistency"
	check := owner.trigger("blobs_consistency/trigger?deep=true")
	for range 4 {
		f.advance()
	}
	findings := fromJSON[[]admin.Finding](t, owner.call("GET", checkJob+"/runs/"+check+"/findings", nil, 200))
	if len(findings) != 1 || findings[0].Kind != "missing_blob" || findings[0].ResourceID != missing.Key {
		t.Fatal(findings)
	}
	if after := f.objectCounts(drive); !reflect.DeepEqual(before, after) {
		t.Fatal(after)
	}
	if _, err := f.objects.Open(t.Context(), missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("consistency altered missing file", err)
	}
	abandoned := owner.trigger("blobs_consistency/trigger")
	owner.call("POST", checkJob+"/cancel", nil, 200)
	f.exec(`UPDATE oxi_go.operator_runs SET finished_at=clock_timestamp()-interval '40 days' WHERE id=$1`, abandoned)
	operatorHistory := operator.trigger("blobs_consistency/trigger")
	operator.call("POST", checkJob+"/cancel", nil, 200)
	f.exec(`UPDATE oxi_go.operator_runs SET finished_at=clock_timestamp()-interval '40 days' WHERE id=$1`, operatorHistory)
	owner.call("POST", "/api/admin/jobs/job_runs_cleanup/trigger?retention_days=0", nil, 400)
	owner.trigger("job_runs_cleanup/trigger?retention_days=30")
	f.advance()
	f.advance()
	owner.call("GET", checkJob+"/runs/"+abandoned, nil, 404)
	operator.call("GET", checkJob+"/runs/"+operatorHistory, nil, 200)
	f.exec(`UPDATE oxi_go.users SET role='user' WHERE id=$1`, f.operator)
	operator.call("GET", "/api/admin/jobs", nil, 403)
}

func (f *fixture) objectCounts(drive string) (result [6]int) {
	f.t.Helper()
	must(f.t, f.pool.QueryRow(f.t.Context(), `SELECT (SELECT count(*) FROM oxi_go.versions),
	 (SELECT count(*) FROM oxi_go.object_pins),(SELECT used FROM oxi_go.user_quota WHERE id=$1),
	 (SELECT used FROM oxi_go.drive_quota WHERE id=$2),
	 (SELECT count(*) FROM oxi_go.objects WHERE backend='other-owner'),(SELECT count(*) FROM oxi_go.nodes WHERE kind='file')`,
		f.owner, drive).Scan(&result[0], &result[1], &result[2], &result[3], &result[4], &result[5]))
	return
}

func TestOperatorSettingsPostgresHTTP(t *testing.T) {
	f := newFixture(t)
	f.start(f.mux)
	owner, member := f.login("owner"), f.login("member")
	member.call("GET", "/health", nil, 200)
	banners := "/api/admin/banners"
	member.call("GET", banners, nil, 403)
	member.call("POST", banners, admin.BannerInput{Severity: "warning", Body: map[string]string{"en": "Synthetic"}}, 403)
	created := fromJSON[admin.Banner](t, owner.call("POST", banners, admin.BannerInput{Severity: "warning", Body: map[string]string{"en": "Synthetic"}}, 201))
	snapshot, err := admin.BannerStatus(t.Context(), f.store)
	must(t, err)
	if len(snapshot.Banners) != 1 || snapshot.Banners[0].ID != created.ID || snapshot.Banners[0].CreatedBy != "" {
		t.Fatal(snapshot)
	}
	future := time.Now().Add(time.Hour)
	owner.call("PUT", banners+"/"+created.ID, admin.BannerInput{Severity: "notification", Body: map[string]string{"en": "Scheduled"}, StartsAt: &future}, 200)
	scheduled, err := admin.BannerStatus(t.Context(), f.store)
	must(t, err)
	if len(scheduled.Banners) != 0 || scheduled.BannersVersion == snapshot.BannersVersion {
		t.Fatal(scheduled)
	}
	owner.call("DELETE", banners+"/"+created.ID, nil, 204)
	owner.call("GET", "/api/admin/notify/info", nil, 200)
	owner.call("GET", "/api/admin/smtp/info", nil, 200)
	owner.call("POST", "/api/admin/smtp/test", map[string]string{"to": "synthetic@example.invalid"}, 200)
	owner.call("POST", "/api/admin/smtp/test", map[string]string{"to": "failure@example.invalid"}, 200)
	owner.call("POST", "/api/admin/webhook/test", nil, 200)
	owner.call("GET", "/api/admin/settings/storage", nil, 200)
	appearance := "/api/admin/settings/appearance"
	f.exec(`INSERT INTO oxi_go.operator_appearance(theme_id) VALUES('missing-at-startup')`)
	a := fromJSON[admin.Appearance](t, owner.call("GET", appearance, nil, 200))
	if a.Warning != "selected_theme_unavailable" || a.Active != "default" || len(a.Diagnostics) != 1 {
		t.Fatal(a)
	}
	member.call("PUT", appearance, map[string]string{"theme_id": "witness"}, 403)
	owner.call("PUT", appearance, map[string]string{"theme_id": "witness"}, 200)
	res, err := http.Get(f.http.URL + "/themes/active.css")
	must(t, err)
	css, err := io.ReadAll(res.Body)
	must(t, err)
	must(t, res.Body.Close())
	if res.Header.Get("Content-Type") != "text/css; charset=utf-8" || res.Header.Get("X-Content-Type-Options") != "nosniff" ||
		!bytes.Contains(css, []byte("rgb(21, 87, 123)")) {
		t.Fatal(res.Header, string(css))
	}
	req, err := http.NewRequestWithContext(t.Context(), "HEAD", f.http.URL+"/themes/active.css", nil)
	must(t, err)
	req.Header.Set("If-None-Match", res.Header.Get("ETag"))
	cached, err := http.DefaultClient.Do(req)
	must(t, err)
	must(t, cached.Body.Close())
	if cached.StatusCode != http.StatusNotModified || res.Header.Get("ETag") == "" {
		t.Fatal(cached.Status)
	}
	owner.call("POST", appearance+"/reload", nil, 200)

	// Forced default is a runtime recovery flag. It must keep the saved theme.
	forced, err := admin.NewThemes([]byte(":root { --forced: 1; }"), nil, true)
	must(t, err)
	var selected string
	must(t, f.pool.QueryRow(t.Context(), `SELECT theme_id FROM oxi_go.operator_appearance`).Scan(&selected))
	if selected != "witness" {
		t.Fatal(selected)
	}
	one := httptest.NewRecorder()
	forced.Stylesheet(f.store)(one, httptest.NewRequest("GET", "/themes/active.css", nil))
	if one.Code != 200 || !strings.Contains(one.Body.String(), "--forced") {
		t.Fatal(one.Code, one.Body.String())
	}
	if _, err := admin.NewThemes([]byte("<html>bad startup config</html>"), nil, false); err == nil {
		t.Fatal("accepted an invalid deployment stylesheet as a built-in default")
	}
}

func TestInactiveRegistryAndCommitOrderedHint(t *testing.T) {
	f := newFixture(t)
	f.start(f.mux)
	owner := f.login("owner")
	disabled := http.NewServeMux()
	admin.HTTP{}.Register(disabled)
	w := httptest.NewRecorder()
	disabled.ServeHTTP(w, httptest.NewRequest("GET", "/api/admin/jobs", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
	acquired, err := f.pool.Acquire(t.Context())
	must(t, err)
	defer acquired.Release()
	_, err = acquired.Exec(t.Context(), "LISTEN oxi_go_realtime")
	must(t, err)
	runID := owner.trigger("job_runs_cleanup/trigger")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	event, err := acquired.Conn().WaitForNotification(ctx)
	must(t, err)
	if event.Payload != "job:job_runs_cleanup" {
		t.Fatal(event.Payload)
	}
	advance, err := f.store.Advance(t.Context(), nil)
	must(t, err)
	if advance {
		t.Fatal("disabled worker claimed a run")
	}
	f.advance()
	data := owner.call("GET", "/api/admin/jobs/job_runs_cleanup/runs/"+runID, nil, 200)
	if r := fromJSON[admin.Run](t, data); r.State != admin.Completed {
		t.Fatal(r)
	}
}

func TestStockBrowserThroughProxy(t *testing.T) {
	script, dist := os.Getenv("OXICLOUD_R3O_BROWSER"), os.Getenv("OXICLOUD_R3O_SPA")
	if script == "" || dist == "" {
		t.Skip("set OXICLOUD_R3O_BROWSER and OXICLOUD_R3O_SPA for the stock browser witness")
	}
	f := newFixture(t)
	spa, err := server.OpenSPA(dist)
	must(t, err)
	t.Cleanup(func() { must(t, spa.Close()) })
	f.mux.Handle("/", spa)
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/api/status" {
			f.status(w, r)
			return
		}
		if r.URL.Path != "/api/config" {
			f.mux.ServeHTTP(w, r)
			return
		}
		record := httptest.NewRecorder()
		f.mux.ServeHTTP(record, r)
		var cfg struct {
			Features map[string]any
		}
		raw := map[string]json.RawMessage{}
		if err := json.Unmarshal(record.Body.Bytes(), &cfg); err != nil || cfg.Features == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err := json.Unmarshal(record.Body.Bytes(), &raw); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// Exercise the stock UI while the integrator owns the release feature gates.
		if r.Header.Get("X-R3O-Stock-Controls") == "enabled" {
			delete(cfg.Features, "web_transfers")
		}
		raw["features"], _ = json.Marshal(cfg.Features)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(raw)
	}))
	t.Cleanup(runtime.Close)
	proxyURL, err := url.Parse(runtime.URL)
	must(t, err)
	f.start(httputil.NewSingleHostReverseProxy(proxyURL))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.store.RunWorker(ctx, f.jobs)
	}()
	defer func() {
		cancel()
		<-done
	}()
	command := exec.CommandContext(ctx, "node", script, f.http.URL)
	out, err := command.CombinedOutput()
	t.Logf("stock browser on loopback through reverse proxy %s\n%s", f.http.URL, out)
	must(t, err)
}
