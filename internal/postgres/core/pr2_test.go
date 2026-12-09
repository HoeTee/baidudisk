package core_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const pr2Password = "pr2-fixture-password"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func decode[T any](t *testing.T, data []byte) (value T) {
	t.Helper()
	must(t, json.Unmarshal(data, &value))
	return
}

// auditLog collects the structured log so a refusal can be pinned to the
// audit line an operator would grep for.
type auditLog struct {
	sync.Mutex
	lines []string
}

func (a *auditLog) Write(p []byte) (int, error) {
	a.Lock()
	defer a.Unlock()
	a.lines = append(a.lines, string(p))
	return len(p), nil
}

func (a *auditLog) contains(parts ...string) bool {
	a.Lock()
	defer a.Unlock()
	return slices.ContainsFunc(a.lines, func(line string) bool {
		return !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(line, part) })
	})
}

// errors returns the server-side error lines logged so far.
func (a *auditLog) errors() []string {
	a.Lock()
	defer a.Unlock()
	var out []string
	for _, line := range a.lines {
		if strings.Contains(line, `"level":"ERROR"`) {
			out = append(out, line)
		}
	}
	return out
}

type pr2 struct {
	t     *testing.T
	pool  *pgxpool.Pool
	url   string
	audit *auditLog
}

// pr2Start builds the production team surface over a fully migrated, fresh
// database: browser identity, public sharing and the real recorder.
func pr2Start(t *testing.T, tracers ...pgx.QueryTracer) pr2 {
	t.Helper()
	dsn := os.Getenv("OXICLOUD_PR2_TEST_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_PR2_TEST_PG to the isolated loopback maintenance database")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "postgres" {
		t.Fatal("expected the isolated loopback maintenance database")
	}
	admin, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(admin.Close)
	name := "pr2_" + strings.ReplaceAll(core.NewID(), "-", "")
	quoted := pgx.Identifier{name}.Sanitize()
	_, err = admin.Exec(t.Context(), "CREATE DATABASE "+quoted)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := admin.Exec(ctx, "DROP DATABASE "+quoted+" WITH (FORCE)")
		must(t, err)
	})
	cfg.ConnConfig.Database = name
	if len(tracers) > 0 {
		cfg.ConnConfig.Tracer = tracers[0]
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(pool.Close)
	root := t.TempDir()
	paths := migrations.Paths{Objects: filepath.Join(root, "objects"), Staging: filepath.Join(root, "staging"), Archives: filepath.Join(root, "archives")}
	for _, directory := range []string{paths.Objects, paths.Staging, paths.Archives} {
		must(t, os.Mkdir(directory, 0700))
	}
	must(t, migrations.Apply(t.Context(), pool, paths))
	must(t, migrations.Ready(t.Context(), pool, paths))
	store := core.Store{Pool: pool, BrowserIdentity: true, LibraryMarks: true, PublicSharing: true}
	base, err := webbase.New(store, "pr2-fixture", "")
	must(t, err)
	mux := http.NewServeMux()
	base.Register(mux, http.NotFoundHandler())
	team.Register(mux, core.TeamStore{Store: store, Record: core.RecordTeamOperation}, base.AuthenticateUpload)
	links, err := sharing.NewBrowser(store.Sharing().Links, sha256.Sum256([]byte("pr2 fixture ring")), false)
	must(t, err)
	links.RegisterOwner(mux, base.AuthenticateDownload)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	var audit auditLog
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&audit, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	t.Logf("PostgreSQL %s:%d/%s, HTTP %s", cfg.ConnConfig.Host, cfg.ConnConfig.Port, name, server.URL)
	return pr2{t: t, pool: pool, url: server.URL, audit: &audit}
}

func (f pr2) exec(query string, args ...any) {
	f.t.Helper()
	_, err := f.pool.Exec(f.t.Context(), query, args...)
	must(f.t, err)
}

func (f pr2) one(query string, args ...any) string {
	f.t.Helper()
	var value string
	must(f.t, f.pool.QueryRow(f.t.Context(), query, args...).Scan(&value))
	return value
}

func (f pr2) count(query string, args ...any) int {
	f.t.Helper()
	var value int
	must(f.t, f.pool.QueryRow(f.t.Context(), query, args...).Scan(&value))
	return value
}

// user seeds an internal user with no drive of their own.
func (f pr2) user(name string) string {
	f.t.Helper()
	id := core.NewID()
	f.exec(`INSERT INTO oxi_go.users(id,username,email,password,role) VALUES($1,$2,$3,$4,'user')`,
		id, name, name+"@example.invalid", core.HashPassword(pr2Password, nil))
	f.exec(`INSERT INTO oxi_go.user_quota(id) VALUES($1)`, id)
	return id
}

func (f pr2) folder(parent, drive, name, owner string) string {
	f.t.Helper()
	id := core.NewID()
	f.exec(`INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id) VALUES($1,$2,$3,'folder',$4,$5)`, id, drive, parent, name, owner)
	return id
}

func (f pr2) file(parent, drive, name, mime, owner string) string {
	f.t.Helper()
	version, key, id := core.NewID(), core.NewID(), core.NewID()
	digest := sha256.Sum256([]byte(name))
	f.exec(`INSERT INTO oxi_go.objects(backend,key,size,sha256) VALUES($1,$2,1,$3)`, objectstore.Backend, key, digest[:])
	// A file's version FK is deferred, so the node and its version share a transaction.
	must(f.t, pgx.BeginFunc(f.t.Context(), f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(f.t.Context(), `INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id,current_version) VALUES($1,$2,$3,'file',$4,$5,$6)`, id, drive, parent, name, owner, version); err != nil {
			return err
		}
		_, err := tx.Exec(f.t.Context(), `INSERT INTO oxi_go.versions(id,file_id,backend,object_key,mime) VALUES($1,$2,$3,$4,$5)`, version, id, objectstore.Backend, key, mime)
		return err
	}))
	return id
}

// trash moves a node in or out of the trash with the provenance the schema
// requires of a trashed row.
func (f pr2) trash(node string, trashed bool) {
	f.t.Helper()
	f.exec(`UPDATE oxi_go.nodes SET trashed=$2,trashed_at=CASE WHEN $2 THEN statement_timestamp() END,
	  trashed_by=CASE WHEN $2 THEN $3::uuid END WHERE id=$1`, node, trashed, f.one(`SELECT owner_id FROM oxi_go.nodes WHERE id=$1`, node))
}

func (f pr2) grant(node, kind, subject string, level int, by string, expires *time.Time) string {
	f.t.Helper()
	id := core.NewID()
	f.exec(`INSERT INTO oxi_go.grants(id,node_id,`+kind+`_id,level,expires_at,granted_by) VALUES($1,$2,$3,$4,$5,$6)`, id, node, subject, level, expires, by)
	return id
}

// drive seeds a shared drive whose owner holds a permanent owner grant.
func (f pr2) drive(name, owner string) (id, root string) {
	f.t.Helper()
	id, root = core.NewID(), core.NewID()
	must(f.t, pgx.BeginFunc(f.t.Context(), f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(f.t.Context(), `INSERT INTO oxi_go.drives(id,root_id,name,kind) VALUES($1,$2,$3,'shared')`, id, root, name); err != nil {
			return err
		}
		if _, err := tx.Exec(f.t.Context(), `INSERT INTO oxi_go.nodes(id,drive_id,kind,name,owner_id) VALUES($1,$2,'folder',$3,$4)`, root, id, name, owner); err != nil {
			return err
		}
		_, err := tx.Exec(f.t.Context(), `INSERT INTO oxi_go.drive_quota(id) VALUES($1)`, id)
		return err
	}))
	f.grant(root, "user", owner, 3, owner, nil)
	return id, root
}

type pr2Client struct {
	t      *testing.T
	id     string
	url    string
	http   *http.Client
	csrf   string
	failns func() []string
}

// failures returns the server-side error lines logged so far, which name the
// statement a 503 died on.
func (c pr2Client) failures() []string {
	if c.failns == nil {
		return nil
	}
	return c.failns()
}

func (f pr2) login(name string) pr2Client {
	f.t.Helper()
	jar, err := cookiejar.New(nil)
	must(f.t, err)
	c := pr2Client{t: f.t, url: f.url, http: &http.Client{Jar: jar, Timeout: 15 * time.Second}, failns: f.audit.errors}
	c.call(http.MethodPost, "/api/auth/login", map[string]string{"username": name, "password": pr2Password}, http.StatusOK, "")
	origin, err := url.Parse(f.url)
	must(f.t, err)
	for _, cookie := range jar.Cookies(origin) {
		if cookie.Name == "oxicloud_csrf" {
			c.csrf = cookie.Value
		}
	}
	if c.csrf == "" {
		f.t.Fatal("login did not establish a CSRF cookie")
	}
	return c
}

// setup creates the first account, which is the server owner, and signs in.
func (f pr2) setup(name string) pr2Client {
	f.t.Helper()
	anonymous := pr2Client{t: f.t, url: f.url, http: &http.Client{Timeout: 15 * time.Second}}
	id := decode[struct{ ID string }](f.t, anonymous.call(http.MethodPost, "/api/setup",
		map[string]string{"username": name, "email": name + "@example.invalid", "password": pr2Password}, http.StatusCreated, "")).ID
	client := f.login(name)
	client.id = id
	return client
}

func (c pr2Client) request(method, path string, body any) (int, []byte) {
	c.t.Helper()
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		must(c.t, err)
		input = bytes.NewReader(data)
	}
	r, err := http.NewRequestWithContext(c.t.Context(), method, c.url+path, input)
	must(c.t, err)
	r.Header.Set("Origin", c.url)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if c.csrf != "" {
		r.Header.Set("X-CSRF-Token", c.csrf)
	}
	res, err := c.http.Do(r)
	must(c.t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	must(c.t, err)
	c.t.Logf("%s %s => %d %s", method, path, res.StatusCode, bytes.TrimSpace(data))
	return res.StatusCode, data
}

func (c pr2Client) call(method, path string, body any, want int, contains string) []byte {
	c.t.Helper()
	status, data := c.request(method, path, body)
	if status != want || !bytes.Contains(bytes.ReplaceAll(data, []byte(" "), nil), []byte(contains)) {
		for _, line := range c.failures() {
			c.t.Logf("server error: %s", line)
		}
		c.t.Fatalf("%s %s = %d %s; want %d and %q", method, path, status, data, want, contains)
	}
	return data
}

func names[T any](items []T, name func(T) string) string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = name(item)
	}
	return strings.Join(out, ",")
}

type incomingItem struct {
	ResourceType string         `json:"resource_type"`
	Resource     map[string]any `json:"resource"`
	GrantedAt    time.Time      `json:"granted_at"`
	GrantedBy    string         `json:"granted_by"`
	Permissions  []string       `json:"permissions"`
}

type outgoingGrant struct {
	GrantID        string     `json:"grant_id"`
	SubjectType    string     `json:"subject_type"`
	SubjectID      string     `json:"subject_id"`
	SubjectDisplay string     `json:"subject_display"`
	Role           string     `json:"role"`
	GrantedAt      time.Time  `json:"granted_at"`
	ExpiresAt      *time.Time `json:"expires_at"`
	HasPassword    bool       `json:"has_password"`
	IsExternal     bool       `json:"is_external"`
}

type outgoingItem struct {
	ResourceType  string          `json:"resource_type"`
	Resource      map[string]any  `json:"resource"`
	FirstSharedAt time.Time       `json:"first_shared_at"`
	Grants        []outgoingGrant `json:"grants"`
}

type incomingPage struct {
	Items []incomingItem `json:"items"`
	Next  *string        `json:"next_cursor"`
}

type outgoingPage struct {
	Items []outgoingItem `json:"items"`
	Next  *string        `json:"next_cursor"`
}

func incoming(c pr2Client, query string) incomingPage {
	c.t.Helper()
	return decode[incomingPage](c.t, c.call(http.MethodGet, "/api/grants/incoming/resources"+query, nil, http.StatusOK, ""))
}

func outgoing(c pr2Client, query string) outgoingPage {
	c.t.Helper()
	return decode[outgoingPage](c.t, c.call(http.MethodGet, "/api/grants/outgoing/resources"+query, nil, http.StatusOK, ""))
}

func incomingNames(page incomingPage) string {
	return names(page.Items, func(item incomingItem) string { return item.Resource["name"].(string) })
}

func outgoingNames(page outgoingPage) string {
	return names(page.Items, func(item outgoingItem) string { return item.Resource["name"].(string) })
}

// TestGrantListings pins the two cursor-paged grant listings the SPA reads:
// what was shared with the caller and what the caller shared. Every
// filtered-out resource must stay out of a page without consuming a slot.
func TestGrantListings(t *testing.T) {
	f := pr2Start(t)
	owner := f.setup("pr2-owner")
	memberID, otherID := f.user("pr2-member"), f.user("pr2-other")
	member, other := f.login("pr2-member"), f.login("pr2-other")
	drive, root := f.drive("Project", owner.id)
	alpha := f.folder(root, drive, "Alpha", owner.id)
	beta := f.folder(root, drive, "Beta", owner.id)
	notes := f.file(alpha, drive, "notes.txt", "text/plain", owner.id)
	photo := f.file(beta, drive, "photo.png", "image/png", owner.id)
	group := decode[struct{ ID string }](t, owner.call(http.MethodPost, "/api/groups", map[string]string{"name": "Reviewers"}, http.StatusCreated, "")).ID
	other.call(http.MethodPost, "/api/groups/"+group+"/members", map[string]string{"user_id": memberID}, http.StatusForbidden, `"forbidden"`)
	owner.call(http.MethodPost, "/api/groups/"+group+"/members", map[string]string{"user_id": memberID}, http.StatusCreated, "")
	expiry := time.Now().Add(48 * time.Hour)
	alphaGrant := f.grant(alpha, "user", memberID, 1, owner.id, nil)
	photoGrant := f.grant(photo, "user", memberID, 2, owner.id, nil)
	driveGrant := f.grant(root, "group", group, 1, owner.id, nil)
	otherGrant := f.grant(beta, "user", otherID, 1, owner.id, &expiry)
	public := decode[sharing.Link](t, owner.call(http.MethodPost, "/api/shares",
		map[string]string{"item_id": notes, "item_type": "file"}, http.StatusCreated, "")).ID
	protected := decode[sharing.Link](t, owner.call(http.MethodPost, "/api/shares",
		map[string]string{"item_id": alpha, "item_type": "folder", "password": "link-secret"}, http.StatusCreated, "")).ID

	// Shared with me: every live grant to the caller, directly or through a
	// group, newest first. The caller's own default drive is not a share.
	page := incoming(member, "")
	if items := page.Items; len(items) != 3 || page.Next != nil ||
		items[0].Resource["name"] != "Project" || items[1].Resource["name"] != "photo.png" || items[2].Resource["name"] != "Alpha" {
		t.Fatalf("incoming = %+v", items)
	} else if items[0].ResourceType != "drive" || items[0].GrantedBy != owner.id || strings.Join(items[0].Permissions, ",") != "read" ||
		items[1].ResourceType != "file" || items[1].Resource["id"] != photo || strings.Join(items[1].Permissions, ",") != "comment,create,read,update" ||
		items[2].ResourceType != "folder" || !items[2].GrantedAt.Before(items[1].GrantedAt) {
		t.Fatalf("incoming shapes = %+v", items)
	}
	if page = incoming(member, "?resource_types=file,folder"); len(page.Items) != 2 || incomingNames(page) != "photo.png,Alpha" {
		t.Fatalf("typed incoming = %+v", page.Items)
	}
	if page = incoming(member, "?resource_types=file"); incomingNames(page) != "photo.png" {
		t.Fatalf("file incoming = %+v", page.Items)
	}
	for query, want := range map[string]string{
		"?order_by=name": "Alpha,photo.png,Project", "?order_by=name&reverse=true": "Project,photo.png,Alpha",
		"?order_by=type": "Alpha,Project,photo.png", "?order_by=granted_by&reverse=true": "Alpha,photo.png,Project",
		"?order_by=granted_by": "Project,photo.png,Alpha",
	} {
		if page = incoming(member, query); incomingNames(page) != want {
			t.Fatalf("incoming %s = %s, want %s", query, incomingNames(page), want)
		}
	}
	// An owner's own grant on a drive root reads as a drive; the file and
	// folder view filters that type out.
	if page = incoming(owner, "?resource_types=drive"); len(page.Items) != 1 || page.Items[0].Resource["name"] != "Project" {
		t.Fatalf("owner incoming = %+v", page.Items)
	}
	if page = incoming(owner, "?resource_types=file,folder"); len(page.Items) != 0 {
		t.Fatalf("the owner's own default drive is listed as a share: %+v", page.Items)
	}
	if page = incoming(other, "?resource_types=file,folder"); incomingNames(page) != "Beta" {
		t.Fatalf("other incoming = %+v", page.Items)
	}
	for query, want := range map[string]string{
		"?order_by=role": `"invalid_order_by"`, "?reverse=1": `"invalid_request"`, "?limit=abc": `"invalid_request"`, "?limit=-5": `"invalid_request"`,
	} {
		other.call(http.MethodGet, "/api/grants/incoming/resources"+query, nil, http.StatusBadRequest, want)
	}
	other.call(http.MethodGet, "/api/grants/incoming/resources?limit=1000", nil, http.StatusOK, "")

	// A keyset cursor pages without repeats or gaps, and is refused under
	// another sort instead of being replayed against it.
	var walked []string
	query := "?order_by=name&limit=1"
	for range 5 {
		page = incoming(member, query)
		walked = append(walked, incomingNames(page))
		if page.Next == nil {
			break
		}
		query = "?order_by=name&limit=1&cursor=" + *page.Next
	}
	if strings.Join(walked, ",") != "Alpha,photo.png,Project" {
		t.Fatalf("paged incoming = %v", walked)
	}
	if page = incoming(member, "?order_by=name&limit=1"); page.Next == nil {
		t.Fatal("a partial page carried no cursor")
	}
	member.call(http.MethodGet, "/api/grants/incoming/resources?order_by=type&cursor="+*page.Next, nil, http.StatusBadRequest, `"invalid_request"`)
	member.call(http.MethodGet, "/api/grants/incoming/resources?order_by=name&reverse=true&cursor="+*page.Next, nil, http.StatusBadRequest, `"invalid_request"`)
	member.call(http.MethodGet, "/api/grants/incoming/resources?cursor=not-a-cursor", nil, http.StatusBadRequest, `"invalid_request"`)

	// My shares: one item per resource with every live subject on it, in the
	// dialog's subject order, public links included as token subjects.
	out := outgoing(owner, "")
	if items := out.Items; len(items) != 5 || out.Next != nil {
		t.Fatalf("outgoing = %+v", items)
	} else if item := items[0]; item.Resource["name"] != "notes.txt" || item.ResourceType != "file" || item.Resource["is_shared"] != true ||
		len(item.Grants) != 1 || item.Grants[0].SubjectType != "token" || item.Grants[0].SubjectID != public ||
		item.Grants[0].GrantID != public || item.Grants[0].HasPassword || item.Grants[0].Role != "viewer" || item.Grants[0].SubjectDisplay != "notes.txt" {
		t.Fatalf("public link item = %+v", item)
	} else if item := items[1]; item.Resource["name"] != "Beta" || item.ResourceType != "folder" || len(item.Grants) != 1 ||
		item.Grants[0].GrantID != otherGrant || item.Grants[0].SubjectType != "user" || item.Grants[0].SubjectID != otherID ||
		item.Grants[0].SubjectDisplay != "pr2-other" || item.Grants[0].Role != "viewer" || item.Grants[0].ExpiresAt == nil || item.Grants[0].IsExternal {
		t.Fatalf("expiring item = %+v", item)
	} else if item := items[2]; item.Resource["name"] != "Project" || item.ResourceType != "drive" || len(item.Grants) != 1 ||
		item.Grants[0].SubjectType != "group" || item.Grants[0].SubjectID != group || item.Grants[0].SubjectDisplay != "Reviewers" ||
		item.Grants[0].GrantID != driveGrant || item.Grants[0].Role != "viewer" {
		t.Fatalf("drive item = %+v", item)
	} else if item := items[3]; item.Resource["name"] != "photo.png" || len(item.Grants) != 1 || item.Grants[0].GrantID != photoGrant ||
		item.Grants[0].SubjectType != "user" || item.Grants[0].SubjectID != memberID || item.Grants[0].SubjectDisplay != "pr2-member" ||
		item.Grants[0].Role != "editor" || item.Grants[0].ExpiresAt != nil || item.Grants[0].IsExternal {
		t.Fatalf("editor item = %+v", item)
	} else if item := items[4]; item.Resource["name"] != "Alpha" || item.ResourceType != "folder" || len(item.Grants) != 2 ||
		item.Grants[0].GrantID != alphaGrant || item.Grants[0].Role != "viewer" ||
		item.Grants[1].GrantID != protected || !item.Grants[1].HasPassword || item.Grants[1].SubjectDisplay != "Alpha" ||
		!item.FirstSharedAt.Before(items[3].FirstSharedAt) {
		t.Fatalf("two-subject item = %+v", item)
	}
	for query, want := range map[string]string{
		"?order_by=name": "Alpha,Beta,notes.txt,photo.png,Project", "?order_by=type": "Alpha,Beta,Project,photo.png,notes.txt",
		"?order_by=first_shared_at&reverse=true": "Alpha,photo.png,Project,Beta,notes.txt",
	} {
		if out = outgoing(owner, query); outgoingNames(out) != want {
			t.Fatalf("outgoing %s = %s, want %s", query, outgoingNames(out), want)
		}
	}
	// The subject and role sorts page on (resource, subject) pairs, so each
	// item carries exactly the grant that placed it.
	out = outgoing(owner, "?order_by=subject")
	if kinds := names(out.Items, func(item outgoingItem) string { return item.Grants[0].SubjectType }); len(out.Items) != 6 || kinds != "group,user,user,user,token,token" {
		t.Fatalf("outgoing by subject = %+v (%s)", out.Items, kinds)
	}
	for _, item := range out.Items {
		if len(item.Grants) != 1 {
			t.Fatalf("pair sort item carries %d grants: %+v", len(item.Grants), item)
		}
	}
	role := func(i int) string { return out.Items[i].Grants[0].Role }
	if out = outgoing(owner, "?order_by=role"); len(out.Items) != 6 || out.Items[0].Resource["name"] != "photo.png" || role(0) != "editor" ||
		role(1) != "viewer" || role(5) != "viewer" {
		t.Fatalf("outgoing by role = %+v", out.Items)
	}
	var shared []string
	query = "?order_by=name&limit=2"
	for range 4 {
		out = outgoing(owner, query)
		shared = append(shared, outgoingNames(out))
		if out.Next == nil {
			break
		}
		query = "?order_by=name&limit=2&cursor=" + *out.Next
	}
	if strings.Join(shared, ",") != "Alpha,Beta,notes.txt,photo.png,Project" {
		t.Fatalf("paged outgoing = %v", shared)
	}
	if out = outgoing(member, ""); len(out.Items) != 0 || out.Next != nil {
		t.Fatalf("member shares = %+v", out.Items)
	}
	other.call(http.MethodGet, "/api/grants/outgoing/resources?order_by=granted_by", nil, http.StatusBadRequest, `"invalid_order_by"`)

	// Expired, revoked and trashed resources never take a page slot.
	f.exec(`UPDATE oxi_go.grants SET expires_at=statement_timestamp()-interval '1 hour' WHERE id=ANY($1::uuid[])`, []string{otherGrant, photoGrant})
	if page = incoming(member, "?resource_types=file,folder"); incomingNames(page) != "Alpha" {
		t.Fatalf("an expired grant still listed: %+v", page.Items)
	}
	if out = outgoing(owner, "?order_by=name"); outgoingNames(out) != "Alpha,notes.txt,Project" {
		t.Fatalf("an expired grant still shared: %s", outgoingNames(out))
	}
	f.trash(alpha, true)
	if page = incoming(member, "?resource_types=file,folder"); len(page.Items) != 0 {
		t.Fatalf("a trashed resource still listed: %+v", page.Items)
	}
	if out = outgoing(owner, "?order_by=name"); outgoingNames(out) != "Project" {
		t.Fatalf("a trashed resource, or one under it, still shared: %s", outgoingNames(out))
	}
	f.trash(alpha, false)
	f.trash(beta, true)
	if out = outgoing(owner, "?order_by=name"); outgoingNames(out) != "Alpha,notes.txt,Project" {
		t.Fatalf("a resource under a trashed folder still shared: %s", outgoingNames(out))
	}
	if out = outgoing(owner, "?resource_types=folder"); outgoingNames(out) != "Alpha" {
		t.Fatalf("typed outgoing = %s", outgoingNames(out))
	}
	owner.call(http.MethodDelete, "/api/grants/"+driveGrant, nil, http.StatusNoContent, "")
	if out = outgoing(owner, "?resource_types=drive"); len(out.Items) != 0 {
		t.Fatalf("a revoked grant still shared: %+v", out.Items)
	}
	// Unauthenticated callers never reach the store.
	anonymous := pr2Client{t: t, url: f.url, http: &http.Client{Timeout: 15 * time.Second}}
	anonymous.call(http.MethodGet, "/api/grants/incoming/resources", nil, http.StatusUnauthorized, "")
	anonymous.call(http.MethodGet, "/api/grants/outgoing/resources", nil, http.StatusUnauthorized, "")
}

type driveDTO struct {
	ID       string         `json:"id"`
	Root     string         `json:"root_folder_id"`
	Policies map[string]any `json:"policies"`
}

// TestDriveDeletion pins the delete contract of both doors and the operation
// record a deletion leaves behind.
func TestDriveDeletion(t *testing.T) {
	f := pr2Start(t)
	owner := f.setup("pr2-owner")
	f.user("pr2-member")
	member := f.login("pr2-member")
	personal := f.one(`SELECT id FROM oxi_go.drives WHERE default_for=$1`, owner.id)
	personalRoot := f.one(`SELECT root_id FROM oxi_go.drives WHERE id=$1`, personal)

	// The personal default drive is never deletable; a drive holding
	// anything besides its root is not empty; an empty shared drive goes.
	owner.call(http.MethodDelete, "/api/drives/"+personal, nil, http.StatusMethodNotAllowed, `"method_not_allowed"`)
	owner.call(http.MethodDelete, "/api/admin/drives/"+personal, nil, http.StatusMethodNotAllowed, `"method_not_allowed"`)
	if !f.audit.contains(`"event":"team.access_rejected"`, `"reason":"default_personal_drive"`, `"resource_id":"`+personal+`"`) {
		t.Fatal("personal drive delete emitted no audit line")
	}
	doomed, doomedRoot := f.drive("Doomed", owner.id)
	kept, keptRoot := f.drive("Kept", owner.id)
	leftover := f.folder(doomedRoot, doomed, "Leftover", owner.id)
	owner.call(http.MethodDelete, "/api/drives/"+doomed, nil, http.StatusConflict, `"drive_not_empty"`)
	member.call(http.MethodDelete, "/api/drives/"+doomed, nil, http.StatusNotFound, `"not_found"`)
	member.call(http.MethodDelete, "/api/admin/drives/"+doomed, nil, http.StatusForbidden, `"forbidden"`)
	owner.call(http.MethodDelete, "/api/drives/"+personalRoot, nil, http.StatusNotFound, `"not_found"`)
	owner.call(http.MethodDelete, "/api/admin/drives/"+personalRoot, nil, http.StatusNotFound, `"not_found"`)
	// Trashed rows still count: purging them is the trash's job, and it is
	// what releases their objects.
	f.trash(leftover, true)
	owner.call(http.MethodDelete, "/api/drives/"+doomed, nil, http.StatusConflict, `"drive_not_empty"`)
	f.exec(`DELETE FROM oxi_go.nodes WHERE id=$1`, leftover)
	owner.call(http.MethodDelete, "/api/drives/"+doomed, nil, http.StatusNoContent, "")
	owner.call(http.MethodDelete, "/api/drives/"+doomed, nil, http.StatusNotFound, `"not_found"`)
	for _, table := range []string{"oxi_go.drives", "oxi_go.drive_quota"} {
		if f.count(`SELECT count(*) FROM `+table+` WHERE id=$1`, doomed) != 0 {
			t.Fatalf("%s kept the deleted drive", table)
		}
	}
	if f.count(`SELECT count(*) FROM oxi_go.nodes WHERE drive_id=$1`, doomed) != 0 || f.count(`SELECT count(*) FROM oxi_go.grants WHERE node_id=$1`, doomedRoot) != 0 {
		t.Fatal("drive delete left its root or grants behind")
	}
	if f.count(`SELECT count(*) FROM oxi_go.operation_events WHERE action='drive_deleted' AND target_kind='drive' AND target_id=$1 AND drive_id=$1 AND actor_id=$2`,
		doomed, owner.id) != 1 || !f.audit.contains(`"event":"drive.deleted"`, `"drive_id":"`+doomed+`"`) {
		t.Fatal("drive delete recorded no operation event or audit line")
	}
	f.exec(`DELETE FROM oxi_go.grants WHERE node_id=$1`, keptRoot)
	owner.call(http.MethodDelete, "/api/admin/drives/"+kept, nil, http.StatusNoContent, "")
	if f.count(`SELECT count(*) FROM oxi_go.operation_events WHERE action='drive_deleted' AND target_id=$1`, kept) != 1 ||
		!f.audit.contains(`"event":"drive.deleted_via_admin"`, `"drive_id":"`+kept+`"`) {
		t.Fatal("admin drive delete recorded no operation event or audit line")
	}
}

// TestDrivePolicies pins the per-drive policy patch: an admin-only surface a
// non-admin cannot tell apart from a missing drive, the enforced columns that
// follow it, and the creation-time sharing refusal.
func TestDrivePolicies(t *testing.T) {
	f := pr2Start(t)
	owner := f.setup("pr2-owner")
	memberID := f.user("pr2-member")
	member := f.login("pr2-member")
	drive := decode[driveDTO](t, owner.call(http.MethodPost, "/api/drives",
		map[string]any{"kind": "shared", "name": "Policies", "owner": map[string]string{"type": "user", "id": owner.id}}, http.StatusCreated, ""))
	alpha := f.folder(drive.Root, drive.ID, "Alpha", owner.id)
	patch := func(body any, want int, contains string) team.DrivePolicies {
		t.Helper()
		return decode[team.DrivePolicies](t, owner.call(http.MethodPatch, "/api/drives/"+drive.ID+"/policies", body, want, contains))
	}

	// Non-admins are told the drive is not there, whether or not it is.
	member.call(http.MethodPatch, "/api/drives/"+drive.ID+"/policies", map[string]any{"read_only": true}, http.StatusNotFound, `"not_found"`)
	member.call(http.MethodPatch, "/api/drives/00000000-0000-4000-8000-000000000000/policies", map[string]any{"read_only": true}, http.StatusNotFound, `"not_found"`)
	if !f.audit.contains(`"event":"team.access_rejected"`, `"reason":"admin_required"`, `"caller_id":"`+memberID+`"`, `"resource_id":"`+drive.ID+`"`) {
		t.Fatal("non-admin policy patch emitted no admin_required audit line")
	}
	patch(map[string]any{"no_such_knob": true}, http.StatusBadRequest, `"unknown_policy"`)
	patch(map[string]any{"forbid_sharing": "yes"}, http.StatusBadRequest, `"invalid_policy"`)
	patch(map[string]any{"max_public_link_days": 0}, http.StatusBadRequest, `"invalid_policy"`)
	patch(map[string]any{"max_public_link_days": 1.5}, http.StatusBadRequest, `"invalid_policy"`)
	owner.call(http.MethodPatch, "/api/drives/00000000-0000-4000-8000-000000000000/policies", map[string]any{"read_only": true}, http.StatusNotFound, `"not_found"`)
	policies := patch(map[string]any{"read_only": true, "max_public_link_days": 7, "forbid_public_links": true}, http.StatusOK, `"read_only":true`)
	if !policies.ReadOnly || policies.MaxPublicLinkDays == nil || *policies.MaxPublicLinkDays != 7 || !policies.ForbidPublicLinks ||
		policies.ForbidSharing || policies.IncludeInPhotoIndex || policies.RequirePublicLinkPassword {
		t.Fatalf("patched policies = %+v", policies)
	}
	columns := func() string {
		return f.one(`SELECT (NOT writable)::text||'|'||coalesce(max_public_link_days::text,'')||'|'||forbid_public_links::text FROM oxi_go.drives WHERE id=$1`, drive.ID)
	}
	if columns() != "true|7|true" {
		t.Fatalf("enforced columns = %s", columns())
	}
	// The listing reads the same policy the enforcement columns hold.
	drives := decode[[]driveDTO](t, owner.call(http.MethodGet, "/api/drives", nil, http.StatusOK, ""))
	hit := slices.IndexFunc(drives, func(d driveDTO) bool { return d.ID == drive.ID })
	if hit < 0 || drives[hit].Policies["read_only"] != true || drives[hit].Policies["max_public_link_days"] != float64(7) ||
		drives[hit].Policies["forbid_public_links"] != true || drives[hit].Policies["forbid_sharing"] != false {
		t.Fatalf("GET /api/drives policies = %+v", drives)
	}
	if !f.audit.contains(`"event":"drive.policy_changed"`, `"drive_id":"`+drive.ID+`"`, `"read_only":true`) {
		t.Fatal("policy patch emitted no audit line")
	}
	// A null knob drops the override, so the drive inherits its default again.
	policies = patch(map[string]any{"max_public_link_days": nil, "read_only": nil}, http.StatusOK, `"read_only":false`)
	if policies.MaxPublicLinkDays != nil || policies.ReadOnly || !policies.ForbidPublicLinks || columns() != "false||true" {
		t.Fatalf("cleared policies = %+v, columns %s", policies, columns())
	}
	if stored := f.one(`SELECT policy_overrides::text FROM oxi_go.drives WHERE id=$1`, drive.ID); stored != `{"forbid_public_links": true}` {
		t.Fatalf("override bag = %s", stored)
	}
	// Enforcement is creation-time: a drive that forbids sharing takes no
	// new per-resource grant, while drive membership still works.
	patch(map[string]any{"forbid_sharing": true}, http.StatusOK, `"forbid_sharing":true`)
	share := map[string]any{
		"subject": map[string]string{"type": "user", "id": memberID}, "resource": map[string]string{"type": "folder", "id": alpha}, "role": "viewer",
	}
	owner.call(http.MethodPost, "/api/grants", share, http.StatusForbidden, `"forbidden"`)
	if !f.audit.contains(`"event":"team.access_rejected"`, `"reason":"drive_forbids_sharing"`, `"caller_id":"`+owner.id+`"`) {
		t.Fatal("forbid_sharing refusal emitted no audit line")
	}
	if f.count(`SELECT count(*) FROM oxi_go.grants WHERE node_id=$1`, alpha) != 0 {
		t.Fatal("a grant landed on a drive that forbids sharing")
	}
	owner.call(http.MethodPost, "/api/drives/"+drive.ID+"/members", map[string]any{
		"subject": map[string]string{"type": "user", "id": memberID}, "role": "viewer", "expires_at": nil,
	}, http.StatusCreated, `"role":"viewer"`)
	patch(map[string]any{"forbid_sharing": nil}, http.StatusOK, `"forbid_sharing":false`)
	owner.call(http.MethodPost, "/api/grants", share, http.StatusCreated, `"role":"viewer"`)
}

// TestPolicyDefaults pins the per-kind default bag: a preview computes the
// impact without writing, a real write replaces the bag and reaches every
// drive that did not decide the knob for itself, and drift names the rest.
func TestPolicyDefaults(t *testing.T) {
	f := pr2Start(t)
	owner := f.setup("pr2-owner")
	f.user("pr2-member")
	member := f.login("pr2-member")
	const defaults = "/api/admin/drive-policies/defaults/shared"
	member.call(http.MethodGet, defaults, nil, http.StatusForbidden, `"forbidden"`)
	member.call(http.MethodPut, defaults+"?dry_run=true", map[string]any{"forbid_sharing": true}, http.StatusForbidden, `"forbidden"`)
	member.call(http.MethodGet, "/api/admin/drive-policies/drift", nil, http.StatusForbidden, `"forbidden"`)
	owner.call(http.MethodGet, "/api/admin/drive-policies/defaults/vault", nil, http.StatusBadRequest, `"invalid_drive_kind"`)
	owner.call(http.MethodGet, "/api/admin/drive-policies/defaults/Personal", nil, http.StatusBadRequest, `"invalid_drive_kind"`)
	owner.call(http.MethodPut, "/api/admin/drive-policies/defaults/vault?dry_run=false", map[string]any{}, http.StatusBadRequest, `"invalid_drive_kind"`)
	if zero := decode[team.DrivePolicies](t, owner.call(http.MethodGet, defaults, nil, http.StatusOK, "")); zero.ForbidPublicLinks || zero.MaxPublicLinkDays != nil {
		t.Fatalf("seeded defaults = %+v", zero)
	}
	follows, _ := f.drive("Follows", owner.id)
	decides, _ := f.drive("Decides", owner.id)
	owner.call(http.MethodPatch, "/api/drives/"+decides+"/policies", map[string]any{"forbid_public_links": false}, http.StatusOK, "")
	personal := f.one(`SELECT id FROM oxi_go.drives WHERE default_for=$1`, owner.id)

	// dry_run is the literal true or false; anything else fails the request
	// before anything could be saved.
	for _, query := range []string{"?dry_run=1", "?dry_run=yes", "?dry_run=on", "?dry_run=", "?dry_run=True"} {
		owner.call(http.MethodPut, defaults+query, map[string]any{"forbid_public_links": true}, http.StatusBadRequest, `"invalid_request"`)
	}
	owner.call(http.MethodPut, defaults+"?dry_run=true", map[string]any{"read_only": true}, http.StatusBadRequest, `"invalid_policy"`)
	owner.call(http.MethodPut, defaults+"?dry_run=true", map[string]any{"no_such_knob": true}, http.StatusBadRequest, `"unknown_policy"`)
	owner.call(http.MethodPut, defaults+"?dry_run=true", map[string]any{"forbid_public_links": nil}, http.StatusBadRequest, `"invalid_policy"`)
	owner.call(http.MethodPut, "/api/admin/drive-policies/defaults/personal?dry_run=true", map[string]any{"forbid_owner_role_change": true},
		http.StatusBadRequest, `"invalid_policy"`)
	impact := decode[team.PolicyDefaultsImpact](t, owner.call(http.MethodPut, defaults+"?dry_run=true",
		map[string]any{"forbid_public_links": true}, http.StatusOK, ""))
	if impact.DrivesAffected != 1 || impact.DrivesWeakerThanDefault != 1 || len(impact.WeakerDrives) != 1 ||
		impact.WeakerDrives[0].ID != decides || *impact.WeakerDrives[0].Name != "Decides" || impact.WeakerDrives[0].Kind != "shared" ||
		len(impact.ByKnob) != len(team.PolicyKnobs)-1 {
		t.Fatalf("impact = %+v", impact)
	}
	knob := impact.ByKnob[slices.IndexFunc(impact.ByKnob, func(k team.PolicyKnobImpact) bool { return k.Knob == "forbid_public_links" })]
	if knob.Follows != 1 || knob.Overrides != 1 {
		t.Fatalf("forbid_public_links impact = %+v", knob)
	}
	if stored := f.one(`SELECT policies::text FROM oxi_go.drive_policy_defaults WHERE kind='shared'`); stored != "{}" {
		t.Fatalf("dry run wrote the default: %s", stored)
	}
	if kept := f.one(`SELECT forbid_public_links::text FROM oxi_go.drives WHERE id=$1`, follows); kept != "false" {
		t.Fatalf("dry run moved a drive column: %s", kept)
	}

	stored := decode[team.DrivePolicies](t, owner.call(http.MethodPut, defaults+"?dry_run=false",
		map[string]any{"forbid_public_links": true}, http.StatusOK, ""))
	if !stored.ForbidPublicLinks || stored.ForbidSharing {
		t.Fatalf("stored defaults = %+v", stored)
	}
	for id, want := range map[string]string{follows: "true", decides: "false", personal: "false"} {
		if got := f.one(`SELECT forbid_public_links::text FROM oxi_go.drives WHERE id=$1`, id); got != want {
			t.Fatalf("drive %s column = %s, want %s", id, got, want)
		}
	}
	if hit := decode[[]team.WeakerDrive](t, owner.call(http.MethodGet, "/api/admin/drive-policies/drift", nil, http.StatusOK, "")); len(hit) != 1 ||
		hit[0].ID != decides || hit[0].Kind != "shared" || strings.Join(hit[0].Knobs, ",") != "forbid_public_links" {
		t.Fatalf("drift = %+v", hit)
	}
	// A drive created after the change inherits it without asking.
	born := decode[driveDTO](t, owner.call(http.MethodPost, "/api/drives",
		map[string]any{"kind": "shared", "name": "Born later", "owner": map[string]string{"type": "user", "id": owner.id}}, http.StatusCreated, ""))
	if born.Policies["forbid_public_links"] != true || f.one(`SELECT forbid_public_links::text FROM oxi_go.drives WHERE id=$1`, born.ID) != "true" {
		t.Fatalf("a new drive did not inherit the default: %+v", born.Policies)
	}
	// Replacing the bag unsets what it no longer names; drift is live, so
	// the overridden drive leaves the report the moment the default does.
	if stored := decode[team.DrivePolicies](t, owner.call(http.MethodPut, defaults, map[string]any{}, http.StatusOK, "")); stored.ForbidPublicLinks {
		t.Fatalf("replaced defaults = %+v", stored)
	}
	if got := f.one(`SELECT forbid_public_links::text FROM oxi_go.drives WHERE id=$1`, born.ID); got != "false" {
		t.Fatalf("reset default did not reach an inheriting drive: %s", got)
	}
	if hit := decode[[]team.WeakerDrive](t, owner.call(http.MethodGet, "/api/admin/drive-policies/drift", nil, http.StatusOK, "")); len(hit) != 0 {
		t.Fatalf("drift after reset = %+v", hit)
	}
	// The index flags are opt-in, so false is the stricter value: drives
	// that follow an opt-in default never drift, and one that opts out of
	// the index under it is stricter, not laxer.
	owner.call(http.MethodPut, defaults, map[string]any{"include_in_photo_index": true}, http.StatusOK, `"include_in_photo_index":true`)
	if hit := decode[[]team.WeakerDrive](t, owner.call(http.MethodGet, "/api/admin/drive-policies/drift", nil, http.StatusOK, "")); len(hit) != 0 {
		t.Fatalf("following drives reported drift: %+v", hit)
	}
	owner.call(http.MethodPatch, "/api/drives/"+born.ID+"/policies", map[string]any{"include_in_photo_index": false}, http.StatusOK, `"include_in_photo_index":false`)
	if hit := decode[[]team.WeakerDrive](t, owner.call(http.MethodGet, "/api/admin/drive-policies/drift", nil, http.StatusOK, "")); len(hit) != 0 {
		t.Fatalf("a stricter index flag reported drift: %+v", hit)
	}
	// Opting in under a default that opts out is the laxer direction.
	owner.call(http.MethodPatch, "/api/drives/"+born.ID+"/policies", map[string]any{"include_in_photo_index": true}, http.StatusOK, `"include_in_photo_index":true`)
	owner.call(http.MethodPut, defaults, map[string]any{}, http.StatusOK, "")
	if hit := decode[[]team.WeakerDrive](t, owner.call(http.MethodGet, "/api/admin/drive-policies/drift", nil, http.StatusOK, "")); len(hit) != 1 ||
		hit[0].ID != born.ID || hit[0].Kind != "shared" || strings.Join(hit[0].Knobs, ",") != "include_in_photo_index" {
		t.Fatalf("index drift = %+v", hit)
	}
	if !f.audit.contains(`"event":"drive.policy_defaults_changed"`, `"kind":"shared"`, `"caller_id":"`+owner.id+`"`) {
		t.Fatal("defaults change emitted no audit line")
	}
	owner.call(http.MethodPut, "/api/admin/drive-policies/defaults/personal", map[string]any{"forbid_sharing": true},
		http.StatusOK, `"forbid_sharing":true`)
}

// TestGroupDeletion pins group deletion: the built-in virtual group is a bad
// request, a normal group goes with its membership and grants, and a group
// whose removal would orphan a shared drive is refused whole.
func TestGroupDeletion(t *testing.T) {
	f := pr2Start(t)
	owner := f.setup("pr2-owner")
	memberID, spareID := f.user("pr2-member"), f.user("pr2-spare")
	member := f.login("pr2-member")
	member.call(http.MethodDelete, "/api/groups/"+team.InternalGroupID, nil, http.StatusForbidden, `"forbidden"`)
	owner.call(http.MethodDelete, "/api/groups/"+team.InternalGroupID, nil, http.StatusBadRequest, `"virtual_group"`)
	owner.call(http.MethodDelete, "/api/groups/00000000-0000-4000-8000-000000000000", nil, http.StatusNotFound, `"not_found"`)
	group := decode[struct{ ID string }](t, owner.call(http.MethodPost, "/api/groups", map[string]string{"name": "Reviewers"}, http.StatusCreated, "")).ID
	member.call(http.MethodDelete, "/api/groups/"+group, nil, http.StatusForbidden, `"forbidden"`)
	drive, root := f.drive("Project", owner.id)
	owner.call(http.MethodPost, "/api/groups/"+group+"/members", map[string]string{"user_id": memberID}, http.StatusCreated, "")
	f.grant(root, "group", group, 1, owner.id, nil)
	if page := incoming(member, "?resource_types=drive"); len(page.Items) != 1 {
		t.Fatalf("group grant not visible: %+v", page.Items)
	}
	owner.call(http.MethodDelete, "/api/groups/"+group, nil, http.StatusNoContent, "")
	for table, where := range map[string]string{
		"oxi_go.groups": "id=$1", "oxi_go.members": "group_id=$1", "oxi_go.team_direct_members": "group_id=$1",
		"oxi_go.team_group_edges": "parent_id=$1 OR child_id=$1", "oxi_go.grants": "group_id=$1",
	} {
		if f.count(`SELECT count(*) FROM `+table+` WHERE `+where, group) != 0 {
			t.Fatalf("%s kept rows of the deleted group", table)
		}
	}
	if f.count(`SELECT count(*) FROM oxi_go.operation_events WHERE action='group_deleted' AND target_kind='group' AND target_id=$1 AND actor_id=$2`,
		group, owner.id) != 1 || !f.audit.contains(`"event":"group.deleted"`, `"group_id":"`+group+`"`) {
		t.Fatal("group delete recorded no operation event or audit line")
	}
	member.call(http.MethodGet, "/api/groups/"+group, nil, http.StatusForbidden, `"forbidden"`)
	owner.call(http.MethodGet, "/api/groups/"+group, nil, http.StatusNotFound, `"not_found"`)
	if page := incoming(member, "?resource_types=drive"); len(page.Items) != 0 {
		t.Fatalf("the deleted group still reaches a drive: %+v", page.Items)
	}
	if f.count(`SELECT count(*) FROM oxi_go.drives WHERE id=$1`, drive) != 1 {
		t.Fatal("group delete removed a drive it only held a grant on")
	}

	// A group that is the sole Owner of a shared drive cannot be deleted.
	sole := decode[struct{ ID string }](t, owner.call(http.MethodPost, "/api/groups", map[string]string{"name": "Sole owners"}, http.StatusCreated, "")).ID
	owner.call(http.MethodPost, "/api/groups/"+sole+"/members", map[string]string{"user_id": memberID}, http.StatusCreated, "")
	_, ownedRoot := f.drive("Group owned", owner.id)
	f.exec(`UPDATE oxi_go.grants SET user_id=NULL,group_id=$2 WHERE node_id=$1`, ownedRoot, sole)
	owner.call(http.MethodDelete, "/api/groups/"+sole, nil, http.StatusBadRequest, `"last_owner"`)
	if f.count(`SELECT count(*) FROM oxi_go.groups WHERE id=$1`, sole) != 1 || f.count(`SELECT count(*) FROM oxi_go.grants WHERE group_id=$1`, sole) != 1 ||
		f.count(`SELECT count(*) FROM oxi_go.members WHERE group_id=$1 AND user_id=$2`, sole, memberID) != 1 {
		t.Fatal("refused delete changed the group, its grants or its members")
	}
	// A nested group takes the parent's last user with it, so the child
	// cannot go while the parent owns a drive alone.
	parent := decode[struct{ ID string }](t, owner.call(http.MethodPost, "/api/groups", map[string]string{"name": "Parent"}, http.StatusCreated, "")).ID
	child := decode[struct{ ID string }](t, owner.call(http.MethodPost, "/api/groups", map[string]string{"name": "Child"}, http.StatusCreated, "")).ID
	owner.call(http.MethodPost, "/api/groups/"+child+"/members", map[string]string{"user_id": spareID}, http.StatusCreated, "")
	owner.call(http.MethodPost, "/api/groups/"+parent+"/members", map[string]string{"group_id": child}, http.StatusCreated, "")
	_, nestedRoot := f.drive("Nested", owner.id)
	f.exec(`UPDATE oxi_go.grants SET user_id=NULL,group_id=$2 WHERE node_id=$1`, nestedRoot, parent)
	owner.call(http.MethodDelete, "/api/groups/"+child, nil, http.StatusBadRequest, `"last_owner"`)
	if f.count(`SELECT count(*) FROM oxi_go.groups WHERE id=$1`, child) != 1 ||
		f.count(`SELECT count(*) FROM oxi_go.members WHERE group_id=$1 AND user_id=$2`, parent, spareID) != 1 {
		t.Fatal("refused nested delete changed membership")
	}
	owner.call(http.MethodPost, "/api/groups/"+parent+"/members", map[string]string{"user_id": memberID}, http.StatusCreated, "")
	owner.call(http.MethodDelete, "/api/groups/"+child, nil, http.StatusNoContent, "")
	if f.count(`SELECT count(*) FROM oxi_go.members WHERE group_id=$1 AND user_id=$2`, parent, spareID) != 0 ||
		f.count(`SELECT count(*) FROM oxi_go.members WHERE group_id=$1 AND user_id=$2`, parent, memberID) != 1 {
		t.Fatal("the parent kept a user it only reached through the deleted child")
	}
	if f.count(`SELECT count(*) FROM oxi_go.operation_events WHERE action='group_deleted' AND target_id=$1`, child) != 1 {
		t.Fatal("nested group delete recorded no operation event")
	}
}
