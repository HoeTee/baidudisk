package fileops_test

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/fileops"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/jackc/pgx/v5"
)

type drive struct {
	ID   string `json:"id"`
	Root string `json:"root_folder_id"`
}

type failures struct {
	Failed []struct {
		ID   string `json:"id"`
		Kind string `json:"error_type"`
	} `json:"failed"`
	Successful []any `json:"successful"`
}

type trashPage struct {
	Items []struct {
		Resource core.Item `json:"resource"`
		Kind     string    `json:"resource_type"`
		Drive    string    `json:"drive_id"`
		Tag      string    `json:"trash_etag"`
	} `json:"items"`
	Next string `json:"next_cursor"`
}

func TestFileOpsPostgresHTTP(t *testing.T) {
	f := start(t)
	ctx := t.Context()
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := f.pool.Exec(ctx, q, args...)
		must(t, err)
	}
	number := func(q string, args ...any) int64 {
		t.Helper()
		var n int64
		must(t, f.pool.QueryRow(ctx, q, args...).Scan(&n))
		return n
	}
	owner, member, off := browser(t, f.enabled), browser(t, f.enabled), browser(t, f.off)
	password := "fixture-password-r3n"
	ownerCreds := map[string]string{"username": "r3n-owner", "email": "r3n-owner@example.invalid", "password": password}
	who := parse[core.User](t, owner.call(t, "POST", "/api/setup", ownerCreds, 201))
	owner.call(t, "POST", "/api/auth/login", ownerCreds, 200)
	off.call(t, "POST", "/api/auth/login", ownerCreds, 200)
	for _, path := range []string{"/api/files", "/api/trash/resources"} {
		off.call(t, "GET", path, nil, 404)
	}
	off.call(t, "POST", "/api/batch/files/copy", map[string]any{"file_ids": []string{core.NewID()}}, 404)
	off.call(t, "DELETE", "/api/trash/empty", nil, 404)
	off.call(t, "GET", "/ready", nil, 200)
	owner.call(t, "GET", "/ready", nil, 200)
	owner.call(t, "POST", "/api/batch/files/get", map[string]any{"file_ids": []string{core.NewID()}}, 404)
	owner.call(t, "POST", "/api/batch/folders/move", map[string]any{"folder_ids": []string{core.NewID()}}, 404)
	t.Log("disabled route control and SDK-only route exclusion passed")

	memberID := core.NewID()
	exec(`INSERT INTO oxi_go.users(id,username,email,password,role)
		VALUES($1,'r3n-member','r3n-member@example.invalid',$2,'user')`, memberID, core.HashPassword(password, nil))
	exec(`INSERT INTO oxi_go.user_quota(id) VALUES($1)`, memberID)
	member.call(t, "POST", "/api/auth/login", map[string]string{"username": "r3n-member", "password": password}, 200)
	subject := team.Subject{Type: "user", ID: memberID}
	newDrive := func(name string) drive {
		t.Helper()
		input := team.DriveInput{Kind: "shared", Name: name, Owner: team.Subject{Type: "user", ID: who.ID}}
		d := parse[drive](t, owner.call(t, "POST", "/api/drives", input, 201))
		owner.call(t, "POST", "/api/admin/drives/"+d.ID+"/members",
			team.GrantInput{Subject: subject, Role: "editor"}, 201)
		return d
	}
	src, dst := newDrive("R3N Source"), newDrive("R3N Destination")
	shelf := owner.folder(t, src.Root, "Shelf")
	tree := owner.folder(t, shelf, "Tree")
	child := owner.folder(t, tree, "Child")
	landing := owner.folder(t, dst.Root, "Landing")
	later := owner.folder(t, dst.Root, "Later")
	const name, old, current = "café.txt", "original immutable bytes", "changed\x00bytes"
	first := owner.publish(t, child, name, old, contract.UploadReceipt{})
	head := owner.publish(t, child, name, current, first)
	empty := owner.publish(t, child, "zero.txt", "", contract.UploadReceipt{})
	id := string(head.File.ID)
	file := "/api/files/" + id
	version := file + "/versions/" + string(first.VersionID) + "/content"
	quota := func(driveID string, want int64) {
		t.Helper()
		if n := number("SELECT used FROM oxi_go.drive_quota WHERE id=$1", driveID); n != want {
			t.Fatalf("drive %s charges %d, want %d", driveID, n, want)
		}
	}
	actorQuota := func(want int64) {
		t.Helper()
		if n := number("SELECT used FROM oxi_go.user_quota WHERE id=$1", who.ID); n != want {
			t.Fatalf("actor charges %d, want %d", n, want)
		}
	}
	amount := int64(len(current))
	quota(src.ID, amount)
	quota(dst.ID, 0)
	actorQuota(amount)
	collision := owner.folder(t, child, "Taken")
	renamed := owner.call(t, "PUT", file+"/rename", map[string]string{"name": "Taken"}, 409)
	if parse[map[string]string](t, renamed)["error_type"] != "AlreadyExists" {
		t.Fatal("rename collision did not preserve the browser error type")
	}
	owner.call(t, "PUT", "/api/folders/"+collision+"/rename", map[string]string{"name": "cafe\u0301.txt"}, 409)
	csrf, err := owner.request("PUT", file+"/rename", map[string]string{"name": "invalid"}, map[string]string{"X-CSRF-Token": ""})
	must(t, err)
	csrf.check(t, 403)
	owner.call(t, "PUT", file+"/rename", map[string]string{"name": "cafe\u0301.txt"}, 200)
	owner.call(t, "PUT", "/api/folders/"+tree+"/move", map[string]string{"parent_id": child}, 400)
	inSrc := owner.folder(t, src.Root, "Other")
	owner.call(t, "PUT", "/api/folders/"+tree+"/move", map[string]string{"parent_id": inSrc}, 200)
	if got := parse[core.ChangedFile](t, owner.call(t, "GET", file+"?metadata=true", nil, 200)); got.ID != id || got.FolderID != child || got.VersionID != string(head.VersionID) {
		t.Fatalf("nested move changed descendant identity or revision %+v", got)
	}
	const list = "/api/files?folder_id="
	page := owner.call(t, "GET", list+child, nil, 200)
	files := parse[[]core.ChangedFile](t, page)
	if len(files) != 2 || files[0].ID != id || files[0].Path != "/Other/Tree/Child/"+name || files[1].Size != 0 {
		t.Fatalf("unexpected file listing %+v", files)
	}
	tag := page.header.Get("ETag")
	cond, err := owner.request("GET", list+child, nil, map[string]string{"If-None-Match": tag})
	must(t, err)
	cond.check(t, 304)
	t.Log("NFC cross-kind conflicts, CSRF, nested move, cycle, and conditional live listing passed")

	copyPath := "/api/batch/folders/copy"
	copyTree := func(actor client, destination, key string, status int) reply {
		t.Helper()
		r, err := actor.request("POST", copyPath, map[string]any{
			"folder_ids": []string{tree, core.NewID()}, "target_folder_id": destination,
		}, map[string]string{"Idempotency-Key": key})
		must(t, err)
		r.check(t, status)
		return r
	}
	move := func(actor client, parent string, status int) {
		t.Helper()
		actor.call(t, "PUT", "/api/folders/"+tree+"/move", map[string]string{"parent_id": parent}, status)
	}
	membership := func(d drive, grant bool) {
		t.Helper()
		base := "/api/admin/drives/" + d.ID + "/members"
		if grant {
			owner.call(t, "POST", base, team.GrantInput{Subject: subject, Role: "editor"}, 201)
		} else {
			owner.call(t, "DELETE", base+"/user/"+memberID, nil, 204)
		}
	}
	membership(src, false)
	member.call(t, "GET", list+child, nil, 404)
	move(member, landing, 404)
	copyTree(member, landing, core.NewID(), 404)
	membership(src, true)
	membership(dst, false)
	move(member, landing, 404)
	copyTree(member, landing, core.NewID(), 404)
	membership(dst, true)
	hidden := owner.folder(t, tree, "Independently trashed")
	owner.call(t, "DELETE", "/api/folders/"+hidden, nil, 204)
	move(owner, later, 409)
	key := core.NewID()
	mixed := parse[struct {
		Successful []fileops.FolderCopy `json:"successful"`
		Failed     []map[string]string  `json:"failed"`
	}](t, copyTree(owner, landing, key, 206))
	if len(mixed.Successful) != 1 || len(mixed.Failed) != 1 || mixed.Failed[0]["error_type"] != "NotFound" {
		t.Fatalf("mixed batch response %+v", mixed)
	}
	copied := mixed.Successful[0]
	if copied.RootID == tree || copied.Files != 2 || copied.Folders != 3 {
		t.Fatalf("recursive copy response %+v", copied)
	}
	if replay := parse[struct {
		Successful []fileops.FolderCopy `json:"successful"`
	}](t, copyTree(owner, landing, key, 206)); len(replay.Successful) != 1 || replay.Successful[0] != copied {
		t.Fatalf("replay changed copy identity %+v", replay)
	}
	quota(src.ID, amount)
	quota(dst.ID, amount)
	actorQuota(2 * amount)
	var copiedFile, copiedVersion string
	must(t, f.pool.QueryRow(ctx, `SELECT f.id,f.current_version FROM oxi_go.nodes f
		JOIN oxi_go.nodes p ON p.id=f.parent_id WHERE p.parent_id=$1 AND f.name=$2`, copied.RootID, name).Scan(&copiedFile, &copiedVersion))
	if copiedFile == id || copiedVersion == string(head.VersionID) {
		t.Fatal("copied file must have distinct identity and head version")
	}
	owner.call(t, "DELETE", "/api/trash/"+hidden, nil, 200)
	directGrant := core.NewID()
	exec(`INSERT INTO oxi_go.grants(id,node_id,user_id,level) VALUES($1,$2,$3,1)`, directGrant, id, memberID)
	move(owner, later, 409)
	exec(`DELETE FROM oxi_go.grants WHERE id=$1`, directGrant)
	owner.call(t, "PATCH", "/api/drives/"+dst.ID+"/quota", map[string]int64{"quota_bytes": amount}, 200)
	move(owner, later, 507)
	quota(dst.ID, amount)
	actorQuota(2 * amount)
	owner.call(t, "PATCH", "/api/drives/"+dst.ID+"/quota", map[string]int64{"quota_bytes": amount * 4}, 200)
	move(owner, later, 200)
	move(owner, later, 200)
	quota(src.ID, 0)
	quota(dst.ID, amount*2)
	actorQuota(2 * amount)
	for path, want := range map[string]string{file + "?original=true": current, version: old, "/api/files/" + copiedFile + "?original=true": current, "/api/files/" + string(empty.File.ID) + "?original=true": ""} {
		r := owner.call(t, "GET", path, nil, 200)
		if string(r.body) != want {
			t.Fatalf("original %s changed bytes %q", path, r.body)
		}
	}
	t.Log("source and destination revocation, recursive copy/replay, cross-drive move and exact quotas, retained and original bytes passed")

	owner.call(t, "DELETE", "/api/folders/"+tree, nil, 204)
	quota(dst.ID, amount*2)
	actorQuota(2 * amount)
	for _, path := range []string{file + "?original=true", version, list + child, "/api/folders/" + child + "/resources"} {
		owner.call(t, "GET", path, nil, 404)
	}
	trash := "/api/trash/resources?order_by=expires_at&limit=1"
	trashID := parse[trashPage](t, owner.call(t, "GET", trash, nil, 200)).Items[0].Resource.ID
	if trashID != tree {
		t.Fatal("list must return the actual browser entry ID")
	}
	duplicate := owner.folder(t, later, "Tree")
	owner.call(t, "POST", "/api/trash/"+trashID+"/restore", map[string]any{}, 409)
	batch := parse[failures](t, owner.call(t, "POST", "/api/batch/trash", map[string]any{
		"file_ids": []string{id, core.NewID()}, "folder_ids": []string{duplicate},
	}, 206))
	if len(batch.Failed) != 2 || len(batch.Successful) != 1 || batch.Successful[0] != duplicate {
		t.Fatalf("unexpected mixed trash batch %+v", batch)
	}
	trashFirst := parse[trashPage](t, owner.call(t, "GET", trash, nil, 200))
	if len(trashFirst.Items) != 1 || trashFirst.Next == "" {
		t.Fatal("trash listing did not paginate")
	}
	trashNext := parse[trashPage](t, owner.call(t, "GET", trash+"&cursor="+trashFirst.Next, nil, 200))
	if len(trashNext.Items) != 1 || trashNext.Items[0].Resource.ID == trashFirst.Items[0].Resource.ID {
		t.Fatal("trash cursor overlapped the preceding page")
	}
	for _, order := range []string{"trashed_at", "name", "type", "size"} {
		path := "/api/trash/resources?order_by=" + order + "&resource_types=folder&reverse=true&limit=1"
		first := parse[trashPage](t, owner.call(t, "GET", path, nil, 200))
		next := parse[trashPage](t, owner.call(t, "GET", path+"&cursor="+first.Next, nil, 200))
		if len(first.Items) != 1 || len(next.Items) != 1 || first.Items[0].Resource.ID == next.Items[0].Resource.ID {
			t.Fatalf("trash pagination failed for %s", order)
		}
	}
	member.call(t, "POST", "/api/trash/"+trashID+"/restore", map[string]any{}, 403)
	results := make(chan int, 2)
	for range 2 {
		go func() {
			res, err := owner.request("POST", "/api/trash/"+trashID+"/restore", map[string]any{}, nil)
			if err != nil {
				results <- 0
				return
			}
			results <- res.status
		}()
	}
	if a, b := <-results, <-results; a+b != 200+404 || a == b {
		t.Fatalf("concurrent restore responses %d and %d", a, b)
	}
	owner.call(t, "GET", file+"?original=true", nil, 200)
	quota(dst.ID, amount*2)
	t.Log("inherited hiding, stable trash IDs, conflicting and concurrent restore, and mixed trash passed")

	// A retry issued for a previous trash episode must leave the newly
	// trashed item recoverable when the browser sends the displayed ETag.
	// Force the integrated event append to fail after mutations, then verify
	// the transaction rolls back the namespace change and the quota charge.
	var previousTag string
	for _, item := range []trashPage{trashFirst, trashNext} {
		if item.Items[0].Resource.ID == tree {
			previousTag = item.Items[0].Tag
		}
	}
	owner.call(t, "DELETE", "/api/folders/"+tree, nil, 204)
	stale, err := owner.request("DELETE", "/api/trash/"+tree, nil, map[string]string{"If-Match": previousTag})
	must(t, err)
	stale.check(t, 412)
	exec(`ALTER TABLE oxi_go.operation_events ADD CONSTRAINT r3n_fixture_fail_purge CHECK (action<>'purged') NOT VALID`)
	owner.call(t, "DELETE", "/api/trash/"+tree, nil, 503)
	quota(dst.ID, amount*2)
	actorQuota(2 * amount)
	exec(`ALTER TABLE oxi_go.operation_events DROP CONSTRAINT r3n_fixture_fail_purge`)
	var oldRef, currentRef contract.ObjectRef
	for revision, ref := range map[contract.VersionID]*contract.ObjectRef{first.VersionID: &oldRef, head.VersionID: &currentRef} {
		must(t, f.pool.QueryRow(ctx, "SELECT backend,object_key FROM oxi_go.versions WHERE id=$1", revision).Scan(&ref.Backend, &ref.Key))
	}
	// Repin an actual historical original before trash and check reclamation
	// while the stream holds that generation independently of catalog rows.
	owner.call(t, "POST", "/api/trash/"+tree+"/restore", map[string]any{}, 200)
	principal := contract.Principal{UserID: contract.UserID(who.ID), Kind: contract.InternalUser}
	must(t, f.pool.QueryRow(ctx, "SELECT id FROM oxi_go.sessions WHERE user_id=$1 ORDER BY id LIMIT 1", who.ID).Scan(&principal.SessionID))
	pin := core.NewID()
	must(t, pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		_, _, err := f.store.CaptureHistoricalOriginal(ctx, tx, principal, head.File.ID, first.VersionID, pin)
		return err
	}))
	owner.call(t, "DELETE", "/api/folders/"+tree, nil, 204)
	member.call(t, "DELETE", "/api/trash/drive/"+dst.ID, nil, 403)
	owner.call(t, "DELETE", "/api/trash/"+tree, nil, 200)
	owner.call(t, "DELETE", "/api/trash/"+tree, nil, 404)
	quota(dst.ID, amount)
	actorQuota(amount)
	if versions := number("SELECT count(*) FROM oxi_go.versions WHERE file_id=$1", id); versions != 0 {
		t.Fatalf("purge retained %d version rows", versions)
	}
	stream, err := f.objects.Open(ctx, oldRef)
	must(t, err)
	payload, err := io.ReadAll(stream)
	must(t, err)
	must(t, stream.Close())
	if string(payload) != old {
		t.Fatal("trash handler changed physical data")
	}
	must(t, f.store.Collect(ctx, f.objects, 100))
	stream, err = f.objects.Open(ctx, oldRef)
	must(t, err)
	must(t, stream.Close())
	must(t, pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error { return f.store.ReleaseOriginal(ctx, tx, pin) }))
	must(t, f.store.Collect(ctx, f.objects, 100))
	if _, err := f.objects.Open(ctx, oldRef); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected historical object to be collected after purge, got %v", err)
	}
	stream, err = f.objects.Open(ctx, currentRef)
	must(t, err)
	must(t, stream.Close())
	owner.call(t, "GET", "/api/files/"+copiedFile+"?original=true", nil, 200)
	// Replaying a completed bulk-empty intent must leave later trash alone.
	bulkKey := core.NewID()
	drain := func() {
		t.Helper()
		r, err := owner.request("DELETE", "/api/trash/drive/"+dst.ID, nil, map[string]string{"Idempotency-Key": bulkKey})
		must(t, err)
		r.check(t, 200)
	}
	drain()
	late := owner.folder(t, dst.Root, "arrived after empty")
	owner.call(t, "DELETE", "/api/folders/"+late, nil, 204)
	drain()
	if page := parse[trashPage](t, owner.call(t, "GET", trash, nil, 200)); len(page.Items) != 1 || page.Items[0].Resource.ID != late {
		t.Fatal("completed empty request affected later trash")
	}
	owner.call(t, "DELETE", "/api/trash/empty", nil, 200)
	for action, want := range map[string]int64{"moved": 2, "trashed": 3, "restored": 2, "purged": 1} {
		if got := number("SELECT count(*) FROM oxi_go.operation_events WHERE target_id=$1 AND action=$2", tree, action); got != want {
			t.Fatalf("%s events: %d, expected %d", action, got, want)
		}
	}
	if got := number("SELECT count(*) FROM oxi_go.operation_events WHERE target_id=$1 AND action='copied' AND operation_id=$2", copied.RootID, key); got != 1 {
		t.Fatalf("copy replay created %d events", got)
	}
	if body := owner.call(t, "GET", trash, nil, 200).body; !strings.Contains(string(body), `"items":[]`) {
		t.Fatalf("trash should be empty, got %s", body)
	}
	t.Log("commit rollback, purge retry, reference-only release, shared collection and deduplicated events passed")

	// Files uses a different move field and expects file DTOs from batch copy.
	// Move the copy between drives without changing its identity or revision.
	copiedPath := "/api/files/" + copiedFile
	movedFile := parse[core.ChangedFile](t, owner.call(t, "PUT", copiedPath+"/move", map[string]string{"folder_id": inSrc}, 200))
	if movedFile.ID != copiedFile || movedFile.VersionID != copiedVersion || movedFile.FolderID != inSrc {
		t.Fatalf("file move response %+v", movedFile)
	}
	copyFiles := "/api/batch/files/copy"
	owner.call(t, "POST", copyFiles, map[string]any{"file_ids": []string{copiedFile}, "target_folder_id": nil}, 409)
	fresh := parse[struct {
		Successful []core.ChangedFile `json:"successful"`
	}](t, owner.call(t, "POST", copyFiles, map[string]any{"file_ids": []string{copiedFile}, "target_folder_id": landing}, 200)).Successful[0]
	if fresh.ID == copiedFile || fresh.VersionID == copiedVersion || fresh.FolderID != landing || fresh.Path != "/Landing/"+name {
		t.Fatalf("file copy response %+v", fresh)
	}
	quota(src.ID, amount)
	quota(dst.ID, amount)
	actorQuota(amount * 2)
	owner.call(t, "DELETE", copiedPath, nil, 204)
	entry := parse[trashPage](t, owner.call(t, "GET", trash, nil, 200)).Items[0]
	if entry.Kind != "file" || entry.Resource.ID != copiedFile {
		t.Fatal("file trash entry uses the wrong browser ID")
	}
	r, err := owner.request("POST", "/api/trash/"+copiedFile+"/restore", map[string]any{}, map[string]string{"If-Match": entry.Tag})
	must(t, err)
	r.check(t, 200)
	t.Log("per-file move, per-file copy DTO, null copy destination, file trash, and conditional restore passed")
}
