package download_test

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	dl "github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/legacy"
	pg "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
)

func TestArchivedLegacyEncryptedRange(t *testing.T) {
	fixture := os.Getenv("OXICLOUD_D1_L0_FIXTURE")
	if fixture == "" {
		t.Skip("set OXICLOUD_D1_L0_FIXTURE to the frozen L0 candidate-3 capture")
	}
	pool := database(t)
	var manifest struct {
		Files map[string]struct {
			ID, Name string
			Size     int64
			SHA256   contract.SHA256
		}
	}
	loadJSON(t, filepath.Join(fixture, "fixture-manifest.json"), &manifest)
	entry, ok := manifest.Files["encrypted"]
	if !ok || entry.ID != "e805bbae-4d99-4960-a9d1-7a01caccd3f5" || entry.Size != 65553 {
		t.Fatalf("unexpected L0 encrypted fixture identity: %+v", entry)
	}
	var reference map[string]struct {
		Status, Bytes int
		SHA256        contract.SHA256
	}
	loadJSON(t, filepath.Join(fixture, "rust-bytes.json"), &reference)
	const piece = "10748b2436625a30754f9c815a6977aae5dda7beab643825ddb31494521d6ce2"
	const locator = ".blobs/10/" + piece + ".blob"
	sourcePath := t.TempDir()
	extractCaptured(t, filepath.Join(fixture, "objects.tar"), sourcePath, locator)
	objects, err := os.OpenRoot(sourcePath)
	must(t, err)
	t.Cleanup(func() { objects.Close() })
	spool := t.TempDir()
	layout := legacy.Layout{Hash: piece, Size: entry.Size}
	testKey := make([]byte, 32)
	for i := range testKey {
		testKey[i] = byte(i)
	}
	reader, err := legacy.NewReader(objects, spool, layout, [][]byte{testKey})
	must(t, err)
	_, err = pool.Exec(t.Context(), `INSERT INTO oxi_go.fixture_files (id,version,name,key,size,digest)
		VALUES ($1,$2,$3,$4,$5,$6)`, entry.ID, v1, entry.Name, layout.Ref().Key, entry.Size, entry.SHA256[:])
	must(t, err)
	pgOriginal := pg.Originals(pool, catalog{})
	pin := func(ctx context.Context, p contract.Principal, id contract.FileID) (dl.Original, error) {
		original, err := pgOriginal(ctx, p, id)
		if err == nil {
			original.Version.Object.Backend = legacy.LocalBackend
			original.Version.MIMEType = "application/octet-stream"
		}
		return original, err
	}
	svc, err := dl.Open(t.Context(), t.TempDir(), authenticate, pin, reader, pg.Store{Pool: pool, Catalog: catalog{}}, dl.DefaultLimits())
	must(t, err)
	t.Cleanup(func() { must(t, svc.Close()) })
	server := serverFor(t, svc, nil)
	path := "/api/files/" + entry.ID + "?original=true"
	whole := check(t, server, "GET", path, owner, nil, 200)
	if int64(len(whole.body)) != entry.Size || sha256.Sum256(whole.body) != entry.SHA256 ||
		sha256.Sum256(whole.body) != reference["whole-encrypted"].SHA256 {
		t.Fatal("whole original differs from Rust capture")
	}
	rangeResponse := check(t, server, "GET", path, owner, map[string]string{"Range": "bytes=65533-65547"}, 206)
	want := reference["span-encrypted"]
	digest := sha256.Sum256(rangeResponse.body)
	if rangeResponse.status != want.Status || len(rangeResponse.body) != want.Bytes || digest != want.SHA256 ||
		fmt.Sprintf("%x", digest) != "07142c6044da0bfb2faf7c583a9c41df0b4e45c9a38e807e88389cf873142b1a" ||
		rangeResponse.header.Get("Content-Range") != "bytes 65533-65547/65553" {
		t.Fatalf("wrong encrypted range status=%d headers=%v bytes=%d sha256=%x",
			rangeResponse.status, rangeResponse.header, len(rangeResponse.body), digest)
	}
	contents, err := os.ReadDir(spool)
	must(t, err)
	if len(contents) != 0 {
		t.Fatal("legacy plaintext spool survived response")
	}
	t.Logf("T10 actual L0 OXCPT capture, HTTP %d, %s, %d plaintext bytes, sha256=%x",
		rangeResponse.status, rangeResponse.header.Get("Content-Range"), len(rangeResponse.body), digest)
}

func loadJSON(t *testing.T, path string, out any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	must(t, err)
	must(t, json.Unmarshal(raw, out))
}

func extractCaptured(t *testing.T, archivePath, root, locator string) {
	t.Helper()
	input, err := os.Open(archivePath)
	must(t, err)
	defer input.Close()
	hash := sha256.New()
	_, err = io.Copy(hash, input)
	must(t, err)
	if fmt.Sprintf("%x", hash.Sum(nil)) != "edc6a07a1ac0bbc5380a9b57bd094f988778d9631ad0430e8093d396f89076b3" {
		t.Fatal("object archive differs from L0 report")
	}
	_, err = input.Seek(0, io.SeekStart)
	must(t, err)
	r := tar.NewReader(input)
	for {
		h, err := r.Next()
		must(t, err)
		if strings.TrimPrefix(h.Name, "./") != locator {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size != 65596 {
			t.Fatalf("unexpected OXCPT capture type or size: %+v", h)
		}
		object, err := io.ReadAll(r)
		must(t, err)
		out := filepath.Join(root, filepath.FromSlash(locator))
		must(t, os.MkdirAll(filepath.Dir(out), 0700))
		must(t, os.WriteFile(out, object, 0400))
		return
	}
}
