// Package legacytest builds a synthetic Rust auth/storage snapshot for the
// importer tests: a PostgreSQL database with the read-only probe role, and a
// .blobs tree holding whole, encrypted and chunk-manifested objects.
package legacytest

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/argon2"
	"lukechampine.com/blake3"
)

const (
	// Password is the plaintext behind every preserved user hash.
	Password = "L0-Synthetic-Password-2026!"
	// Internal is the Rust virtual group of every active internal user.
	Internal = "00000000-0000-0000-0000-000000000001"
)

// IDs are fixed so assertions can name them.
var (
	Owner         = "0a000000-0000-4000-8000-000000000001"
	SecondOwner   = "0a000000-0000-4000-8000-000000000002"
	Admin         = "0a000000-0000-4000-8000-000000000003"
	Incompatible  = "0a000000-0000-4000-8000-000000000004"
	External      = "0a000000-0000-4000-8000-000000000005"
	Inactive      = "0a000000-0000-4000-8000-000000000006"
	Viewer        = "0a000000-0000-4000-8000-000000000007"
	Member        = "0a000000-0000-4000-8000-000000000008"
	GroupStaff    = "0b000000-0000-4000-8000-000000000001"
	GroupEng      = "0b000000-0000-4000-8000-000000000002"
	Personal      = "10000000-0000-4000-8000-000000000001"
	PersonalRoot  = "20000000-0000-4000-8000-000000000001"
	Project       = "20000000-0000-4000-8000-000000000004"
	Deep          = "20000000-0000-4000-8000-000000000005"
	TrashedDir    = "20000000-0000-4000-8000-000000000006"
	ViewerDrive   = "10000000-0000-4000-8000-000000000002"
	ViewerRoot    = "20000000-0000-4000-8000-000000000002"
	Shared        = "10000000-0000-4000-8000-000000000003"
	SharedRoot    = "20000000-0000-4000-8000-000000000003"
	FilePlain     = "30000000-0000-4000-8000-000000000001"
	FileEncrypt   = "30000000-0000-4000-8000-000000000002"
	FileManifest  = "30000000-0000-4000-8000-000000000003"
	FileEmpty     = "30000000-0000-4000-8000-000000000004"
	FileTrashed   = "30000000-0000-4000-8000-000000000005"
	FileInTrash   = "30000000-0000-4000-8000-000000000006"
	FileInternal  = "30000000-0000-4000-8000-000000000007"
	FileExpired   = "30000000-0000-4000-8000-000000000008"
	ShareOpen     = "40000000-0000-4000-8000-000000000001"
	SharePWCompat = "40000000-0000-4000-8000-000000000002"
	SharePWReset  = "40000000-0000-4000-8000-000000000003"
	ShareDead     = "40000000-0000-4000-8000-000000000004"
	ShareExpired  = "40000000-0000-4000-8000-000000000005"
	ShareFolder   = "40000000-0000-4000-8000-000000000006"
)

type File struct {
	ID        string
	Plaintext []byte
	Folder    string
}

type Fixture struct {
	// AdminDSN reaches the maintenance database as a superuser.
	AdminDSN string
	// LegacyDSN is the read-only probe role on the snapshot.
	LegacyDSN string
	Snapshot  string
	Ledger    string
	Objects   string
	Spool     string
	Keys      [][]byte
	Files     map[string]File

	legacyAdminDSN string
	blobHashes     map[string]string
}

func BlobHash(data []byte) string {
	return fmt.Sprintf("%x", blake3.Sum256(data))
}

func Encrypt(plain, key []byte) []byte {
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	fp := sha256.Sum256(key)
	nonce := bytes.Repeat([]byte{9}, gcm.NonceSize())
	out := append([]byte("OXCPT\x00\x01"), fp[:8]...)
	return gcm.Seal(append(out, nonce...), nonce, plain, nil)
}

// PHC builds an Argon2id string with the given cost and a fixed 16-byte salt.
func PHC(password string, memory, iterations, lanes uint32) string {
	salt := bytes.Repeat([]byte{7}, 16)
	sum := argon2.IDKey([]byte(password), salt, iterations, memory, uint8(lanes), 32)
	raw := base64.RawStdEncoding.Strict()
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", memory, iterations, lanes,
		raw.EncodeToString(salt), raw.EncodeToString(sum))
}

// BlobPath is the stored object behind one whole (non-manifest) file.
func (f *Fixture) BlobPath(fileID string) string {
	hash := f.blobHashes[fileID]
	return filepath.Join(f.Objects, ".blobs", hash[:2], hash+".blob")
}

// ManifestPiecePath is the stored object of one manifest piece.
func (f *Fixture) ManifestPiecePath(fileID string, piece int) string {
	hash := f.manifestPieces(fileID)[piece]
	return filepath.Join(f.Objects, ".blobs", hash[:2], hash+".blob")
}

func (f *Fixture) manifestPieces(fileID string) []string {
	file := f.Files[fileID]
	cut := len(file.Plaintext) / 3
	pieces := [][]byte{file.Plaintext[:cut], file.Plaintext[cut : 2*cut], file.Plaintext[2*cut:]}
	hashes := make([]string, 0, len(pieces))
	for _, piece := range pieces {
		hashes = append(hashes, BlobHash(piece))
	}
	return hashes
}

// Tamper flips one byte of a stored object so its BLAKE3 no longer matches.
func (f *Fixture) Tamper(t testing.TB, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0x5a
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// SQL runs a statement on the snapshot as the seeding superuser, for
// negative cases that corrupt the catalog.
func (f *Fixture) SQL(t testing.TB, sql string, args ...any) {
	t.Helper()
	exec(t, f.legacyAdminDSN, sql, args...)
}

// DropDatabase removes a target database the test created through AdminDSN.
func DropDatabase(t testing.TB, adminDSN, name string) {
	t.Helper()
	exec(t, adminDSN, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
}

// TargetDatabase creates an empty database for the Go catalog and returns its
// DSN; the caller drops it through DropDatabase.
func (f *Fixture) TargetDatabase(t testing.TB) string {
	t.Helper()
	name := fmt.Sprintf("oxi_%d_%s", os.Getpid(), hex.EncodeToString(random(t, 4))[:8])
	exec(t, f.AdminDSN, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
	return withDatabase(t, f.AdminDSN, name, nil)
}

func writeBlob(t testing.TB, root string, plain, raw []byte) string {
	t.Helper()
	hash := BlobHash(plain)
	dir := filepath.Join(root, ".blobs", hash[:2])
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, hash+".blob"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return hash
}

// Build creates the snapshot. It skips when no test database is configured.
func Build(t testing.TB) *Fixture {
	t.Helper()
	admin := testDSN(t)
	suffix := fmt.Sprintf("%d_%s", os.Getpid(), hex.EncodeToString(random(t, 4))[:8])
	legacyDB, roleName := "l0_"+suffix, "l0_probe_"+suffix
	exec(t, admin, "CREATE DATABASE "+pgx.Identifier{legacyDB}.Sanitize())
	f := &Fixture{AdminDSN: admin, Snapshot: "oxicloud-l0-" + suffix, Objects: t.TempDir(), Spool: t.TempDir(),
		Keys: [][]byte{bytes.Repeat([]byte{3}, 32)}, Files: map[string]File{}, blobHashes: map[string]string{}}
	f.legacyAdminDSN = withDatabase(t, admin, legacyDB, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		pool, err := pgxpool.New(ctx, admin)
		if err == nil {
			_, _ = pool.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{legacyDB}.Sanitize()+" WITH (FORCE)")
			_, _ = pool.Exec(ctx, "DROP ROLE IF EXISTS "+pgx.Identifier{roleName}.Sanitize())
			pool.Close()
		}
	})
	seedCatalog(t, f, legacyDB)
	seedObjects(t, f)
	f.Ledger = freeze(t, f, legacyDB, roleName)
	return f
}

func testDSN(t testing.TB) string {
	dsn := os.Getenv("OXICLOUD_TEST_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("TEST_DATABASE_URL")
	}
	if dsn == "" {
		t.Skip("set OXICLOUD_TEST_DATABASE_URL to an isolated PostgreSQL maintenance database")
	}
	return dsn
}

func withDatabase(t testing.TB, dsn, name string, login *url.Userinfo) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	u.Path = "/" + name
	if login != nil {
		u.User = login
	}
	return u.String()
}

func random(t testing.TB, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func exec(t testing.TB, dsn, sql string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("exec %.160q: %v", sql, err)
	}
}

func i64(v int64) *int64 { return &v }

func driveOf(folder string) string {
	switch folder {
	case ViewerRoot:
		return ViewerDrive
	case SharedRoot:
		return Shared
	}
	return Personal
}

func seedCatalog(t testing.TB, f *Fixture, db string) {
	dsn := f.legacyAdminDSN
	exec(t, dsn, schema)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	later := now.Add(time.Hour)
	users := []struct {
		id, username, email, phc, role string
		active, external               bool
	}{
		{Owner, "l0owner", "l0owner@example.test", PHC(Password, 65536, 3, 2), "owner", true, false},
		{SecondOwner, "l0second", "l0second@example.test", PHC(Password, 65536, 3, 2), "owner", true, false},
		{Admin, "l0admin", "l0admin@example.test", PHC(Password, 65536, 3, 2), "admin", true, false},
		{Incompatible, "l0weak", "l0weak@example.test", PHC(Password, 32768, 2, 1), "user", true, false},
		{External, "l0ext", "l0ext@example.test", "", "user", true, true},
		{Inactive, "l0gone", "l0gone@example.test", PHC(Password, 65536, 3, 2), "user", false, false},
		{Viewer, "l0viewer", "l0viewer@example.test", PHC(Password, 65536, 3, 2), "user", true, false},
		{Member, "l0member", "l0member@example.test", PHC(Password, 65536, 3, 2), "user", true, false},
	}
	for _, u := range users {
		var phc any
		if u.phc != "" {
			phc = u.phc
		}
		exec(t, dsn, `INSERT INTO auth.users(id,username,email,password_hash,role,active,is_external,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$8)`, u.id, u.username, u.email, phc, u.role, u.active, u.external, now)
	}
	for _, g := range []struct{ id, name, description string }{{GroupStaff, "staff", "everyone"}, {GroupEng, "eng", ""}} {
		exec(t, dsn, `INSERT INTO auth.subject_groups(id,name,description,is_virtual,created_at,updated_at) VALUES($1,$2,$3,false,$4,$4)`,
			g.id, g.name, g.description, now)
	}
	exec(t, dsn, `INSERT INTO auth.subject_group_members(group_id,member_group_id) VALUES($1,$2)`, GroupStaff, GroupEng)
	exec(t, dsn, `INSERT INTO auth.subject_group_members(group_id,member_user_id) VALUES($1,$2)`, GroupEng, Member)
	exec(t, dsn, `INSERT INTO auth.subject_group_members(group_id,member_user_id) VALUES($1,$2)`, GroupStaff, Viewer)

	drives := []struct {
		id, kind, def, root any
		quota, used         *int64
		policies            string
	}{
		{Personal, "personal", Owner, PersonalRoot, i64(1 << 30), i64(0), `{}`},
		{ViewerDrive, "personal", Viewer, ViewerRoot, nil, i64(0), `{"forbid_public_links": true}`},
		{Shared, "shared", nil, SharedRoot, i64(1 << 30), i64(0), `{"max_public_link_days": 7, "writable": false}`},
	}
	for _, d := range drives {
		exec(t, dsn, `INSERT INTO storage.drives(id,kind,default_for_user,root_folder_id,quota_bytes,used_bytes,policies,created_at)
			VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8)`, d.id, d.kind, d.def, d.root, d.quota, d.used, d.policies, now)
	}
	for _, fo := range []struct {
		id, drive, parent any
		name              string
		trashed           bool
	}{
		{PersonalRoot, Personal, nil, "Personal", false},
		{Project, Personal, PersonalRoot, "L0 source", false},
		{Deep, Personal, Project, "deep", false},
		{TrashedDir, Personal, PersonalRoot, "gone", true},
		{ViewerRoot, ViewerDrive, nil, "Personal", false},
		{SharedRoot, Shared, nil, "L0 team", false},
	} {
		exec(t, dsn, `INSERT INTO storage.folders(id,drive_id,parent_id,name,is_trashed,created_by,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$7)`, fo.id, fo.drive, fo.parent, fo.name, fo.trashed, Owner, now)
	}
	encrypted := make([]byte, 70000)
	for i := range encrypted {
		encrypted[i] = byte(i * 7)
	}
	manifest := make([]byte, 57000)
	for i := range manifest {
		manifest[i] = byte(i % 251)
	}
	used := map[string]int64{}
	for _, file := range []File{
		{FilePlain, []byte("L0 former plaintext\x00\n\xE6\x97\xA7\xE5\x8E\x9F\xE4\xBB\xB6\n"), Project},
		{FileEncrypt, encrypted, Deep},
		{FileManifest, manifest, SharedRoot},
		{FileEmpty, []byte{}, Project},
		{FileTrashed, []byte("L0 recoverable trash"), PersonalRoot},
		{FileInTrash, []byte("L0 inside a trashed folder"), TrashedDir},
		{FileInternal, []byte("L0 internal only"), ViewerRoot},
		{FileExpired, []byte("L0 expired grant"), SharedRoot},
	} {
		f.Files[file.ID] = file
		folder := any(file.Folder)
		if file.ID == FileTrashed {
			folder = nil
		}
		exec(t, dsn, `INSERT INTO storage.files(id,drive_id,folder_id,original_folder_id,name,mime_type,blob_hash,size,is_trashed,created_by,updated_by,created_at,updated_at)
			VALUES($1,$2,$3,$3,$4,$5,$6,$7,$8,$9,$9,$10,$10)`, file.ID, driveOf(file.Folder), folder, "name-"+file.ID[len(file.ID)-8:],
			"application/octet-stream", BlobHash(file.Plaintext), len(file.Plaintext), file.ID == FileTrashed, Owner, later)
		used[driveOf(file.Folder)] += int64(len(file.Plaintext))
	}
	exec(t, dsn, `UPDATE storage.drives SET used_bytes=$2 WHERE id=$1`, Personal, used[Personal])
	// The shared drive's legacy counter is deliberately off by one byte.
	exec(t, dsn, `UPDATE storage.drives SET used_bytes=$2 WHERE id=$1`, Shared, used[Shared]+1)
	exec(t, dsn, `UPDATE storage.drives SET used_bytes=$2 WHERE id=$1`, ViewerDrive, used[ViewerDrive])

	for _, g := range []struct {
		id, subjectType, subject, resourceType, resourceID, role string
		by, expires                                              any
	}{
		{"50000000-0000-4000-8000-000000000001", "user", Owner, "drive", Shared, "owner", Owner, nil},
		{"50000000-0000-4000-8000-000000000002", "user", Viewer, "drive", Shared, "viewer", Owner, nil},
		{"50000000-0000-4000-8000-000000000003", "user", Viewer, "folder", SharedRoot, "commenter", Owner, nil},
		{"50000000-0000-4000-8000-000000000004", "user", Viewer, "file", FileEncrypt, "editor", Owner, nil},
		{"50000000-0000-4000-8000-000000000005", "group", GroupStaff, "folder", Deep, "contributor", Owner, nil},
		{"50000000-0000-4000-8000-000000000006", "group", Internal, "file", FileInternal, "viewer", Viewer, nil},
		{"50000000-0000-4000-8000-000000000007", "user", Member, "file", FileExpired, "editor", Owner, now.Add(-time.Hour)},
	} {
		exec(t, dsn, `INSERT INTO storage.role_grants(id,subject_type,subject_id,resource_type,resource_id,role,granted_by,granted_at,expires_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, g.id, g.subjectType, g.subject, g.resourceType, g.resourceID, g.role, g.by, now, g.expires)
	}
	for _, s := range []struct {
		id, item, kind, token  string
		phc                    any
		max, downloads, access *int64
		expires                any
		grant                  bool
	}{
		{ShareOpen, FileEncrypt, "file", "openlinktoken0000000000000001", nil, i64(5), i64(2), i64(7), nil, true},
		{SharePWCompat, FilePlain, "file", "compatlinktoken0000000000000002", PHC("share-secret", 32768, 2, 1), nil, i64(0), i64(0), nil, true},
		{SharePWReset, FileManifest, "file", "resetlinktoken00000000000000003", PHC("share-secret", 65536, 3, 2), nil, i64(0), i64(0), nil, true},
		{ShareDead, FilePlain, "file", "deadlinktoken000000000000000004", nil, nil, i64(0), i64(0), nil, false},
		{ShareExpired, FileEmpty, "file", "expiredlinktoken000000000000005", nil, nil, i64(0), i64(0), now.Add(-time.Minute), true},
		{ShareFolder, Project, "folder", "folderlinktoken0000000000000006", nil, nil, i64(0), i64(0), nil, true},
	} {
		exec(t, dsn, `INSERT INTO storage.shares(id,item_id,item_name,item_type,token,password_hash,created_at,created_by,access_count,max_downloads,download_count)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, s.id, s.item, "shared item", s.kind, s.token, s.phc,
			now.Add(-time.Hour).Unix(), Owner, s.access, s.max, s.downloads)
		if s.grant {
			exec(t, dsn, `INSERT INTO storage.role_grants(id,subject_type,subject_id,resource_type,resource_id,role,granted_by,granted_at,expires_at)
				VALUES($1,'token',$2,$3,$4,'viewer',$5,$6,$7)`, "60000000-0000-4000-8000-00000000000"+s.id[len(s.id)-1:], s.id, s.kind, s.item, Owner, now, s.expires)
		}
	}
	for i, version := range []int64{20240101000000, 20240201000000, 20240301000000} {
		h384 := sha512.New384()
		h384.Write([]byte{byte(i), 'm'})
		checksum := h384.Sum(nil)
		exec(t, dsn, `INSERT INTO public._sqlx_migrations(version,description,success,checksum,execution_time) VALUES($1,$2,true,$3,1)`,
			version, fmt.Sprintf("migration %d", i), checksum[:])
	}
}

const schema = `
CREATE SCHEMA auth; CREATE SCHEMA storage;
CREATE TABLE public._sqlx_migrations (version bigint PRIMARY KEY, description text, installed_on timestamptz DEFAULT now(),
  success boolean, checksum bytea, execution_time bigint);
CREATE TABLE auth.users (id uuid PRIMARY KEY, username text, email text NOT NULL, password_hash text, role text NOT NULL DEFAULT 'user',
  active boolean NOT NULL DEFAULT true, is_external boolean NOT NULL DEFAULT false, opaque_envelope bytea, federation_kind text,
  federation_issuer text, federation_subject text, force_password_change_at_next_login boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL);
CREATE TABLE auth.subject_groups (id uuid PRIMARY KEY, name text NOT NULL, description text, is_virtual boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL);
CREATE TABLE auth.subject_group_members (group_id uuid NOT NULL REFERENCES auth.subject_groups(id), member_user_id uuid REFERENCES auth.users(id),
  member_group_id uuid REFERENCES auth.subject_groups(id), CHECK (num_nonnulls(member_user_id, member_group_id) = 1));
CREATE TABLE storage.drives (id uuid PRIMARY KEY, kind text NOT NULL, default_for_user uuid, root_folder_id uuid, quota_bytes bigint,
  used_bytes bigint, policies jsonb NOT NULL DEFAULT '{}', created_at timestamptz NOT NULL);
CREATE TABLE storage.folders (id uuid PRIMARY KEY, drive_id uuid NOT NULL, parent_id uuid, name text NOT NULL, path text,
  is_trashed boolean NOT NULL DEFAULT false, created_by uuid, created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL);
CREATE TABLE storage.files (id uuid PRIMARY KEY, drive_id uuid NOT NULL, folder_id uuid, original_folder_id uuid, name text NOT NULL,
  mime_type text NOT NULL, blob_hash text NOT NULL, size bigint NOT NULL, is_trashed boolean NOT NULL DEFAULT false, created_by uuid,
  updated_by uuid, created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL);
CREATE TABLE storage.blobs (hash text PRIMARY KEY, size bigint NOT NULL);
CREATE TABLE storage.chunk_manifests (file_hash text PRIMARY KEY, total_size bigint NOT NULL, chunk_count integer NOT NULL,
  chunk_hashes text[], chunk_sizes bigint[]);
CREATE TABLE storage.role_grants (id uuid PRIMARY KEY, subject_type text NOT NULL, subject_id uuid NOT NULL, resource_type text NOT NULL,
  resource_id uuid NOT NULL, role text NOT NULL, granted_by uuid, granted_at timestamptz NOT NULL, expires_at timestamptz);
CREATE TABLE storage.shares (id uuid PRIMARY KEY, item_id uuid NOT NULL, item_name text, item_type text NOT NULL, token text NOT NULL UNIQUE,
  password_hash text, created_at bigint NOT NULL, created_by uuid NOT NULL, access_count bigint NOT NULL DEFAULT 0, max_downloads bigint,
  download_count bigint NOT NULL DEFAULT 0);
`

func seedObjects(t testing.TB, f *Fixture) {
	key := f.Keys[0]
	for id, file := range f.Files {
		if id == FileManifest {
			f.blobHashes[id] = BlobHash(file.Plaintext)
			cut := len(file.Plaintext) / 3
			pieces := [][]byte{file.Plaintext[:cut], file.Plaintext[cut : 2*cut], file.Plaintext[2*cut:]}
			hashes, sizes := make([]string, 0, 3), make([]int64, 0, 3)
			for i, piece := range pieces {
				raw := piece
				if i == 1 {
					raw = Encrypt(piece, key)
				}
				pieceHash := writeBlob(t, f.Objects, piece, raw)
				exec(t, f.legacyAdminDSN, `INSERT INTO storage.blobs(hash,size) VALUES($1,$2)`, pieceHash, len(piece))
				hashes, sizes = append(hashes, pieceHash), append(sizes, int64(len(piece)))
			}
			exec(t, f.legacyAdminDSN, `INSERT INTO storage.chunk_manifests(file_hash,total_size,chunk_count,chunk_hashes,chunk_sizes) VALUES($1,$2,$3,$4,$5)`,
				f.blobHashes[id], len(file.Plaintext), len(pieces), hashes, sizes)
			continue
		}
		raw := file.Plaintext
		if id == FileEncrypt {
			raw = Encrypt(file.Plaintext, key)
		}
		f.blobHashes[id] = writeBlob(t, f.Objects, file.Plaintext, raw)
		exec(t, f.legacyAdminDSN, `INSERT INTO storage.blobs(hash,size) VALUES($1,$2)`, f.blobHashes[id], len(file.Plaintext))
	}
}

// freeze installs the probe role and the database comment, then returns the
// ledger digest Open expects.
func freeze(t testing.TB, f *Fixture, db, roleName string) string {
	t.Helper()
	dsn := f.legacyAdminDSN
	password := hex.EncodeToString(random(t, 16))
	role := pgx.Identifier{roleName}.Sanitize()
	name := pgx.Identifier{db}.Sanitize()
	exec(t, dsn, fmt.Sprintf("COMMENT ON DATABASE %s IS '%s'", name, f.Snapshot))
	exec(t, dsn, fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD '%s'`, role, password))
	exec(t, dsn, fmt.Sprintf(`ALTER ROLE %s SET default_transaction_read_only = on`, role))
	exec(t, dsn, "REVOKE TEMP ON DATABASE "+name+" FROM PUBLIC")
	exec(t, dsn, "REVOKE CREATE ON SCHEMA public FROM PUBLIC")
	exec(t, dsn, fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", name, role))
	exec(t, dsn, fmt.Sprintf("GRANT USAGE ON SCHEMA public, auth, storage TO %s", role))
	exec(t, dsn, fmt.Sprintf(`GRANT SELECT ON public._sqlx_migrations, auth.users, auth.subject_groups, auth.subject_group_members,
		storage.drives, storage.files, storage.folders, storage.role_grants, storage.shares, storage.chunk_manifests, storage.blobs TO %s`, role))
	f.LegacyDSN = withDatabase(t, f.AdminDSN, db, url.UserPassword(roleName, password))
	var ledger []byte
	rows := query(t, dsn, `SELECT version, checksum FROM public._sqlx_migrations ORDER BY version`)
	for _, row := range rows {
		ledger = append(ledger, []byte(fmt.Sprintf("%d %x\n", row[0].(int64), row[1].([]byte)))...)
	}
	sum := sha256.Sum256(ledger)
	return hex.EncodeToString(sum[:])
}

func query(t testing.TB, dsn, sql string) [][]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, sql)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	var out [][]any
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
