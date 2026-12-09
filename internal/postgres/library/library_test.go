package library_test

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/library"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
)

type resultPage struct {
	Items []struct {
		Kind      string           `json:"resource_type"`
		Resource  core.ChangedFile `json:"resource"`
		Favorited *time.Time       `json:"favorited_at"`
		Accessed  *time.Time       `json:"accessed_at"`
		Meta      struct {
			Via string `json:"via"`
		} `json:"meta"`
	} `json:"items"`
	Next  *string `json:"next_cursor"`
	Total *int    `json:"total"`
}

func (a client) page(t *testing.T, path string) resultPage {
	t.Helper()
	return parse[resultPage](t, a.call(t, "GET", path, nil, 200))
}

func ids(t *testing.T, p resultPage, expected ...string) {
	t.Helper()
	if p.Items == nil || len(p.Items) != len(expected) {
		t.Fatalf("page has %d results, expected %v: %+v", len(p.Items), expected, p.Items)
	}
	for i, item := range p.Items {
		if item.Resource.ID != expected[i] || item.Kind != item.Resource.Kind {
			t.Fatalf("resource %d: %+v, wanted %s", i, item, expected[i])
		}
	}
}

func setup(t *testing.T, f fixture) (owner, member client, ownerID, memberID string) {
	t.Helper()
	owner, member = browser(t, f.enabled), browser(t, f.enabled)
	password := "fixture-password-r3q"
	creds := map[string]string{"username": "r3q-owner", "email": "r3q-owner@example.invalid", "password": password}
	ownerID = parse[core.User](t, owner.call(t, "POST", "/api/setup", creds, 201)).ID
	for _, client := range []client{owner, browser(t, f.off), browser(t, f.metadataOnly)} {
		client.call(t, "POST", "/api/auth/login", creds, 200)
		if client.server == f.off {
			client.call(t, "GET", "/api/search?query=anything", nil, 404)
			client.call(t, "GET", "/api/search/suggest?query=anything", nil, 404)
			client.call(t, "GET", "/api/recent/resources", nil, 200)
		}
	}
	memberID = core.NewID()
	_, err := f.pool.Exec(t.Context(), `INSERT INTO oxi_go.users(id,username,email,password,role)
	 VALUES($1,'r3q-member','r3q-member@example.invalid',$2,'user')`, memberID, core.HashPassword(password, nil))
	must(t, err)
	_, err = f.pool.Exec(t.Context(), `INSERT INTO oxi_go.user_quota(id) VALUES($1)`, memberID)
	must(t, err)
	member.call(t, "POST", "/api/auth/login", map[string]string{"username": "r3q-member", "password": password}, 200)
	return
}

type drive struct {
	ID   string `json:"id"`
	Root string `json:"root_folder_id"`
}

func TestLibraryPostgresHTTP(t *testing.T) {
	f := start(t, true)
	owner, member, ownerID, memberID := setup(t, f)
	ctx := t.Context()
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := f.pool.Exec(ctx, q, args...)
		must(t, err)
	}
	newDrive := func(name string) drive {
		t.Helper()
		return parse[drive](t, owner.call(t, "POST", "/api/drives", team.DriveInput{Kind: "shared", Name: name,
			Owner: team.Subject{Type: "user", ID: ownerID}}, 201))
	}
	first, second := newDrive("Library One"), newDrive("Library Two")
	shared := owner.folder(t, first.Root, "Shared")
	hidden := owner.folder(t, first.Root, "Private Parent")
	owner.folder(t, hidden, "common-secret")
	nested := owner.folder(t, shared, "Nested")
	sameFolder := owner.folder(t, second.Root, "common.txt")
	zero := owner.publish(t, nested, "common.txt", "", contract.UploadReceipt{})
	fileID := string(zero.File.ID)
	content := owner.publish(t, hidden, "Notes.txt", "unmistakable zephyr experiment", contract.UploadReceipt{})
	contentID := string(content.File.ID)
	changes := func(a client) string {
		t.Helper()
		return string(a.call(t, "GET", "/api/files/recent-changes", nil, 200).body)
	}
	ids(t, owner.page(t, "/api/recent/resources"))
	if !strings.Contains(changes(owner), fileID) {
		t.Fatal("upload did not appear in Changes")
	}
	owner.call(t, "PUT", "/api/files/"+fileID+"/rename", map[string]string{"name": "common.txt"}, 200)
	owner.call(t, "POST", "/api/folders", map[string]string{"parent_id": nested, "name": "common.txt"}, 409)
	subject := team.Subject{Type: "user", ID: memberID}
	owner.call(t, "POST", "/api/admin/drives/"+second.ID+"/members", team.GrantInput{Subject: subject, Role: "viewer"}, 201)
	// A direct subtree grant exercises an actor who can see one descendant
	// of a drive without seeing its root or siblings.
	grant := func(kind, node string) string {
		t.Helper()
		result := parse[struct {
			Grants []team.Grant `json:"grants"`
		}](t, owner.call(t, "POST", "/api/grants", team.GrantInput{
			Subject: subject, Resource: team.Resource{Type: kind, ID: node}, Role: "viewer",
		}, 201))
		if len(result.Grants) != 1 || result.Grants[0].ID == "" {
			t.Fatalf("invalid grant response: %+v", result)
		}
		return result.Grants[0].ID
	}
	subtreeGrant := grant("folder", shared)
	const search = "/api/search?query="
	twinA, twinB := owner.folder(t, shared, "Twins"), owner.folder(t, second.Root, "Twins")
	twins := member.page(t, search+"twins&order_by=name")
	if twinA < twinB {
		ids(t, twins, twinA, twinB)
	} else {
		ids(t, twins, twinB, twinA)
	}
	ids(t, member.page(t, search+"common&order_by=name"), sameFolder, fileID)
	p := member.page(t, search+"common&type=document&min_size=0&max_size=0")
	ids(t, p, fileID)
	if p.Items[0].Resource.Size != 0 || p.Items[0].Resource.FolderID != nested || p.Total != nil {
		t.Fatalf("zero-byte projection or count: %+v", p)
	}
	ids(t, member.page(t, search+"common&type=image"))
	ids(t, member.page(t, search+"common&resource_types=unknown"))
	ids(t, member.page(t, search+"common&folder_id="+shared), fileID)
	ids(t, member.page(t, search+"common&recursive=false&folder_id="+shared))
	member.call(t, "GET", search+"common&folder_id="+hidden, nil, 404)
	member.call(t, "GET", search+"common&type=invalid", nil, 400)
	ids(t, member.page(t, search+"%25"))
	suggest := func(a client, path string, want ...string) {
		t.Helper()
		r := parse[struct {
			Items []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				Path string `json:"path"`
			} `json:"suggestions"`
		}](t, a.call(t, "GET", "/api/search/suggest?query="+path, nil, 200))
		seen := map[string]bool{}
		for _, v := range r.Items {
			if v.Name == "" || strings.Contains(v.Path, "Private Parent") || strings.Contains(v.Name, "secret") {
				t.Fatalf("unexpected suggestion: %+v", v)
			}
			seen[v.ID] = true
		}
		if r.Items == nil || len(r.Items) != len(want) || len(seen) != len(want) {
			t.Fatalf("unexpected suggestions: %+v, want %v", r, want)
		}
		for _, id := range want {
			if !seen[id] {
				t.Fatalf("missing suggestion %s", id)
			}
		}
	}
	suggest(member, "comm", sameFolder, fileID)
	suggest(member, "omm")
	suggest(member, "comm&folder_id="+nested, fileID)
	suggest(member, "comm&limit=0")
	owner.call(t, "DELETE", "/api/admin/search/cache", nil, 200)
	member.call(t, "DELETE", "/api/admin/search/cache", nil, 403)

	fav, recent := "/api/favorites", "/api/recent"
	fpaths := []string{"/folder/" + sameFolder, "/file/" + fileID}
	batch := map[string]any{"items": []library.Target{
		{ID: fileID, Kind: "file"}, {ID: sameFolder, Kind: "folder"}, {ID: fileID, Kind: "file"}}}
	bad := map[string]any{"items": []library.Target{
		{ID: fileID, Kind: "file"}, {ID: contentID, Kind: "file"}}}
	member.call(t, "POST", fav+"/batch", bad, 404)
	ids(t, member.page(t, fav+"/resources"))
	csrf, err := member.request("POST", fav+fpaths[0], nil, map[string]string{"X-CSRF-Token": ""})
	must(t, err)
	csrf.check(t, 403)
	for i := range 2 {
		out := parse[struct {
			Stats struct {
				Requested, Inserted int
				Already             int `json:"already_existed"`
			} `json:"stats"`
			Favorites []library.Target `json:"favorites"`
		}](t, member.call(t, "POST", fav+"/batch", batch, 200))
		wantInserted := 2 * (1 - i)
		if out.Stats.Requested != 3 || out.Stats.Inserted != wantInserted || out.Stats.Already != 3-wantInserted || len(out.Favorites) != 2 {
			t.Fatalf("batch attempt %d: %+v", i, out)
		}
	}
	owner.call(t, "POST", fav+fpaths[1], nil, 201)
	ids(t, owner.page(t, fav+"/resources"), fileID)
	member.call(t, "POST", fav+fpaths[0], nil, 201)
	changesBefore := changes(member)
	for _, path := range fpaths {
		member.call(t, "POST", recent+path, nil, 200)
	}
	rec := member.page(t, recent+"/resources")
	ids(t, rec, fileID, sameFolder)
	if rec.Items[0].Accessed == nil || !rec.Items[0].Resource.Favorite {
		t.Fatalf("recent projection: %+v", rec)
	}
	member.call(t, "POST", recent+fpaths[0], nil, 200)
	ids(t, member.page(t, recent+"/resources"), sameFolder, fileID)
	ids(t, owner.page(t, recent+"/resources"))
	if changesAfter := changes(member); changesAfter != changesBefore {
		t.Fatalf("personal recent writes changed the Changes projection: %s / %s", changesBefore, changesAfter)
	}
	for _, collection := range []struct{ path, axis string }{{fav, "favorited_at"}, {recent, "accessed_at"}} {
		exec(`UPDATE oxi_go.library_marks SET marked_at='2026-01-01 UTC' WHERE actor_id=$1 AND collection=$2`, memberID, strings.TrimPrefix(collection.path, "/api/"))
		base := collection.path + "/resources?limit=1&order_by=" + collection.axis
		a := member.page(t, base)
		if len(a.Items) != 1 || a.Next == nil {
			t.Fatalf("missing page cursor: %+v", a)
		}
		b := member.page(t, base+"&cursor="+url.QueryEscape(*a.Next))
		if len(b.Items) != 1 || b.Next != nil || b.Items[0].Resource.ID >= a.Items[0].Resource.ID {
			t.Fatalf("unstable timestamp keyset: %+v %+v", a, b)
		}
		member.call(t, "GET", base+"&reverse=true&cursor="+url.QueryEscape(*a.Next), nil, 400)
		owner.call(t, "GET", base+"&cursor="+url.QueryEscape(*a.Next), nil, 400)
		for _, axis := range []string{"name", "type", "size", "owner", "modified_at"} {
			path := collection.path + "/resources?limit=1&order_by=" + axis + "&reverse=true"
			a := member.page(t, path)
			if len(a.Items) != 1 || a.Next == nil {
				t.Fatalf("missing %s cursor: %+v", axis, a)
			}
			b := member.page(t, path+"&cursor="+url.QueryEscape(*a.Next))
			if len(b.Items) != 1 || b.Next != nil || b.Items[0].Resource.ID == a.Items[0].Resource.ID {
				t.Fatalf("invalid %s keyset: %+v %+v", axis, a, b)
			}
		}
	}
	searchFirst := member.page(t, search+"common&order_by=name&limit=1")
	ids(t, searchFirst, sameFolder)
	if searchFirst.Next == nil {
		t.Fatal("missing search cursor")
	}
	ids(t, member.page(t, search+"common&order_by=name&limit=1&cursor="+*searchFirst.Next), fileID)
	member.call(t, "GET", search+"different&order_by=name&limit=1&cursor="+*searchFirst.Next, nil, 400)

	fault := &failOnce{ObjectReader: f.objects}
	n, err := f.store.IndexLibraryContent(ctx, fault, 16)
	if err == nil || n != 1 {
		t.Fatalf("bounded failed pass: count %d, error %v", n, err)
	}
	ids(t, owner.page(t, search+"zephyr"))
	var attempts int
	must(t, f.pool.QueryRow(ctx, `SELECT attempts FROM oxi_go.library_content_queue WHERE node_id=$1`, contentID).Scan(&attempts))
	if attempts != 1 {
		t.Fatalf("retry attempts %d", attempts)
	}
	exec(`UPDATE oxi_go.library_content_queue SET ready_at=now() WHERE node_id=$1`, contentID)
	n, err = f.store.IndexLibraryContent(ctx, fault, 16)
	must(t, err)
	if n != 1 {
		t.Fatalf("retry indexed %d", n)
	}
	p = owner.page(t, search+"zephyr")
	ids(t, p, contentID)
	if p.Items[0].Meta.Via != "content" {
		t.Fatalf("not a content-only hit: %+v", p)
	}
	ids(t, member.page(t, search+"zephyr"))
	privateGrant := grant("file", contentID)
	p = member.page(t, search+"zephyr")
	ids(t, p, contentID)
	if p.Items[0].Resource.Path != "/Notes.txt" {
		t.Fatalf("private ancestor path: %+v", p)
	}
	suggest(member, "notes", contentID)
	meta := browser(t, f.metadataOnly)
	meta.call(t, "POST", "/api/auth/login", map[string]string{"username": "r3q-owner", "password": "fixture-password-r3q"}, 200)
	ids(t, meta.page(t, search+"zephyr"))
	_ = owner.publish(t, hidden, "Notes.txt", "replaced with chrysanthemum", content)
	ids(t, owner.page(t, search+"zephyr"))
	ids(t, owner.page(t, search+"chrysanthemum"))
	n, err = f.store.IndexLibraryContent(ctx, f.objects, 1)
	must(t, err)
	if n != 1 {
		t.Fatalf("replacement indexed %d", n)
	}
	ids(t, member.page(t, search+"chrysanthemum"), contentID)
	owner.call(t, "DELETE", "/api/grants/"+subtreeGrant, nil, 204)
	owner.call(t, "DELETE", "/api/grants/"+privateGrant, nil, 204)
	ids(t, member.page(t, search+"chrysanthemum"))
	ids(t, member.page(t, search+"common"), sameFolder)
	suggest(member, "comm", sameFolder)
	ids(t, member.page(t, fav+"/resources"), sameFolder)
	ids(t, member.page(t, recent+"/resources"), sameFolder)
	member.call(t, "POST", fav+fpaths[1], nil, 404)
	grant("folder", shared)
	owner.call(t, "DELETE", "/api/folders/"+nested, nil, 204)
	ids(t, member.page(t, search+"common"), sameFolder)
	ids(t, member.page(t, fav+"/resources"), sameFolder)
	ids(t, member.page(t, recent+"/resources"), sameFolder)
	owner.call(t, "POST", "/api/trash/"+nested+"/restore", nil, 200)
	ids(t, member.page(t, search+"common&folder_id="+shared), fileID)
	owner.call(t, "PUT", "/api/files/"+fileID+"/rename", map[string]string{"name": "renamed.txt"}, 200)
	ids(t, member.page(t, search+"common"), sameFolder)
	suggest(member, "renam", fileID)
	exec(`UPDATE oxi_go.versions SET created_at='2020-01-01 UTC' WHERE id=$1`, zero.VersionID)
	ids(t, member.page(t, search+"rename&modified_before=1609459200"), fileID)
	ids(t, member.page(t, search+"rename&modified_after=1609459200"))
	p = member.page(t, fav+"/resources?resource_types=file")
	ids(t, p, fileID)
	if p.Items[0].Resource.Name != "renamed.txt" {
		t.Fatalf("stale favorite name: %+v", p)
	}
	owner.call(t, "PUT", "/api/folders/"+nested+"/move", map[string]string{"parent_id": hidden}, 200)
	ids(t, member.page(t, search+"rename"))
	ids(t, member.page(t, fav+"/resources?resource_types=file"))
	ids(t, member.page(t, recent+"/resources?resource_types=file"))
	member.call(t, "DELETE", fav+fpaths[1], nil, 200)
	member.call(t, "DELETE", fav+fpaths[1], nil, 404)
	member.call(t, "DELETE", recent+fpaths[1], nil, 200)
	member.call(t, "DELETE", recent+fpaths[1], nil, 404)
	member.call(t, "DELETE", recent+"/clear", nil, 200)
	member.call(t, "DELETE", recent+"/clear", nil, 200)
	ids(t, member.page(t, recent+"/resources"))
	ids(t, owner.page(t, fav+"/resources"), fileID)
	exec(`UPDATE oxi_go.sessions SET scopes=ARRAY['files:ro'] WHERE user_id=$1`, memberID)
	ids(t, member.page(t, search+"common"), sameFolder)
	member.call(t, "POST", fav+fpaths[0], nil, 403)
	member.call(t, "POST", recent+fpaths[0], nil, 403)
	t.Log("private library, filtering, keysets, content queue, revoke, trash/restore, rename, and move passed")
}

type failOnce struct {
	contract.ObjectReader
	failed bool
}

func (f *failOnce) Open(ctx context.Context, ref contract.ObjectRef) (contract.ReadSeekCloser, error) {
	if !f.failed {
		f.failed = true
		return nil, errors.New("synthetic object read failure")
	}
	return f.ObjectReader.Open(ctx, ref)
}

func TestMetadataOnlyWithoutContentSchema(t *testing.T) {
	f := start(t, false)
	owner, _, ownerID, _ := setup(t, f)
	var root string
	must(t, f.pool.QueryRow(t.Context(), "SELECT root_id FROM oxi_go.drives WHERE default_for=$1", ownerID).Scan(&root))
	receipt := owner.publish(t, root, "indexed-metadata.txt", "content-only midnight", contract.UploadReceipt{})
	ids(t, owner.page(t, "/api/search?query=metadata"), string(receipt.File.ID))
	ids(t, owner.page(t, "/api/search?query=midnight"))
	ids(t, owner.page(t, "/api/search?min_size=1&resource_types=file"), string(receipt.File.ID))
	var absent bool
	must(t, f.pool.QueryRow(t.Context(), "SELECT to_regclass('oxi_go.library_content_queue') IS NULL").Scan(&absent))
	if !absent {
		t.Fatal("disabled content indexing installed a queue")
	}
	_, err := f.pool.Exec(t.Context(), `WITH seeded AS (
	 INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id)
	 SELECT gen_random_uuid(),drive_id,id,'folder','older open '||i::text,$2
	 FROM oxi_go.nodes CROSS JOIN generate_series(1,50) AS i WHERE id=$1 RETURNING id
	 ) INSERT INTO oxi_go.library_marks(actor_id,node_id,collection,marked_at)
	 SELECT $2,id,'recent','2020-01-01 UTC' FROM seeded`, root, ownerID)
	must(t, err)
	owner.call(t, "POST", "/api/recent/file/"+string(receipt.File.ID), nil, 200)
	page := owner.page(t, "/api/recent/resources?limit=200")
	if len(page.Items) != 50 || page.Items[0].Resource.ID != string(receipt.File.ID) || page.Next != nil {
		t.Fatal("recording an open did not retain exactly the newest 50 recent items")
	}
}

func TestLibraryOwnerOrderWithUnclaimedUsername(t *testing.T) {
	f := start(t, false)
	owner, member, ownerID, memberID := setup(t, f)
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := f.pool.Exec(ctx, query, args...)
		must(t, err)
	}
	var privateRoot string
	// The browser catalog keeps the server owner's username claimed. Register
	// a separate unclaimed user through the real identity path for this case.
	owner.call(t, "PUT", "/api/admin/settings/registration", map[string]bool{"registration_enabled": true}, 200)
	unclaimed := browser(t, f.enabled)
	const email = "r3q-unclaimed@example.invalid"
	const password = "fixture-password-r3q"
	unclaimedID := parse[core.User](t, unclaimed.call(t, "POST", "/api/auth/register", map[string]string{
		"email": email, "password": password,
	}, 201)).ID
	unclaimed.call(t, "POST", "/api/auth/login", map[string]string{"username": email, "password": password}, 200)
	must(t, f.pool.QueryRow(ctx, "SELECT root_id FROM oxi_go.drives WHERE default_for=$1", unclaimedID).Scan(&privateRoot))
	shared := parse[drive](t, owner.call(t, "POST", "/api/drives", team.DriveInput{
		Kind: "shared", Name: "Claimed owner fixture", Owner: team.Subject{Type: "user", ID: ownerID},
	}, 201))
	subject := team.Subject{Type: "user", ID: memberID}
	owner.call(t, "POST", "/api/admin/drives/"+shared.ID+"/members", team.GrantInput{Subject: subject, Role: "editor"}, 201)

	unnamed := []string{unclaimed.folder(t, privateRoot, "First shared"), unclaimed.folder(t, privateRoot, "Second shared")}
	slices.Sort(unnamed)
	newer := unclaimed.folder(t, privateRoot, "Newest shared")
	private := unclaimed.folder(t, privateRoot, "Private mark")
	named := []string{member.folder(t, shared.Root, "First owned"), member.folder(t, shared.Root, "Second owned")}
	slices.Sort(named)
	grants := make(map[string]string)
	for _, id := range append(slices.Clone(unnamed), newer) {
		result := parse[struct {
			Grants []team.Grant `json:"grants"`
		}](t, unclaimed.call(t, "POST", "/api/grants", team.GrantInput{
			Subject: subject, Resource: team.Resource{Type: "folder", ID: id}, Role: "viewer",
		}, 201))
		if len(result.Grants) != 1 || result.Grants[0].ID == "" {
			t.Fatalf("could not grant access to fixture folder %s", id)
		}
		grants[id] = result.Grants[0].ID
	}
	type mark struct {
		base   string
		status int
	}
	collections := []mark{{"/api/favorites", 201}, {"/api/recent", 200}}
	for _, c := range collections {
		unclaimed.call(t, "POST", c.base+"/folder/"+private, nil, c.status)
		for _, id := range slices.Concat(unnamed, []string{newer}, named) {
			member.call(t, "POST", c.base+"/folder/"+id, nil, c.status)
		}
		member.call(t, "POST", c.base+"/folder/"+private, nil, 404)
	}
	exec("UPDATE oxi_go.library_marks SET marked_at='2026-01-01 UTC' WHERE actor_id=$1", memberID)
	exec("UPDATE oxi_go.library_marks SET marked_at='2026-01-02 UTC' WHERE actor_id=$1 AND node_id=$2", memberID, newer)
	walk := func(a client, base string, reverse bool, want []string) {
		t.Helper()
		path := base + "/resources?order_by=owner&limit=1"
		if reverse {
			path += "&reverse=true"
			want = slices.Clone(want)
			slices.Reverse(want)
		}
		next := path
		for i, id := range want {
			response := a.call(t, "GET", next, nil, 200)
			if strings.Contains(string(response.body), "@example.invalid") {
				t.Fatal("library exposed a private owner email")
			}
			p := parse[resultPage](t, response)
			ids(t, p, id)
			if i == len(want)-1 {
				if p.Next != nil {
					t.Fatalf("unexpected extra page after %s", id)
				}
			} else {
				if p.Next == nil {
					t.Fatalf("missing continuation after %s", id)
				}
				next = path + "&cursor=" + url.QueryEscape(*p.Next)
			}
		}
	}
	for _, c := range collections {
		want := slices.Concat([]string{newer}, unnamed, named)
		walk(member, c.base, true, want)
		walk(member, c.base, false, want)
		walk(unclaimed, c.base, false, []string{private})
	}

	unclaimed.call(t, "DELETE", "/api/grants/"+grants[unnamed[0]], nil, 204)
	for _, c := range collections {
		want := slices.Concat([]string{newer, unnamed[1]}, named)
		walk(member, c.base, false, want)
		walk(member, c.base, true, want)
	}

	unclaimed.call(t, "PATCH", "/api/auth/me/profile", map[string]string{"username": "z-claimed-owner"}, 200)
	for _, c := range collections {
		want := slices.Concat(named, []string{newer, unnamed[1]})
		walk(member, c.base, false, want)
		walk(member, c.base, true, want)
	}
}
