package core_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
)

// Regression pins for "save to my drive" on a public link: a signed-in visitor
// who unlocked the link gets a metadata copy over the issuer's objects, with
// the destination grant, quota and keep-both naming enforced in one transaction.

// saveStart mounts the public share routes, the save among them, next to the
// PR-2 surface over the same fresh database, so one browser opens a link and
// saves it with the same cookies. The PR-2 server is left idle.
func saveStart(t *testing.T) pr2 {
	t.Helper()
	f := pr2Start(t)
	store := core.Store{Pool: f.pool, BrowserIdentity: true, LibraryMarks: true, PublicSharing: true}
	base, err := webbase.New(store, "pr2-fixture", "")
	must(t, err)
	catalog := store.Sharing()
	browser, err := sharing.NewBrowser(catalog.Links, sha256.Sum256([]byte("pr2 fixture ring")), false)
	must(t, err)
	base.SetSharing(browser, catalog)
	mux := http.NewServeMux()
	base.Register(mux, http.NotFoundHandler())
	browser.RegisterOwner(mux, base.AuthenticateDownload)
	browser.RegisterPublic(mux, nil)
	browser.RegisterPublicSave(mux, base.AuthenticateUpload, (core.ShareSave{Catalog: catalog}).Save)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	f.url = server.URL
	return f
}

// personal seeds a personal drive whose owner holds an owner grant.
func (f pr2) personal(name, owner string) (id, root string) {
	f.t.Helper()
	id, root = core.NewID(), core.NewID()
	must(f.t, pgx.BeginFunc(f.t.Context(), f.pool, func(tx pgx.Tx) error {
		for _, write := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO oxi_go.drives(id,root_id,name,kind,default_for) VALUES($1,$2,$3,'personal',$4)`, []any{id, root, name, owner}},
			{`INSERT INTO oxi_go.nodes(id,drive_id,kind,name,owner_id) VALUES($1,$2,'folder',$3,$4)`, []any{root, id, name, owner}},
			{`INSERT INTO oxi_go.grants(id,node_id,user_id,level,granted_by) VALUES($1,$2,$3,3,$3)`, []any{core.NewID(), root, owner}},
			{`INSERT INTO oxi_go.drive_quota(id) VALUES($1)`, []any{id}},
		} {
			if _, err := tx.Exec(f.t.Context(), write.sql, write.args...); err != nil {
				return err
			}
		}
		return nil
	}))
	return id, root
}

func (f pr2) share(c pr2Client, body map[string]any) sharing.Link {
	f.t.Helper()
	return decode[sharing.Link](f.t, c.call(http.MethodPost, "/api/shares", body, http.StatusCreated, ""))
}

// open lets a browser visit the link, which seats its ring.
func (c pr2Client) open(token string) {
	c.t.Helper()
	status, body := c.request(http.MethodGet, "/api/s/"+token, nil)
	if status != http.StatusOK {
		c.t.Fatalf("open => %d %s", status, body)
	}
}

func (c pr2Client) saveRaw(token, key string, body any, headers map[string]string) (int, []byte) {
	c.t.Helper()
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		must(c.t, err)
		input = bytes.NewReader(data)
	}
	r, err := http.NewRequestWithContext(c.t.Context(), http.MethodPost, c.url+"/api/s/"+token+"/save", input)
	must(c.t, err)
	r.Header.Set("Origin", c.url)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", key)
	if c.csrf != "" {
		r.Header.Set("X-CSRF-Token", c.csrf)
	}
	for name, value := range headers {
		r.Header.Set(name, value)
	}
	res, err := c.http.Do(r)
	must(c.t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	must(c.t, err)
	c.t.Logf("POST /api/s/%s/save => %d %s", token, res.StatusCode, bytes.TrimSpace(data))
	return res.StatusCode, data
}

func (c pr2Client) save(token, key string, body any, want int, contains string) sharing.SaveResult {
	c.t.Helper()
	status, data := c.saveRaw(token, key, body, nil)
	if status != want || !bytes.Contains(bytes.ReplaceAll(data, []byte(" "), nil), []byte(contains)) {
		for _, line := range c.failures() {
			c.t.Logf("server error: %s", line)
		}
		c.t.Fatalf("save => %d %s; want %d and %q", status, data, want, contains)
	}
	if want != http.StatusCreated && want != http.StatusOK {
		return sharing.SaveResult{}
	}
	return decode[sharing.SaveResult](c.t, data)
}

func (f pr2) objectOf(file string) string {
	f.t.Helper()
	return f.one(`SELECT backend||'/'||object_key::text FROM oxi_go.versions WHERE id=(SELECT current_version FROM oxi_go.nodes WHERE id=$1)`, file)
}

// childNames lists a folder's live children in byte order.
func (f pr2) childNames(parent string) string {
	f.t.Helper()
	return f.one(`SELECT coalesce(string_agg(name,',' ORDER BY name),'') FROM oxi_go.nodes WHERE parent_id=$1 AND NOT trashed`, parent)
}

func savedNames(result sharing.SaveResult) string {
	names := make([]string, 0, len(result.Items))
	for _, item := range result.Items {
		names = append(names, item.Type+":"+item.Name)
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

func savedIDs(result sharing.SaveResult) []string {
	ids := make([]string, 0, len(result.Items))
	for _, item := range result.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func TestShareSaveCopiesASingleFileWithoutMovingBytes(t *testing.T) {
	f := saveStart(t)
	owner := f.setup("pr4-owner")
	memberID := f.user("pr4-member")
	member := f.login("pr4-member")
	drive, root := f.personal("Personal", memberID)
	ownerDrive := f.one(`SELECT id FROM oxi_go.drives WHERE default_for=$1`, owner.id)
	ownerRoot := f.one(`SELECT root_id FROM oxi_go.drives WHERE id=$1`, ownerDrive)
	report := f.file(ownerRoot, ownerDrive, "报告.pdf", "application/pdf", owner.id)
	f.exec(`UPDATE oxi_go.objects SET size=4096 WHERE (backend,key)=(SELECT backend,object_key FROM oxi_go.versions WHERE file_id=$1)`, report)
	source, objects := f.objectOf(report), f.count(`SELECT count(*) FROM oxi_go.objects`)
	link := f.share(owner, map[string]any{"item_id": report, "item_type": "file"})
	member.open(link.Token)
	const key = "11111111-2222-4333-8444-555555555555"
	body := map[string]any{"target_folder_id": root}

	// The copy is a new file over the issuer's object; the destination drive
	// and the caller's account pay for a full logical copy, the issuer does not.
	issuerUsed := f.one(`SELECT used FROM oxi_go.drive_quota WHERE id=$1`, ownerDrive)
	result := member.save(link.Token, key, body, http.StatusCreated, `"saved_count":1`)
	if result.TargetFolderID != root || result.TargetDriveID != drive || result.SavedCount != 1 || len(result.Items) != 1 ||
		result.Items[0].Name != "报告.pdf" || result.Items[0].Type != "file" || result.Items[0].ID == report {
		t.Fatalf("save result = %+v", result)
	}
	if f.objectOf(result.Items[0].ID) != source || f.count(`SELECT count(*) FROM oxi_go.objects`) != objects {
		t.Fatal("the save moved bytes instead of referencing the issuer's object")
	}
	if used := f.one(`SELECT used FROM oxi_go.drive_quota WHERE id=$1`, drive); used != "4096" {
		t.Fatalf("drive quota used = %s, want 4096", used)
	}
	if used := f.one(`SELECT used FROM oxi_go.user_quota WHERE id=$1`, memberID); used != "4096" {
		t.Fatalf("user quota used = %s, want 4096", used)
	}
	if f.one(`SELECT used FROM oxi_go.drive_quota WHERE id=$1`, ownerDrive) != issuerUsed {
		t.Fatal("the save charged the issuer's drive")
	}
	if f.count(`SELECT count(*) FROM oxi_go.operation_events WHERE action='copied' AND operation_id=$1::uuid AND actor_id=$2 AND target_id=$3`,
		key, memberID, result.Items[0].ID) != 1 {
		t.Fatal("the save recorded no copied event under the idempotency key")
	}

	// A second save under a new key keeps both entries, named by the keep-both
	// convention the ordinary copy and upload use.
	again := member.save(link.Token, "66666666-7777-4888-9999-aaaaaaaaaaaa", body, http.StatusCreated, `"name":"报告(2).pdf"`)
	if again.SavedCount != 1 || f.childNames(root) != "报告 (2).pdf,报告.pdf" {
		t.Fatalf("keep-both copies = %+v, children %q", again, f.childNames(root))
	}

	// The same key replays the first result as 200 with no second copy; the
	// same key with another destination is a conflict.
	rows := f.count(`SELECT count(*) FROM oxi_go.nodes WHERE drive_id=$1`, drive)
	replay := member.save(link.Token, key, body, http.StatusOK, `"saved_count":1`)
	if replay.SavedCount != result.SavedCount || replay.Items[0].ID != result.Items[0].ID || replay.Items[0].Name != result.Items[0].Name {
		t.Fatalf("replay = %+v, want %+v", replay, result)
	}
	if f.count(`SELECT count(*) FROM oxi_go.nodes WHERE drive_id=$1`, drive) != rows {
		t.Fatal("the replay duplicated rows")
	}
	if f.count(`SELECT count(*) FROM oxi_go.operation_events WHERE action='copied' AND actor_id=$1`, memberID) != 2 {
		t.Fatal("the replay recorded another copied event")
	}
	spare := f.folder(root, drive, "Spare", memberID)
	member.save(link.Token, key, map[string]any{"target_folder_id": spare}, http.StatusConflict, `"idempotency_conflict"`)
	if f.count(`SELECT count(*) FROM oxi_go.nodes WHERE parent_id=$1`, spare) != 0 {
		t.Fatal("a conflicting replay wrote into the other folder")
	}
}

func TestShareSaveCopiesAFolderTreeOrASelection(t *testing.T) {
	f := saveStart(t)
	owner := f.setup("pr4-owner")
	memberID := f.user("pr4-member")
	member := f.login("pr4-member")
	drive, root := f.personal("Personal", memberID)
	ownerDrive := f.one(`SELECT id FROM oxi_go.drives WHERE default_for=$1`, owner.id)
	ownerRoot := f.one(`SELECT root_id FROM oxi_go.drives WHERE id=$1`, ownerDrive)
	project := f.folder(ownerRoot, ownerDrive, "项目资料", owner.id)
	contracts := f.folder(project, ownerDrive, "合同", owner.id)
	lease := f.file(contracts, ownerDrive, "lease.txt", "text/plain", owner.id)
	notes := f.file(project, ownerDrive, "notes.txt", "text/plain", owner.id)
	stale := f.file(project, ownerDrive, "旧.txt", "text/plain", owner.id)
	outside := f.file(ownerRoot, ownerDrive, "private.txt", "text/plain", owner.id)
	f.trash(stale, true)
	link := f.share(owner, map[string]any{"item_id": project, "item_type": "folder"})
	member.open(link.Token)
	body := map[string]any{"target_folder_id": root}

	// The whole tree lands with its shape; a trashed child is left behind.
	saved := member.save(link.Token, "11111111-2222-4333-8444-555555555555", body, http.StatusCreated, `"type":"folder"`)
	if saved.SavedCount != 1 || saved.Items[0].Name != "项目资料" || saved.Items[0].Type != "folder" {
		t.Fatalf("folder save = %+v", saved)
	}
	copied := saved.Items[0].ID
	if names := f.childNames(copied); names != "notes.txt,合同" {
		t.Fatalf("copied children = %q, want the live subtree only", names)
	}
	inner := f.one(`SELECT id FROM oxi_go.nodes WHERE parent_id=$1 AND name='合同'`, copied)
	if names := f.childNames(inner); names != "lease.txt" {
		t.Fatalf("nested children = %q", names)
	}
	if f.objectOf(f.one(`SELECT id FROM oxi_go.nodes WHERE parent_id=$1 AND name='notes.txt'`, copied)) != f.objectOf(notes) {
		t.Fatal("a nested file did not reference the issuer's object")
	}

	// A selection saves exactly the named entries, and refuses anything that
	// is not live inside the shared folder. A file selected next to the folder
	// holding it lands twice, as a whole copy of each.
	picked := member.save(link.Token, "22222222-3333-4444-8555-666666666666",
		map[string]any{"target_folder_id": root, "item_ids": []string{contracts, lease}}, http.StatusCreated, `"saved_count":2`)
	if savedNames(picked) != "file:lease.txt,folder:合同" || slices.Contains(savedIDs(picked), lease) || slices.Contains(savedIDs(picked), contracts) {
		t.Fatalf("selection = %+v", picked)
	}
	for _, item := range picked.Items {
		if item.Type == "folder" && f.childNames(item.ID) != "lease.txt" {
			t.Fatalf("selected folder children = %q", f.childNames(item.ID))
		}
	}
	// 4: notes.txt and lease.txt from the whole-tree save, then lease.txt
	// again inside the selected folder and once more at the top level.
	if used := f.one(`SELECT used FROM oxi_go.drive_quota WHERE id=$1`, drive); used != "4" {
		t.Fatalf("drive quota used = %s, want the four live copies", used)
	}
	for name, id := range map[string]string{"outside the share": outside, "trashed": stale, "the shared folder's parent": ownerRoot} {
		member.save(link.Token, core.NewID(), map[string]any{"target_folder_id": root, "item_ids": []string{id}}, http.StatusNotFound, `"not_found"`)
		t.Logf("%s refused", name)
	}
	member.save(link.Token, core.NewID(), map[string]any{"target_folder_id": root, "item_ids": []string{lease, outside}}, http.StatusNotFound, `"not_found"`)
	if f.count(`SELECT count(*) FROM oxi_go.file_copy_receipts WHERE actor_id=$1`, memberID) != 2 {
		t.Fatal("a refused selection left a receipt")
	}

	// Depth and width are bounded: 34 levels under the root, or 2,001
	// children, refuse the whole save instead of walking further.
	deep := f.folder(ownerRoot, ownerDrive, "deep", owner.id)
	f.exec(`WITH RECURSIVE chain(id,parent,n) AS (SELECT gen_random_uuid(),$1::uuid,1
	  UNION ALL SELECT gen_random_uuid(),id,n+1 FROM chain WHERE n<34)
	  INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id) SELECT id,$2,parent,'folder','level'||n,$3 FROM chain`, deep, ownerDrive, owner.id)
	deepLink := f.share(owner, map[string]any{"item_id": deep, "item_type": "folder"})
	member.open(deepLink.Token)
	member.save(deepLink.Token, core.NewID(), body, http.StatusUnprocessableEntity, `"limit_exceeded"`)
	wide := f.folder(ownerRoot, ownerDrive, "wide", owner.id)
	f.exec(`INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id)
	  SELECT gen_random_uuid(),$2,$1,'folder','child'||n,$3 FROM generate_series(1,2001) n`, wide, ownerDrive, owner.id)
	wideLink := f.share(owner, map[string]any{"item_id": wide, "item_type": "folder"})
	member.open(wideLink.Token)
	member.save(wideLink.Token, core.NewID(), body, http.StatusUnprocessableEntity, `"limit_exceeded"`)
	if f.count(`SELECT count(*) FROM oxi_go.nodes WHERE drive_id=$1 AND (name IN ('deep','wide') OR name LIKE 'level%' OR name LIKE 'child%')`, drive) != 0 {
		t.Fatal("an oversized save left rows behind")
	}
}

func TestShareSaveRefusesWhatItMust(t *testing.T) {
	f := saveStart(t)
	owner := f.setup("pr4-owner")
	memberID := f.user("pr4-member")
	member := f.login("pr4-member")
	otherID := f.user("pr4-other")
	other := f.login("pr4-other")
	drive, root := f.personal("Personal", memberID)
	ownerDrive := f.one(`SELECT id FROM oxi_go.drives WHERE default_for=$1`, owner.id)
	ownerRoot := f.one(`SELECT root_id FROM oxi_go.drives WHERE id=$1`, ownerDrive)
	notes := f.file(ownerRoot, ownerDrive, "notes.txt", "text/plain", owner.id)
	box := f.folder(ownerRoot, ownerDrive, "收集箱", owner.id)
	body := func(target string) map[string]any { return map[string]any{"target_folder_id": target} }
	const key = "11111111-2222-4333-8444-555555555555"

	// A collection box, a preview-only link, an expired link and a revoked one
	// each refuse with the status the page already uses for them.
	collection := f.share(owner, map[string]any{"item_id": box, "item_type": "folder", "mode": "upload_only", "password": "secret"})
	member.call(http.MethodPost, "/api/s/"+collection.Token+"/verify", map[string]string{"password": "secret"}, http.StatusOK, "")
	member.save(collection.Token, key, body(root), http.StatusForbidden, `"forbidden"`)
	preview := f.share(owner, map[string]any{"item_id": notes, "item_type": "file", "preview_only": true})
	member.open(preview.Token)
	member.save(preview.Token, key, body(root), http.StatusForbidden, `"forbidden"`)
	expired := f.share(owner, map[string]any{"item_id": notes, "item_type": "file"})
	member.open(expired.Token)
	f.exec(`UPDATE oxi_go.public_links SET expires_at=clock_timestamp()-interval '1 hour' WHERE id=$1`, expired.ID)
	member.save(expired.Token, key, body(root), http.StatusGone, `"Expired"`)
	revoked := f.share(owner, map[string]any{"item_id": notes, "item_type": "file"})
	member.open(revoked.Token)
	owner.call(http.MethodDelete, "/api/shares/"+revoked.ID, nil, http.StatusNoContent, "")
	member.save(revoked.Token, key, body(root), http.StatusNotFound, `"not_found"`)

	// Both credentials are required: a ring seat without a session is 401, a
	// session without a ring seat is 404, and the session's CSRF and origin
	// checks run before the ring is read.
	link := f.share(owner, map[string]any{"item_id": notes, "item_type": "file"})
	anonymous := pr2Client{t: t, url: f.url, http: &http.Client{Timeout: 15 * time.Second}}
	anonymous.open(link.Token)
	anonymous.save(link.Token, key, body(root), http.StatusUnauthorized, `"unauthenticated"`)
	other.save(link.Token, key, body(root), http.StatusNotFound, `"not_found"`)
	member.open(link.Token)
	noCsrf := member
	noCsrf.csrf = ""
	if status, _ := noCsrf.saveRaw(link.Token, key, body(root), nil); status != http.StatusForbidden {
		t.Fatalf("missing csrf => %d, want 403", status)
	}
	if status, _ := member.saveRaw(link.Token, key, body(root), map[string]string{"Origin": "https://evil.example"}); status != http.StatusForbidden {
		t.Fatalf("cross-origin => %d, want 403", status)
	}
	for name, input := range map[string]map[string]any{"no destination": {}, "unknown field": {"target_folder_id": root, "folder_id": root}} {
		member.save(link.Token, key, input, http.StatusBadRequest, `"invalid_request"`)
		t.Logf("%s refused", name)
	}
	if status, data := member.saveRaw(link.Token, "not-a-key", body(root), nil); status != http.StatusBadRequest {
		t.Fatalf("bad key => %d %s, want 400", status, data)
	}
	if f.count(`SELECT count(*) FROM oxi_go.nodes WHERE drive_id=$1`, drive) != 1 {
		t.Fatal("a refused save wrote into the member's drive")
	}

	// The destination must be a live folder the caller can write to. A folder
	// the caller cannot even see reads as absent, one they can only read as
	// forbidden, and a file is no destination at all.
	member.save(link.Token, key, body(ownerRoot), http.StatusNotFound, `"not_found"`)
	readOnly := f.folder(ownerRoot, ownerDrive, "ReadOnly", owner.id)
	f.grant(readOnly, "user", memberID, 1, owner.id, nil)
	member.save(link.Token, key, body(readOnly), http.StatusForbidden, `"forbidden"`)
	_, otherRoot := f.personal("Other", otherID)
	member.save(link.Token, key, body(otherRoot), http.StatusNotFound, `"not_found"`)
	member.save(link.Token, key, body(notes), http.StatusNotFound, `"not_found"`)
	trashed := f.folder(root, drive, "Trashed", memberID)
	f.trash(trashed, true)
	member.save(link.Token, key, body(trashed), http.StatusNotFound, `"not_found"`)

	// The destination drive's quota, and the caller's own, bound the copy.
	big := f.file(ownerRoot, ownerDrive, "big.bin", "application/octet-stream", owner.id)
	f.exec(`UPDATE oxi_go.objects SET size=1024 WHERE (backend,key)=(SELECT backend,object_key FROM oxi_go.versions WHERE file_id=$1)`, big)
	bigLink := f.share(owner, map[string]any{"item_id": big, "item_type": "file"})
	member.open(bigLink.Token)
	f.exec(`UPDATE oxi_go.drive_quota SET quota=512 WHERE id=$1`, drive)
	member.save(bigLink.Token, key, body(root), http.StatusInsufficientStorage, `"quota_exceeded"`)
	f.exec(`UPDATE oxi_go.drive_quota SET quota=1099511627776 WHERE id=$1`, drive)
	f.exec(`UPDATE oxi_go.user_quota SET quota=512 WHERE id=$1`, memberID)
	member.save(bigLink.Token, key, body(root), http.StatusInsufficientStorage, `"quota_exceeded"`)
	f.exec(`UPDATE oxi_go.user_quota SET quota=1099511627776 WHERE id=$1`, memberID)
	saved := member.save(bigLink.Token, key, body(root), http.StatusCreated, `"name":"big.bin"`)
	if f.objectOf(saved.Items[0].ID) != f.objectOf(big) {
		t.Fatal("the quota-bound save did not reference the issuer's object")
	}

	// Saving a shared folder into a folder inside itself would recurse; the
	// issuer, who can write there, is told so rather than copied.
	inner := f.folder(box, ownerDrive, "inner", owner.id)
	selfLink := f.share(owner, map[string]any{"item_id": box, "item_type": "folder"})
	owner.open(selfLink.Token)
	owner.save(selfLink.Token, key, body(inner), http.StatusConflict, `"folder_contains_itself"`)
	if f.count(`SELECT count(*) FROM oxi_go.nodes WHERE parent_id=$1`, inner) != 0 {
		t.Fatal("a self-nested save wrote rows")
	}
}
