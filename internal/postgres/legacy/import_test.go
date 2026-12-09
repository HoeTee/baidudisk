package legacy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/legacy"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/legacy/legacytest"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openSnapshot(t *testing.T, f *legacytest.Fixture) (*Snapshot, func() error) {
	t.Helper()
	snapshot, closeSnapshot, err := Open(t.Context(), f.LegacyDSN, f.Snapshot, f.Ledger)
	if err != nil {
		t.Fatalf("open legacy snapshot: %v", err)
	}
	return snapshot, closeSnapshot
}

func openTarget(t *testing.T, f *legacytest.Fixture, objectsDir string) *pgxpool.Pool {
	t.Helper()
	dsn := f.TargetDatabase(t)
	pool, err := postgres.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		legacytest.DropDatabase(t, f.AdminDSN, strings.TrimPrefix(dsn[strings.LastIndex(dsn, "/"):], "/"))
	})
	paths := migrations.Paths{Objects: objectsDir, Staging: t.TempDir(), Archives: t.TempDir()}
	if err := migrations.Apply(t.Context(), pool, paths); err != nil {
		t.Fatalf("apply target schema: %v", err)
	}
	return pool
}

// copyObjects clones the fixture's .blobs tree so a negative case can damage
// one copy without touching the others.
func copyObjects(t *testing.T, from string) string {
	t.Helper()
	to := t.TempDir()
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return to
}

func TestImportEndToEnd(t *testing.T) {
	fixture := legacytest.Build(t)
	objectsDir := t.TempDir()
	pool := openTarget(t, fixture, objectsDir)
	store, err := objectstore.New(objectsDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	run := func() *Report {
		root, err := os.OpenRoot(fixture.Objects)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		snapshot, closeSnapshot := openSnapshot(t, fixture)
		defer closeSnapshot()
		report, err := Import(t.Context(), pool, snapshot, ImportOptions{Root: root, SpoolDir: fixture.Spool,
			Keys: fixture.Keys, Objects: store})
		if err != nil {
			t.Fatalf("import: %v (%+v)", err, report.Errors)
		}
		if report.Status != "ok" || report.SchemaVersion != 13 {
			t.Fatalf("report: %s v%d", report.Status, report.SchemaVersion)
		}
		if entries, _ := os.ReadDir(fixture.Spool); len(entries) != 0 {
			t.Fatalf("spool retained %d entries", len(entries))
		}
		return report
	}
	first := run()
	var plaintext int64
	for _, file := range fixture.Files {
		plaintext += int64(len(file.Plaintext))
	}
	// Members: Member and Viewer through staff, plus the six active internal
	// accounts the Internal virtual group projects when a grant cites it.
	want := Counts{Users: 8, Groups: 3, Members: 9, Drives: 3, Folders: 6, Files: 8, Versions: 8, Objects: 8,
		Grants: 8, PublicLinks: 6, Bytes: plaintext}
	if first.Counts != want {
		t.Fatalf("counts %+v, want %+v", first.Counts, want)
	}
	if first.Counts.Bytes != plaintext {
		t.Fatalf("object bytes %d, want %d", first.Counts.Bytes, plaintext)
	}

	// Every file's stored object is the decoded legacy plaintext.
	byID := map[string]FileReport{}
	for _, fr := range first.Files {
		byID[fr.ID] = fr
	}
	for id, file := range fixture.Files {
		sum := sha256.Sum256(file.Plaintext)
		fr := byID[id]
		if fr.SHA256 != hex.EncodeToString(sum[:]) || fr.Size != int64(len(file.Plaintext)) {
			t.Fatalf("file %s: %s %d, want %s %d", id, fr.SHA256, fr.Size, hex.EncodeToString(sum[:]), len(file.Plaintext))
		}
		stream, err := store.Open(t.Context(), contract.ObjectRef{Backend: objectstore.Backend, Key: fr.ObjectKey})
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(stream)
		stream.Close()
		if err != nil || !bytes.Equal(data, file.Plaintext) {
			t.Fatalf("file %s: stored object differs: %v", id, err)
		}
	}

	// Preserved credentials sign in; reset and external ones do not.
	auth := core.Store{Pool: pool}
	if _, err := auth.Login(t.Context(), "l0owner", legacytest.Password); err != nil {
		t.Fatalf("preserved login: %v", err)
	}
	if _, err := auth.Login(t.Context(), "l0weak@example.test", legacytest.Password); !errors.Is(err, core.ErrCredentials) {
		t.Fatalf("reset credential accepted the legacy password: %v", err)
	}
	if _, err := auth.Login(t.Context(), "l0ext", legacytest.Password); !errors.Is(err, core.ErrCredentials) {
		t.Fatalf("external account signed in with a password: %v", err)
	}
	roles := map[string]string{}
	for _, c := range first.Credentials {
		roles[c.UserID] = c.Status
	}
	if roles[legacytest.Owner] != legacy.CredentialPreserved || roles[legacytest.Incompatible] != legacy.CredentialResetNeeded ||
		roles[legacytest.External] != legacy.CredentialExternal {
		t.Fatalf("credential statuses: %v", roles)
	}
	one := func(query string, args ...any) string {
		t.Helper()
		var value string
		if err := pool.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return value
	}
	if got := one(`SELECT role FROM oxi_go.users WHERE id=$1::uuid`, legacytest.Owner); got != "owner" {
		t.Fatalf("owner role %q", got)
	}
	if got := one(`SELECT role FROM oxi_go.users WHERE id=$1::uuid`, legacytest.SecondOwner); got != "admin" {
		t.Fatalf("second legacy owner became %q", got)
	}
	if got := one(`SELECT (external AND role='user' AND NOT force_password_change)::text FROM oxi_go.users WHERE id=$1::uuid`,
		legacytest.External); got != "true" {
		t.Fatalf("external account flags %q", got)
	}
	if got := one(`SELECT force_password_change::text FROM oxi_go.users WHERE id=$1::uuid`, legacytest.Incompatible); got != "true" {
		t.Fatalf("reset account must be flagged: %q", got)
	}

	// oxi_go.permission agrees with the legacy visibility of each grant.
	permission := func(node, actor, drive string) int {
		t.Helper()
		var level int
		if err := pool.QueryRow(t.Context(), `SELECT oxi_go.permission($1::uuid,$2::uuid,$3::uuid,false)`,
			node, actor, drive).Scan(&level); err != nil {
			t.Fatal(err)
		}
		return level
	}
	for _, tc := range []struct {
		node, actor, drive string
		want               int
	}{
		{legacytest.Project, legacytest.Owner, legacytest.Personal, 3},
		{legacytest.FilePlain, legacytest.Owner, legacytest.Personal, 3},
		{legacytest.FileEncrypt, legacytest.Viewer, legacytest.Personal, 2},
		{legacytest.Deep, legacytest.Member, legacytest.Personal, 2},
		// A grant on a child folder never reaches its parent.
		{legacytest.Project, legacytest.Member, legacytest.Personal, 0},
		{legacytest.FilePlain, legacytest.Member, legacytest.Personal, 0},
		{legacytest.FileManifest, legacytest.Viewer, legacytest.Shared, 1},
		// The legacy writable:false policy caps the drive owner at viewer.
		{legacytest.SharedRoot, legacytest.Owner, legacytest.Shared, 1},
		{legacytest.FileManifest, legacytest.Owner, legacytest.Shared, 1},
		{legacytest.FileManifest, legacytest.Member, legacytest.Shared, 0},
		{legacytest.FileInternal, legacytest.Member, legacytest.ViewerDrive, 1},
		{legacytest.FileInternal, legacytest.External, legacytest.ViewerDrive, 0},
		{legacytest.FileInternal, legacytest.Inactive, legacytest.ViewerDrive, 0},
		// The expired editor grant contributes nothing; only the drive-level
		// viewer grant remains for Viewer, and Member has no live grant.
		{legacytest.FileExpired, legacytest.Viewer, legacytest.Shared, 1},
		{legacytest.FileExpired, legacytest.Member, legacytest.Shared, 0},
		{legacytest.FileTrashed, legacytest.Owner, legacytest.Personal, 0},
		{legacytest.FileInTrash, legacytest.Owner, legacytest.Personal, 0},
	} {
		if got := permission(tc.node, tc.actor, tc.drive); got != tc.want {
			t.Fatalf("permission(%s, %s, %s) = %d, want %d", tc.node, tc.actor, tc.drive, got, tc.want)
		}
	}
	// The viewer's level-1 grants on the shared root collapsed into one row.
	if got := one(`SELECT count(*)::text FROM oxi_go.grants WHERE node_id=$1::uuid AND user_id=$2::uuid`,
		legacytest.SharedRoot, legacytest.Viewer); got != "1" {
		t.Fatalf("viewer root grants: %s", got)
	}
	if got := one(`SELECT count(*)::text FROM oxi_go.grants WHERE node_id=$1::uuid AND user_id=$2::uuid AND level=3`,
		legacytest.ViewerRoot, legacytest.Viewer); got != "1" {
		t.Fatalf("personal drive owner grant missing: %s", got)
	}

	// Trash state and provenance survive.
	for id, trashed := range map[string]bool{legacytest.FileTrashed: true, legacytest.TrashedDir: true,
		legacytest.FileInTrash: false, legacytest.FilePlain: false} {
		var got bool
		var at, by *string
		if err := pool.QueryRow(t.Context(), `SELECT trashed,trashed_at::text,trashed_by::text FROM oxi_go.nodes WHERE id=$1::uuid`,
			id).Scan(&got, &at, &by); err != nil {
			t.Fatal(err)
		}
		if got != trashed || (at != nil) != trashed || by != nil {
			t.Fatalf("node %s: trashed=%v at=%v by=%v", id, got, at, by)
		}
	}
	if got := one(`SELECT parent_id::text FROM oxi_go.nodes WHERE id=$1::uuid`, legacytest.FileTrashed); got != legacytest.PersonalRoot {
		t.Fatalf("trashed file left its folder: %s", got)
	}

	// Public links keep their counters; what cannot stay protected is revoked.
	var max, downloads, access int64
	var revoked, hasPassword bool
	if err := pool.QueryRow(t.Context(), `SELECT max_downloads,download_count,access_count,revoked_at IS NOT NULL,password_hash IS NOT NULL
		FROM oxi_go.public_links WHERE id=$1::uuid`, legacytest.ShareOpen).Scan(&max, &downloads, &access, &revoked, &hasPassword); err != nil {
		t.Fatal(err)
	}
	if max != 5 || downloads != 2 || access != 7 || revoked || hasPassword {
		t.Fatalf("open link: max=%d downloads=%d access=%d revoked=%v password=%v", max, downloads, access, revoked, hasPassword)
	}
	if got := one(`SELECT (password_hash IS NOT NULL AND octet_length(password_hash)=48 AND revoked_at IS NULL)::text
		FROM oxi_go.public_links WHERE id=$1::uuid`, legacytest.SharePWCompat); got != "true" {
		t.Fatalf("compatible share password lost: %s", got)
	}
	if got := one(`SELECT (password_hash IS NULL AND revoked_at IS NOT NULL)::text FROM oxi_go.public_links WHERE id=$1::uuid`,
		legacytest.SharePWReset); got != "true" {
		t.Fatalf("incompatible share password must revoke, never strip: %s", got)
	}
	if got := one(`SELECT (revoked_at IS NOT NULL)::text FROM oxi_go.public_links WHERE id=$1::uuid`, legacytest.ShareDead); got != "true" {
		t.Fatalf("link without a token grant is exposed: %s", got)
	}
	if got := one(`SELECT (revoked_at IS NULL AND expires_at < now())::text FROM oxi_go.public_links WHERE id=$1::uuid`,
		legacytest.ShareExpired); got != "true" {
		t.Fatalf("expired link: %s", got)
	}
	if got := one(`SELECT item_type FROM oxi_go.public_links WHERE id=$1::uuid`, legacytest.ShareFolder); got != "folder" {
		t.Fatalf("folder link: %s", got)
	}

	// Policies, names and quotas are exact.
	if got := one(`SELECT (NOT writable AND max_public_link_days=7 AND forbid_public_links=false)::text
		FROM oxi_go.drives WHERE id=$1::uuid`, legacytest.Shared); got != "true" {
		t.Fatalf("shared drive policies: %s", got)
	}
	if got := one(`SELECT (forbid_public_links AND writable)::text FROM oxi_go.drives WHERE id=$1::uuid`, legacytest.ViewerDrive); got != "true" {
		t.Fatalf("viewer drive policies: %s", got)
	}
	if got := one(`SELECT name FROM oxi_go.drives WHERE id=$1::uuid`, legacytest.Shared); got != "L0 team" {
		t.Fatalf("drive name %q", got)
	}
	for drive, want := range map[string]int64{legacytest.Personal: sizeOf(fixture, legacytest.Personal),
		legacytest.Shared: sizeOf(fixture, legacytest.Shared), legacytest.ViewerDrive: sizeOf(fixture, legacytest.ViewerDrive)} {
		var used int64
		if err := pool.QueryRow(t.Context(), `SELECT used FROM oxi_go.drive_quota WHERE id=$1::uuid`, drive).Scan(&used); err != nil {
			t.Fatal(err)
		}
		if used != want {
			t.Fatalf("drive %s used %d, want %d", drive, used, want)
		}
	}
	var ownerUsed int64
	if err := pool.QueryRow(t.Context(), `SELECT used FROM oxi_go.user_quota WHERE id=$1::uuid`, legacytest.Owner).Scan(&ownerUsed); err != nil {
		t.Fatal(err)
	}
	if ownerUsed != plaintext {
		t.Fatalf("owner used %d, want %d", ownerUsed, plaintext)
	}
	var warned bool
	for _, w := range first.Warnings {
		if strings.Contains(w, "legacy used_bytes") && strings.Contains(w, legacytest.Shared) {
			warned = true
		}
	}
	if !warned || first.RevokedLinks != 2 {
		t.Fatalf("reconciliation warnings missing: %v revoked=%d", first.Warnings, first.RevokedLinks)
	}

	// A second import over the same target changes nothing.
	second := run()
	if second.Counts != first.Counts || len(second.Files) != len(first.Files) {
		t.Fatalf("re-run counts %+v differ from %+v", second.Counts, first.Counts)
	}
	for i := range first.Files {
		if first.Files[i] != second.Files[i] {
			t.Fatalf("re-run file %d differs", i)
		}
	}
	for table, key := range map[string]string{"users": "id", "drives": "id", "nodes": "id", "versions": "id", "objects": "key",
		"grants": "id", "public_links": "id"} {
		var total, distinct int
		if err := pool.QueryRow(t.Context(), fmt.Sprintf(
			`SELECT count(*), count(DISTINCT %s) FROM oxi_go.%s`, key, table)).Scan(&total, &distinct); err != nil {
			t.Fatal(err)
		}
		if total != distinct || total != map[string]int{"users": 8, "drives": 3, "nodes": 14, "versions": 8,
			"objects": 8, "grants": 8, "public_links": 6}[table] {
			t.Fatalf("%s: %d rows, %d distinct", table, total, distinct)
		}
	}

	// Verify-only reconciles the committed target without writing.
	snapshot, closeSnapshot := openSnapshot(t, fixture)
	defer closeSnapshot()
	root, err := os.OpenRoot(fixture.Objects)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	verified, err := VerifyOnly(t.Context(), pool, snapshot, ImportOptions{Root: root, SpoolDir: fixture.Spool,
		Keys: fixture.Keys, Objects: store})
	if err != nil || verified.Counts != first.Counts {
		t.Fatalf("verify-only: %v %+v", err, verified.Counts)
	}
}

func sizeOf(fixture *legacytest.Fixture, drive string) int64 {
	var total int64
	for _, file := range fixture.Files {
		if driveOfFolder(file.Folder) == drive || file.ID == legacytest.FileTrashed && drive == legacytest.Personal {
			total += int64(len(file.Plaintext))
		}
	}
	return total
}

func driveOfFolder(folder string) string {
	switch folder {
	case legacytest.SharedRoot:
		return legacytest.Shared
	case legacytest.ViewerRoot:
		return legacytest.ViewerDrive
	}
	return legacytest.Personal
}

func TestImportNegativeCasesFailClosed(t *testing.T) {
	fixture := legacytest.Build(t)
	for _, tc := range []struct {
		name   string
		want   error
		damage func(t *testing.T, objects string) (root string, keys [][]byte)
	}{
		{"wrong key", legacy.ErrIntegrity, func(t *testing.T, objects string) (string, [][]byte) {
			return copyObjects(t, objects), [][]byte{bytes.Repeat([]byte{4}, 32)}
		}},
		{"missing blob", legacy.ErrMissing, func(t *testing.T, objects string) (string, [][]byte) {
			root := copyObjects(t, objects)
			fixture := fixture
			if err := os.Remove(filepath.Join(root, ".blobs", relBlob(fixture.BlobPath(legacytest.FilePlain)))); err != nil {
				t.Fatal(err)
			}
			return root, fixture.Keys
		}},
		{"tampered chunk hash", legacy.ErrIntegrity, func(t *testing.T, objects string) (string, [][]byte) {
			root := copyObjects(t, objects)
			fixture.Tamper(t, filepath.Join(root, ".blobs", relBlob(fixture.ManifestPiecePath(legacytest.FileManifest, 2))))
			return root, fixture.Keys
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objectsDir := t.TempDir()
			pool := openTarget(t, fixture, objectsDir)
			store, err := objectstore.New(objectsDir)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			root, keys := tc.damage(t, fixture.Objects)
			snapshot, closeSnapshot := openSnapshot(t, fixture)
			defer closeSnapshot()
			r, err := os.OpenRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			report, err := Import(t.Context(), pool, snapshot, ImportOptions{Root: r, SpoolDir: fixture.Spool, Keys: keys, Objects: store})
			if !errors.Is(err, tc.want) || report.Status != "failed" || len(report.Errors) == 0 {
				t.Fatalf("want %v, got %v (%s %v)", tc.want, err, report.Status, report.Errors)
			}
			assertEmpty(t, pool)
		})
	}
	t.Run("corrupt manifest", func(t *testing.T) {
		objectsDir := t.TempDir()
		pool := openTarget(t, fixture, objectsDir)
		store, err := objectstore.New(objectsDir)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		fixture.SQL(t, `UPDATE storage.chunk_manifests SET chunk_count = chunk_count + 1
			WHERE file_hash = $1`, legacytest.BlobHash(fixture.Files[legacytest.FileManifest].Plaintext))
		snapshot, closeSnapshot := openSnapshot(t, fixture)
		defer closeSnapshot()
		root, err := os.OpenRoot(fixture.Objects)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		report, err := Import(t.Context(), pool, snapshot, ImportOptions{Root: root, SpoolDir: fixture.Spool, Keys: fixture.Keys, Objects: store})
		if !errors.Is(err, legacy.ErrIntegrity) || report.Status != "failed" {
			t.Fatalf("corrupt manifest: %v (%s)", err, report.Status)
		}
		assertEmpty(t, pool)
	})
	t.Run("privileged login", func(t *testing.T) {
		if _, _, err := Open(t.Context(), fixture.AdminDSN, fixture.Snapshot, fixture.Ledger); err == nil {
			t.Fatal("superuser login accepted")
		}
	})
	t.Run("ledger mismatch", func(t *testing.T) {
		if _, _, err := Open(t.Context(), fixture.LegacyDSN, fixture.Snapshot, strings.Repeat("0", 64)); err == nil {
			t.Fatal("wrong ledger accepted")
		}
	})
	t.Run("snapshot mismatch", func(t *testing.T) {
		if _, _, err := Open(t.Context(), fixture.LegacyDSN, "other", fixture.Ledger); err == nil {
			t.Fatal("wrong snapshot identity accepted")
		}
	})
}

func relBlob(path string) string {
	base := filepath.Base(path)
	return filepath.Join(base[:2], base)
}

func assertEmpty(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, table := range []string{"users", "drives", "nodes", "versions", "objects", "grants", "public_links", "groups"} {
		var n int
		if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM oxi_go."+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s holds %d rows after a failed import", table, n)
		}
	}
}

func TestBuildPlanRejectsUnrepresentableSnapshots(t *testing.T) {
	base := func() *Export {
		return &Export{
			Users: []User{{ID: legacytest.Owner, Username: str("owner"), Email: str("o@x"), Role: str("owner"), Active: true,
				CreatedAt: time.Unix(1, 0), UpdatedAt: time.Unix(1, 0)}},
			Drives: []Drive{{ID: legacytest.Personal, Kind: "personal", DefaultFor: str(legacytest.Owner),
				RootFolder: legacytest.PersonalRoot, Policies: []byte(`{}`)}},
			Folders: []Folder{{ID: legacytest.PersonalRoot, Drive: legacytest.Personal, Name: "Personal"}},
		}
	}
	if _, err := BuildPlan(base()); err != nil {
		t.Fatalf("minimal snapshot: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(ex *Export)
		want   string
	}{
		{"no owner", func(ex *Export) { ex.Users[0].External = true }, "server owner"},
		{"unknown role", func(ex *Export) { ex.Users[0].Role = str("root") }, "unknown role"},
		{"unknown drive kind", func(ex *Export) { ex.Drives[0].Kind = "vault" }, "kind"},
		{"unknown grant role", func(ex *Export) {
			ex.Grants = []Grant{{ID: "50000000-0000-4000-8000-000000000009", SubjectType: "user", SubjectID: legacytest.Owner,
				Resource: "file", ResourceID: legacytest.PersonalRoot, Role: "moderator"}}
		}, "unknown role"},
		{"folder and file share a live name", func(ex *Export) {
			ex.Folders = append(ex.Folders, Folder{ID: legacytest.Project, Drive: legacytest.Personal, Parent: str(legacytest.PersonalRoot), Name: "same"})
			ex.Files = append(ex.Files, ExportFile{ID: legacytest.FilePlain, Drive: legacytest.Personal, Folder: str(legacytest.PersonalRoot),
				Name: "same", Layout: legacy.Layout{Hash: legacytest.BlobHash([]byte("x")), Size: 1}})
		}, "share the live name"},
		{"group cycle", func(ex *Export) {
			ex.Groups = []Group{{ID: legacytest.GroupStaff, Name: str("a")}, {ID: legacytest.GroupEng, Name: str("b")}}
			ex.GroupMembers = []GroupMember{{Group: legacytest.GroupStaff, MemberGroup: str(legacytest.GroupEng)},
				{Group: legacytest.GroupEng, MemberGroup: str(legacytest.GroupStaff)}}
		}, "cycle"},
		{"second root", func(ex *Export) {
			ex.Folders = append(ex.Folders, Folder{ID: legacytest.Project, Drive: legacytest.Personal, Name: "other"})
		}, "second root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := base()
			tc.mutate(ex)
			if _, err := BuildPlan(ex); err == nil || !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want ErrPlan mentioning %q, got %v", tc.want, err)
			}
		})
	}
}

func str(s string) *string { return &s }
