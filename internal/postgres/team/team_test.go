package team_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	pgteam "github.com/AtalayaLabs/OxiCloud/internal/postgres/team"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	memberID = "10000000-0000-4000-8000-000000000001"
	oldGroup = "10000000-0000-4000-8000-000000000002"
	unknown  = "10000000-0000-4000-8000-000000000003"
	password = "synthetic-test-password"
)

type auditBuffer struct {
	sync.Mutex
	b bytes.Buffer
}

func (a *auditBuffer) Write(p []byte) (int, error) {
	a.Lock()
	defer a.Unlock()
	return a.b.Write(p)
}

func (a *auditBuffer) String() string {
	a.Lock()
	defer a.Unlock()
	return a.b.String()
}

func TestTeamHTTPWithLiveTransfers(t *testing.T) {
	db := os.Getenv("OXI_TEAM_TEST_DATABASE_URL")
	if db == "" {
		t.Skip("set OXI_TEAM_TEST_DATABASE_URL to a fresh loopback r3t database")
	}
	cfg, err := pgxpool.ParseConfig(db)
	must(t, err)
	if ip := net.ParseIP(cfg.ConnConfig.Host); ip == nil || !ip.IsLoopback() || !strings.HasPrefix(cfg.ConnConfig.Database, "r3t") {
		t.Fatal("team integration test requires an isolated r3t database on a loopback IP")
	}
	ctx := t.Context()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	must(t, err)
	defer pool.Close()
	var installed bool
	must(t, pool.QueryRow(ctx, `SELECT to_regnamespace('oxi_go') IS NOT NULL`).Scan(&installed))
	if installed {
		t.Fatal("team integration test requires an empty database")
	}

	root := t.TempDir()
	objectsPath, stagingPath, archivesPath := filepath.Join(root, "objects"), filepath.Join(root, "staging"), filepath.Join(root, "archives")
	for _, path := range []string{objectsPath, stagingPath, archivesPath} {
		must(t, os.Mkdir(path, 0700))
	}
	// Start with the V1 catalog, even after the product migrator wires in R3T.
	coreSQL, err := os.ReadFile("../migrations/core.sql")
	must(t, err)
	must(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for _, sql := range []string{string(coreSQL), pgupload.SchemaSQL, pgdownload.Schema} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
		}
		return nil
	}))
	store := core.Store{Pool: pool}
	owner, err := store.Setup(ctx, "team-admin", "team-admin@example.invalid", core.HashPassword(password, nil))
	must(t, err)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		must(t, err)
	}
	exec(`INSERT INTO oxi_go.users(id,username,email,password,role) VALUES($1,'team-member','team-member@example.invalid',$2,'user')`, memberID, core.HashPassword(password, nil))
	exec(`INSERT INTO oxi_go.user_quota(id) VALUES($1)`, memberID)
	exec(`INSERT INTO oxi_go.groups(id) VALUES($1)`, oldGroup)
	exec(`INSERT INTO oxi_go.members(user_id,group_id) VALUES($1,$2)`, memberID, oldGroup)
	exec(pgteam.SchemaSQL)
	exec(`CREATE TABLE oxi_go.r3t_recorded(action text, actor uuid, resource uuid)`)
	teamStore := core.TeamStore{Store: store, Record: func(ctx context.Context, tx pgx.Tx, change team.Change) error {
		_, err := tx.Exec(ctx, `INSERT INTO oxi_go.r3t_recorded VALUES($1,$2,$3)`, change.Operation, change.Actor, change.Resource.ID)
		return err
	}}

	base, err := webbase.New(store, "team-contract-test", "")
	must(t, err)
	objects, err := objectstore.New(objectsPath)
	must(t, err)
	defer objects.Close()
	uploadsRepo, err := pgupload.New(pool, store, store, store, objectstore.Backend, pgupload.DefaultLimits())
	must(t, err)
	uploads, err := upload.NewService(uploadsRepo, objects, stagingPath, upload.DefaultConfig())
	must(t, err)
	archives, err := download.Open(ctx, archivesPath, base.AuthenticateDownload, pgdownload.Originals(pool, store), objects, pgdownload.Store{Pool: pool, Catalog: store}, download.DefaultLimits())
	must(t, err)
	defer archives.Close()
	var audit auditBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&audit, nil)))
	defer slog.SetDefault(previous)
	workerCtx, stopWorker := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		archives.Run(workerCtx)
	}()
	defer func() {
		stopWorker()
		<-stopped
	}()
	mux, originals := http.NewServeMux(), http.NewServeMux()
	download.Register(originals, archives)
	base.Register(mux, originals)
	upload.Register(mux, uploads, base.AuthenticateUpload)
	team.Register(mux, teamStore, base.AuthenticateUpload)
	server := httptest.NewServer(mux)
	defer server.Close()
	t.Logf("live PostgreSQL %s/%s; Go HTTP %s; owner %s; member %s; migrated group %s", cfg.ConnConfig.Host, cfg.ConnConfig.Database, server.URL, owner.ID, memberID, oldGroup)
	admin := login(t, server.URL, "team-admin")
	member := login(t, server.URL, "team-member")
	admin.do("GET", "/api/admin/users?limit=1&offset=1", nil, 200, memberID)
	admin.do("GET", "/api/admin/users/"+memberID, nil, 200, `"storage_quota_bytes":1099511627776`)
	member.do("GET", "/api/admin/users", nil, 403, `"forbidden"`)
	member.do("PUT", "/api/admin/users/"+memberID+"/quota", map[string]any{"quota_bytes": 1}, 403, `"forbidden"`)
	member.do("GET", "/api/users/"+owner.ID, nil, 200, `"username":"team-admin"`)
	admin.do("GET", "/api/address-books/system/contacts?search=team-member&limit=8", nil, 200, memberID)
	admin.do("GET", "/api/address-books/system/contacts?search=%25", nil, 200, "[]")
	member.do("GET", "/api/groups/"+oldGroup+"/members", nil, 403, `"forbidden"`)
	admin.do("GET", "/api/groups/"+oldGroup+"/members", nil, 200, memberID)

	group := readJSON[struct{ ID string }](t, admin.do("POST", "/api/groups", map[string]any{"name": "Engineering"}, 201, `"name":"Engineering"`)).ID
	child := readJSON[struct{ ID string }](t, admin.do("POST", "/api/groups", map[string]any{"name": "Engineering reviewers"}, 201, `"name":"Engineering reviewers"`)).ID
	admin.do("PATCH", "/api/groups/"+group, map[string]any{"name": "Engineering team"}, 200, `"name":"Engineering team"`)
	member.do("GET", "/api/groups/search?q=Engineering%20team", nil, 200, `"can_manage":false`)
	admin.do("POST", "/api/groups/"+group+"/members", map[string]any{"group_id": child}, 201, "")
	admin.do("POST", "/api/groups/"+child+"/members", map[string]any{"group_id": group}, 400, `"group_cycle"`)
	member.do("POST", "/api/groups/"+child+"/members", map[string]any{"user_id": memberID}, 403, `"forbidden"`)
	admin.do("GET", "/api/groups/"+group+"/members", nil, 200, `"kind":"group"`)

	drivePayload := team.DriveInput{Kind: "shared", Name: "Project files", Owner: team.Subject{Type: "user", ID: owner.ID}}
	member.do("POST", "/api/drives", drivePayload, 403, `"forbidden"`)
	type driveDTO struct {
		ID   string `json:"id"`
		Root string `json:"root_folder_id"`
	}
	drive := readJSON[driveDTO](t, admin.do("POST", "/api/drives", drivePayload, 201, `"quota_bytes":10737418240`))
	baseDrive := "/api/drives/" + drive.ID
	members := baseDrive + "/members"
	adminMembers := "/api/admin/drives/" + drive.ID + "/members"
	subject := team.Subject{Type: "group", ID: group}
	member.do("GET", members, nil, 404, `"not_found"`)
	member.do("GET", "/api/drives/"+unknown+"/members", nil, 404, `"not_found"`)
	admin.do("GET", "/api/admin/drives", nil, 200, drive.ID)
	admin.do("POST", adminMembers, team.GrantInput{Subject: subject, Role: "editor"}, 201, `"role":"editor"`)
	admin.do("POST", adminMembers, team.GrantInput{Subject: subject, Role: "editor"}, 201, `"role":"editor"`)
	member.do("GET", "/api/folders/"+drive.Root, nil, 404, `"not_found"`)
	admin.do("POST", "/api/groups/"+child+"/members", map[string]any{"user_id": memberID}, 201, "")
	member.do("GET", "/api/drives", nil, 200, drive.ID)
	member.do("GET", members, nil, 200, group)
	member.do("GET", adminMembers, nil, 403, `"forbidden"`)
	member.do("DELETE", members+"/group/"+group, nil, 404, `"not_found"`)
	admin.do("PATCH", members+"/group/"+group, map[string]any{"role": "viewer"}, 200, `"role":"viewer"`)

	sub := readJSON[struct{ ID string }](t, admin.do("POST", "/api/folders", map[string]any{"parent_id": drive.Root, "name": "Published"}, 201, `"name":"Published"`)).ID
	member.do("GET", "/api/folders/"+sub+"/resources", nil, 200, `"items":[]`)
	member.createUpload(sub, "viewer.txt", "denied", 403)
	admin.do("PATCH", members+"/group/"+group, map[string]any{"role": "editor"}, 200, `"role":"editor"`)
	admin.do("DELETE", adminMembers+"/user/"+owner.ID, nil, 400, `"last_owner"`)

	member.do("PATCH", baseDrive+"/quota", map[string]any{"quota_bytes": 4}, 403, `"forbidden"`)
	admin.do("PATCH", baseDrive+"/quota", map[string]any{"quota_bytes": 12}, 200, `"quota_bytes":12`)
	admin.do("PUT", "/api/admin/users/"+memberID+"/quota", map[string]any{"quota_bytes": 7}, 200, `"quota_bytes":7`)
	receipt := member.publish(sub, "member.txt", "hello", 200)
	original := "/api/files/" + string(receipt.File.ID) + "?original=true"
	member.do("GET", original, nil, 200, "hello")
	admin.do("GET", original, nil, 200, "hello")
	admin.do("GET", "/api/admin/users/"+memberID, nil, 200, `"storage_quota_bytes":7`)
	member.publish(sub, "over-user-quota.txt", "123", 507)
	admin.do("PUT", "/api/admin/users/"+memberID+"/quota", map[string]any{"quota_bytes": 20}, 200, `"quota_bytes":20`)
	admin.do("PATCH", baseDrive+"/quota", map[string]any{"quota_bytes": 4}, 200, `"quota_bytes":4`)
	member.publish(sub, "over-drive-quota.txt", "a", 507)
	member.do("GET", original, nil, 200, "hello")
	admin.do("PATCH", baseDrive+"/quota", map[string]any{"quota_bytes": nil}, 200, `"quota_bytes":null`)
	admin.do("GET", "/api/admin/drives", nil, 200, `"used_bytes":5`)

	pending := member.prepareUpload(sub, "revoked-before-commit.txt", "late")
	admin.do("DELETE", "/api/groups/"+child+"/members/user/"+memberID, nil, 204, "")
	member.do("GET", "/api/folders/"+sub, nil, 404, `"not_found"`)
	member.do("GET", original, nil, 404, `"not_found"`)
	member.do("POST", "/api/web/uploads/"+pending+"/complete", nil, 404, `"not_found"`)
	admin.do("DELETE", adminMembers+"/group/"+group, nil, 204, "")
	member.createUpload(sub, "no-drive-grant.txt", "denied", 404)

	resource := team.Resource{Type: "folder", ID: sub}
	grantQuery := "/api/grants?resource_type=folder&resource_id=" + sub
	grantPayload := team.GrantInput{Subject: team.Subject{Type: "user", ID: memberID}, Resource: resource, Role: "viewer"}
	admin.do("GET", grantQuery, nil, 200, "[]")
	admin.do("POST", "/api/grants", map[string]any{
		"subject": grantPayload.Subject, "resource": resource, "role": "viewer", "expires_at": 1,
	}, 400, `"invalid_expiry"`)
	grants := readJSON[struct{ Grants []team.Grant }](t, admin.do("POST", "/api/grants", grantPayload, 201, `"role":"viewer"`)).Grants
	if len(grants) != 1 {
		t.Fatalf("grant result = %+v", grants)
	}
	grant := grants[0]
	admin.do("GET", grantQuery, nil, 200, grant.ID)
	member.do("GET", grantQuery, nil, 404, `"not_found"`)
	member.do("DELETE", "/api/grants/"+grant.ID, nil, 404, `"not_found"`)
	member.do("DELETE", "/api/grants/"+unknown, nil, 404, `"not_found"`)
	member.do("GET", original, nil, 200, "hello")
	archivePath := member.archive(receipt.File.ID)
	member.do("HEAD", archivePath, nil, 200, "")
	grantPayload.Role = "editor"
	admin.do("PUT", "/api/grants/role", grantPayload, 200, `"role":"editor"`)
	admin.do("DELETE", "/api/grants/"+grant.ID, nil, 204, "")
	member.do("GET", original, nil, 404, `"not_found"`)
	member.request("GET", archivePath, nil, map[string]string{"Range": "bytes=0-1"}, 404, `"not_found"`)
	member.do("HEAD", archivePath, nil, 404, "")
	admin.do("GET", grantQuery, nil, 200, "[]")

	// A group-backed owner must remain usable through membership changes.
	groupOwner := team.DriveInput{Kind: "shared", Name: "Group-owned", Owner: subject}
	admin.do("POST", "/api/drives", groupOwner, 400, `"last_owner"`)
	admin.do("POST", "/api/groups/"+child+"/members", map[string]any{"user_id": memberID}, 201, "")
	owned := readJSON[driveDTO](t, admin.do("POST", "/api/drives", groupOwner, 201, `"name":"Group-owned"`))
	admin.do("GET", "/api/drives/"+owned.ID+"/members", nil, 404, `"not_found"`)
	admin.do("PATCH", "/api/admin/drives/"+owned.ID+"/members/user/"+owner.ID, map[string]any{"role": "viewer"}, 200, `"role":"viewer"`)
	admin.do("DELETE", "/api/groups/"+group+"/members/group/"+child, nil, 400, `"last_owner"`)
	member.do("GET", "/api/folders/"+owned.Root, nil, 200, `"name":"Group-owned"`)

	exec(`UPDATE oxi_go.sessions SET scopes=ARRAY['files:ro'] WHERE user_id=$1`, memberID)
	member.do("GET", "/api/folders/"+owned.Root, nil, 200, `"name":"Group-owned"`)
	member.do("POST", "/api/drives/"+owned.ID+"/members", grantPayload, 403, `"forbidden"`)

	var userUsed, driveUsed, caps, deniedFiles, recorded int64
	must(t, pool.QueryRow(ctx, `SELECT used FROM oxi_go.user_quota WHERE id=$1`, memberID).Scan(&userUsed))
	must(t, pool.QueryRow(ctx, `SELECT used,quota FROM oxi_go.drive_quota WHERE id=$1`, drive.ID).Scan(&driveUsed, &caps))
	must(t, pool.QueryRow(ctx, `SELECT count(*) FROM oxi_go.nodes WHERE drive_id=$1 AND kind='file' AND id<>$2`, drive.ID, receipt.File.ID).Scan(&deniedFiles))
	must(t, pool.QueryRow(ctx, `SELECT count(*) FROM oxi_go.r3t_recorded WHERE action='grants.revoke' AND actor=$1 AND resource=$2`, owner.ID, sub).Scan(&recorded))
	if userUsed != 5 || driveUsed != 5 || caps != 9007199254740991 || deniedFiles != 0 || recorded != 1 {
		t.Fatalf("accounting/record: user used=%d drive used=%d cap=%d denied files=%d records=%d", userUsed, driveUsed, caps, deniedFiles, recorded)
	}
	t.Logf("accounting: user used=%d drive used=%d cap=%d denied files=%d committed revoke records=%d", userUsed, driveUsed, caps, deniedFiles, recorded)
	found := false
	for _, line := range strings.Split(audit.String(), "\n") {
		if strings.Contains(line, `"event":"team.access_rejected"`) && strings.Contains(line, `"reason":"insufficient_role_or_scope"`) && strings.Contains(line, memberID) {
			t.Logf("structured denial %s", line)
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected structured authorization denial")
	}
}

type api struct {
	t            *testing.T
	origin, csrf string
	client       *http.Client
}

func login(t *testing.T, origin, name string) api {
	jar, err := cookiejar.New(nil)
	must(t, err)
	c := api{t: t, origin: origin, client: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
	c.do("POST", "/api/auth/login", map[string]string{"username": name, "password": password}, 200, "")
	u, err := url.Parse(origin)
	must(t, err)
	for _, cookie := range jar.Cookies(u) {
		if cookie.Name == "oxicloud_csrf" {
			c.csrf = cookie.Value
		}
	}
	if len(c.csrf) != 64 {
		t.Fatal("login did not establish a CSRF cookie")
	}
	return c
}

func (c api) do(method, path string, body any, want int, contains string) []byte {
	c.t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		must(c.t, err)
	}
	return c.request(method, path, data, map[string]string{"Content-Type": "application/json"}, want, contains)
}

func (c api) request(method, path string, body []byte, headers map[string]string, want int, contains string) []byte {
	c.t.Helper()
	r, err := http.NewRequestWithContext(c.t.Context(), method, c.origin+path, bytes.NewReader(body))
	must(c.t, err)
	r.Header.Set("Origin", c.origin)
	if c.csrf != "" {
		r.Header.Set("X-CSRF-Token", c.csrf)
	}
	for key, value := range headers {
		r.Header.Set(key, value)
	}
	res, err := c.client.Do(r)
	must(c.t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	must(c.t, err)
	if res.StatusCode != want || !bytes.Contains(data, []byte(contains)) {
		c.t.Fatalf("%s %s = %d %s; want %d and %q", method, path, res.StatusCode, data, want, contains)
	}
	if res.Header.Get("Content-Type") == "application/zip" {
		c.t.Logf("%s %s => %d compressed_bytes=%d sha256=%x", method, path, res.StatusCode, len(data), sha256.Sum256(data))
	} else if path != "/api/auth/login" {
		c.t.Logf("%s %s => %d %s", method, path, res.StatusCode, bytes.TrimSpace(data))
	}
	return data
}

func (c api) archive(id contract.FileID) string {
	c.t.Helper()
	data, err := json.Marshal(contract.CreateArchive{FileIDs: []contract.FileID{id}})
	must(c.t, err)
	r := c.request("POST", "/api/web/archives", data, map[string]string{
		"Content-Type": "application/json", "Idempotency-Key": core.NewID(),
	}, 202, "")
	status := readJSON[contract.ArchiveStatus](c.t, r)
	for i := 0; status.State != contract.ArchiveReady && i < 50; i++ {
		time.Sleep(50 * time.Millisecond)
		status = readJSON[contract.ArchiveStatus](c.t, c.do("GET", "/api/web/archives/"+status.ID, nil, 200, ""))
		if status.State == contract.ArchiveFailed || status.State == contract.ArchiveExpired {
			break
		}
	}
	if status.State != contract.ArchiveReady {
		c.t.Fatalf("archive never became ready: %+v", status)
	}
	payload := c.do("GET", status.DownloadURL, nil, 200, "")
	z, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	must(c.t, err)
	if len(z.File) != 1 || z.File[0].Name != "member.txt" {
		c.t.Fatalf("unexpected archive entries: %v", z.File)
	}
	file, err := z.File[0].Open()
	must(c.t, err)
	defer file.Close()
	b, err := io.ReadAll(file)
	must(c.t, err)
	if string(b) != "hello" {
		c.t.Fatalf("archived bytes = %q", b)
	}
	return status.DownloadURL
}

func (c api) createUpload(folder, name, payload string, want int) string {
	c.t.Helper()
	data, err := json.Marshal(contract.CreateUpload{
		FolderID: contract.FolderID(folder), Name: name, SizeBytes: int64(len(payload)), SHA256: sha256.Sum256([]byte(payload)), Conflict: contract.Fail,
	})
	must(c.t, err)
	response := c.request("POST", "/api/web/uploads", data, map[string]string{"Content-Type": "application/json", "Idempotency-Key": core.NewID()}, want, "")
	if want != 201 {
		return ""
	}
	return readJSON[contract.UploadStatus](c.t, response).ID
}

func (c api) prepareUpload(folder, name, payload string) string {
	c.t.Helper()
	id := c.createUpload(folder, name, payload, 201)
	c.request("PUT", "/api/web/uploads/"+id+"/parts/0", []byte(payload),
		map[string]string{"Content-Type": "application/octet-stream", "X-Part-SHA256": fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))}, 200, "")
	return id
}

func (c api) publish(folder, name, payload string, want int) contract.UploadReceipt {
	c.t.Helper()
	id := c.prepareUpload(folder, name, payload)
	contains := ""
	if want == 507 {
		contains = `"quota_exceeded"`
	}
	response := c.do("POST", "/api/web/uploads/"+id+"/complete", nil, want, contains)
	if want != 200 {
		return contract.UploadReceipt{}
	}
	receipt := readJSON[contract.UploadReceipt](c.t, response)
	if receipt.SizeBytes != int64(len(payload)) || receipt.SHA256 != sha256.Sum256([]byte(payload)) {
		c.t.Fatalf("wrong receipt size or digest: %+v", receipt)
	}
	return receipt
}

func readJSON[T any](t *testing.T, data []byte) (value T) {
	t.Helper()
	must(t, json.Unmarshal(data, &value))
	return
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
