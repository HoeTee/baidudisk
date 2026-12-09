package download_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
)

var modified = time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)

type member struct {
	name string
	data []byte
	mode os.FileMode // zero means a regular file
	gbk  bool        // store the name as GBK without the UTF-8 flag
}

// harness wires the download routes to a real object store and workspace;
// only authentication and the read pin are test doubles.
type harness struct {
	t        *testing.T
	server   *httptest.Server
	svc      *download.Service
	store    contract.ObjectStore
	files    map[contract.FileID]contract.Version
	names    map[contract.FileID]string
	pinned   atomic.Int32
	released atomic.Int32
}

// idleArchives satisfies the workspace contract without a database: the ZIP
// preview never touches the archive queue.
type idleArchives struct{}

func (idleArchives) Create(context.Context, contract.Principal, download.Request, download.Limits) (download.Job, bool, error) {
	return download.Job{}, false, download.ErrNoWork
}

func (idleArchives) Status(context.Context, contract.Principal, string) (download.Job, error) {
	return download.Job{}, download.ErrNotFound
}

func (idleArchives) AuthorizeContent(context.Context, contract.Principal, string) (download.Job, error) {
	return download.Job{}, download.ErrNotFound
}

func (idleArchives) Claim(context.Context) (download.Job, error) {
	return download.Job{}, download.ErrNoWork
}
func (idleArchives) CheckSources(context.Context, download.Job) error         { return nil }
func (idleArchives) Finish(context.Context, string, *download.Artifact) error { return nil }
func (idleArchives) CleanupCandidate(context.Context, []string) (string, error) {
	return "", download.ErrNoWork
}
func (idleArchives) Cleaned(context.Context, string) error       { return nil }
func (idleArchives) Recover(context.Context) error               { return nil }
func (idleArchives) ReconcilePath(context.Context, string) error { return nil }

func authenticate(r *http.Request, _ bool) (contract.Principal, error) {
	switch r.Header.Get("X-Test-Principal") {
	case "":
		return contract.Principal{}, download.ErrUnauthenticated
	case "external":
		return contract.Principal{UserID: "ext", Kind: contract.ExternalUser}, nil
	case "visitor":
		return contract.Principal{UserID: "visit", Kind: "share_visitor", Scopes: []string{"files:ro"}}, nil
	case "revoked":
		return contract.Principal{UserID: "revoked", Kind: contract.InternalUser}, nil
	default:
		return contract.Principal{UserID: "user", Kind: contract.InternalUser}, nil
	}
}

func (h *harness) pin(_ context.Context, p contract.Principal, id contract.FileID) (download.Original, error) {
	if p.UserID == "revoked" {
		return download.Original{}, download.ErrNotFound
	}
	v, ok := h.files[id]
	if !ok {
		return download.Original{}, download.ErrNotFound
	}
	h.pinned.Add(1)
	return download.Original{Version: v, Name: h.names[id], Release: func(context.Context) error {
		h.released.Add(1)
		return nil
	}}, nil
}

func newHarness(t *testing.T, objects contract.ObjectReader, store contract.ObjectStore) *harness {
	t.Helper()
	h := &harness{t: t, store: store, files: map[contract.FileID]contract.Version{}, names: map[contract.FileID]string{}}
	svc, err := download.Open(context.Background(), t.TempDir(), authenticate, h.pin, objects, idleArchives{}, download.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = svc.Close()
		if pinned, released := h.pinned.Load(), h.released.Load(); pinned != released {
			t.Errorf("read pins leaked or double-released: %d pinned, %d released", pinned, released)
		}
	})
	h.svc = svc
	mux := http.NewServeMux()
	download.Register(mux, svc)
	h.server = httptest.NewServer(mux)
	t.Cleanup(h.server.Close)
	return h
}

func newLocalHarness(t *testing.T) *harness {
	t.Helper()
	store, err := objectstore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return newHarness(t, store, store)
}

// put stores an object and registers it as a ZIP original named name.
func (h *harness) put(name string, data []byte) string {
	h.t.Helper()
	ref := contract.ObjectRef{Backend: objectstore.Backend, Key: download.NewID()}
	if h.store != nil {
		spec := contract.ObjectSpec{Ref: ref, SizeBytes: int64(len(data)), SHA256: sha256.Sum256(data)}
		if err := h.store.Put(context.Background(), spec, bytes.NewReader(data)); err != nil {
			h.t.Fatal(err)
		}
	}
	file := contract.FileID(download.NewID())
	h.files[file] = contract.Version{ID: contract.VersionID(download.NewID()), FileID: file, Object: ref, SizeBytes: int64(len(data)), MIMEType: "application/zip"}
	h.names[file] = name
	return string(file)
}

func buildZip(t *testing.T, members []member) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, m := range members {
		header := &zip.FileHeader{Name: m.name, Method: zip.Deflate, Modified: modified}
		if m.gbk {
			encoded, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(m.name))
			if err != nil {
				t.Fatal(err)
			}
			header.Name, header.NonUTF8 = string(encoded), true
		}
		if m.mode != 0 {
			header.SetMode(m.mode)
		}
		w, err := zw.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// patchDirectory rewrites one central-directory field, the way a crafted
// archive lies about a member without touching its bytes. Offsets: 10 is the
// compression method, 24 the uncompressed size.
func patchDirectory(t *testing.T, archive []byte, offset int, value uint32) []byte {
	t.Helper()
	eocd := bytes.LastIndex(archive, []byte("PK\x05\x06"))
	if eocd < 0 || eocd+22 > len(archive) {
		t.Fatal("archive has no end of central directory record")
	}
	dir := int(binary.LittleEndian.Uint32(archive[eocd+16:]))
	if !bytes.HasPrefix(archive[dir:], []byte("PK\x01\x02")) {
		t.Fatal("archive has no central directory")
	}
	patched := bytes.Clone(archive)
	binary.LittleEndian.PutUint32(patched[dir+offset:], value)
	return patched
}

func shrinkLimits(t *testing.T, extract int64, entries int) {
	t.Helper()
	extractBefore, entriesBefore := download.MaxExtractBytes, download.MaxArchiveEntries
	download.MaxExtractBytes, download.MaxArchiveEntries = extract, entries
	t.Cleanup(func() { download.MaxExtractBytes, download.MaxArchiveEntries = extractBefore, entriesBefore })
}

// try issues a request as principal and returns the whole body. body is nil
// when the server cut the response short.
func (h *harness) try(method, principal, path string) (*http.Response, []byte, error) {
	h.t.Helper()
	req, err := http.NewRequest(method, h.server.URL+path, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	if principal != "" {
		req.Header.Set("X-Test-Principal", principal)
	}
	resp, err := h.server.Client().Do(req)
	if err != nil {
		return nil, nil, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return resp, nil, err
	}
	return resp, body, nil
}

func (h *harness) do(method, principal, path string) (*http.Response, []byte) {
	h.t.Helper()
	resp, body, err := h.try(method, principal, path)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp, body
}

func q(value string) string { return url.QueryEscape(value) }

func entriesPath(fileID, prefix string) string {
	if prefix == "" {
		return "/api/files/" + fileID + "/archive-entries"
	}
	return "/api/files/" + fileID + "/archive-entries?prefix=" + q(prefix)
}

func contentPath(fileID, entry string) string {
	return "/api/files/" + fileID + "/archive-entries/content?path=" + q(entry)
}

// listing mirrors the published JSON rather than the Go types, so a renamed
// field fails here before any client sees it.
type wireEntry struct {
	Name            string  `json:"name"`
	Path            string  `json:"path"`
	IsDir           bool    `json:"is_dir"`
	SizeBytes       int64   `json:"size_bytes"`
	CompressedBytes int64   `json:"compressed_bytes"`
	ModifiedAt      *string `json:"modified_at"`
}

type listing struct {
	FileID       string      `json:"file_id"`
	FileName     string      `json:"file_name"`
	Prefix       string      `json:"prefix"`
	TotalEntries int         `json:"total_entries"`
	Entries      []wireEntry `json:"entries"`
}

func (h *harness) list(principal, path string) (listing, *http.Response, string) {
	h.t.Helper()
	resp, body := h.do("GET", principal, path)
	var result listing
	if err := json.Unmarshal(body, &result); err != nil {
		h.t.Fatalf("decode listing %s: %v", body, err)
	}
	return result, resp, string(body)
}

func expectError(t *testing.T, resp *http.Response, body []byte, status int, key string) {
	t.Helper()
	if resp.StatusCode != status {
		t.Fatalf("status = %d, want %d: %s", resp.StatusCode, status, body)
	}
	var failure struct {
		Type string `json:"error_type"`
	}
	if err := json.Unmarshal(body, &failure); err != nil || failure.Type != key {
		t.Fatalf("error_type = %q, want %q: %s", failure.Type, key, body)
	}
}

func names(entries []wireEntry) string {
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		result = append(result, entry.Name)
	}
	return strings.Join(result, "|")
}

func TestArchiveListingWalksNestedMembersAndDecodesNames(t *testing.T) {
	h := newLocalHarness(t)
	report, picture, deep := bytes.Repeat([]byte("report body "), 200), bytes.Repeat([]byte{0x5a, 0x00, 0xff}, 300), []byte("deep")
	id := h.put("资料包.zip", buildZip(t, []member{
		{name: "资料包/report.pdf", data: report},
		{name: "资料/图片.jpg", data: picture, gbk: true},
		{name: "资料包/子目录/deep.txt", data: deep},
		{name: "README.md", data: []byte("readme")},
		{name: "说明书.txt", data: []byte("说明")},
		{name: "empty/", data: nil},
	}))

	root, resp, raw := h.list("user", entriesPath(id, ""))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("root listing status = %d: %s", resp.StatusCode, raw)
	}
	if root.FileID != id || root.FileName != "资料包.zip" || root.Prefix != "" || root.TotalEntries != 6 {
		t.Fatalf("wrong listing envelope: %+v", root)
	}
	// Directories come first and parents the archive never recorded are
	// synthesized; the GBK name is decoded, so the client can address it.
	if got := names(root.Entries); got != "empty|资料|资料包|README.md|说明书.txt" {
		t.Fatalf("root entries = %s", got)
	}
	stamp := modified.Format(time.RFC3339)
	for _, entry := range root.Entries {
		recorded := entry.Name == "empty" || entry.Name == "README.md" || entry.Name == "说明书.txt"
		if recorded && (entry.ModifiedAt == nil || *entry.ModifiedAt != stamp) {
			t.Fatalf("%s lost its recorded mtime: %v", entry.Name, entry.ModifiedAt)
		}
		if !recorded && entry.ModifiedAt != nil {
			t.Fatalf("synthesized directory %s invented an mtime: %v", entry.Name, *entry.ModifiedAt)
		}
		if entry.IsDir != strings.HasSuffix(entry.Path, "/") {
			t.Fatalf("is_dir disagrees with the path for %+v", entry)
		}
	}

	inside, _, _ := h.list("user", entriesPath(id, "资料包/"))
	if inside.Prefix != "资料包/" || len(inside.Entries) != 2 || !inside.Entries[0].IsDir || inside.Entries[0].Path != "资料包/子目录/" {
		t.Fatalf("wrong 资料包/ listing: %+v", inside)
	}
	file := inside.Entries[1]
	if file.Path != "资料包/report.pdf" || file.IsDir || file.SizeBytes != int64(len(report)) || file.CompressedBytes <= 0 || file.CompressedBytes >= int64(len(report)) {
		t.Fatalf("wrong file row: %+v", file)
	}

	// A leading slash and a missing trailing slash both mean the same folder.
	for _, prefix := range []string{"资料包", "/资料包/", "./资料包/"} {
		if got, resp, _ := h.list("user", entriesPath(id, prefix)); resp.StatusCode != http.StatusOK || got.Prefix != "资料包/" {
			t.Fatalf("prefix %q resolved to %+v (%d)", prefix, got, resp.StatusCode)
		}
	}
	if got, _, _ := h.list("user", entriesPath(id, "资料/")); names(got.Entries) != "图片.jpg" {
		t.Fatalf("GBK member was not listed: %+v", got.Entries)
	}
	if got, resp, raw := h.list("user", entriesPath(id, "empty/")); resp.StatusCode != http.StatusOK || len(got.Entries) != 0 || !strings.Contains(raw, `"entries":[]`) {
		t.Fatalf("an empty recorded folder must be an empty list: %d %s", resp.StatusCode, raw)
	}
	if got, _, _ := h.list("user", entriesPath(id, "资料包/子目录/")); names(got.Entries) != "deep.txt" {
		t.Fatalf("deep member was not listed: %+v", got.Entries)
	}

	// A folder no member lives under is a miss, not an empty folder; a
	// traversal or malformed prefix is refused before anything is read.
	for _, prefix := range []string{"missing/", "资料包/report.pdf/"} {
		_, resp, raw := h.list("user", entriesPath(id, prefix))
		expectError(t, resp, []byte(raw), http.StatusNotFound, "not_found")
	}
	for _, prefix := range []string{"..", "a/../b", "C:/", "a//b", "docs%5Cx", "docs&prefix=.."} {
		_, resp, raw := h.list("user", "/api/files/"+id+"/archive-entries?prefix="+prefix)
		expectError(t, resp, []byte(raw), http.StatusBadRequest, "invalid_request")
	}
}

// seekOnly is an object stream that can seek but offers no ReadAt: the
// preview must fail cleanly instead of extracting the archive.
type seekOnly struct {
	io.Reader
	io.Seeker
}

func (seekOnly) Close() error { return nil }

type seekOnlyStore struct{ data []byte }

func (s seekOnlyStore) Open(context.Context, contract.ObjectRef) (contract.ReadSeekCloser, error) {
	r := bytes.NewReader(s.data)
	return seekOnly{Reader: r, Seeker: r}, nil
}

func TestArchiveEntryExtractStreamsExactBytes(t *testing.T) {
	h := newLocalHarness(t)
	report := bytes.Repeat([]byte("OxiCloud 报告\n"), 5000)
	picture := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 13}
	id := h.put("资料包.zip", buildZip(t, []member{
		{name: "资料包/report.pdf", data: report},
		{name: "资料/图片.jpg", data: picture, gbk: true},
		{name: "empty.txt", data: nil},
	}))
	for entry, want := range map[string][]byte{"资料包/report.pdf": report, "资料/图片.jpg": picture, "./empty.txt": nil} {
		resp, body := h.do("GET", "user", contentPath(id, entry))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("extract %q status = %d", entry, resp.StatusCode)
		}
		if sha256.Sum256(body) != sha256.Sum256(want) {
			t.Fatalf("extracted %q bytes differ from the archived member", entry)
		}
		if resp.ContentLength != int64(len(want)) || resp.Header.Get("Content-Length") != strconv.Itoa(len(want)) {
			t.Fatalf("extract %q declared the wrong length: %v / %q", entry, resp.ContentLength, resp.Header.Get("Content-Length"))
		}
		for header, value := range map[string]string{
			"Content-Type":           "application/octet-stream",
			"Cache-Control":          "no-store",
			"X-Content-Type-Options": "nosniff",
		} {
			if resp.Header.Get(header) != value {
				t.Fatalf("extract %q %s = %q, want %q", entry, header, resp.Header.Get(header), value)
			}
		}
	}

	// The download name is the member's own name, RFC 5987-encoded when it
	// is not ASCII, so a GBK archive member keeps its decoded Chinese name.
	resp, body := h.do("GET", "user", contentPath(id, "资料/图片.jpg"))
	if got := resp.Header.Get("Content-Disposition"); got != "attachment; filename=__.jpg; filename*=UTF-8''%E5%9B%BE%E7%89%87.jpg" {
		t.Fatalf("non-ASCII member name was not offered as RFC 5987: %q", got)
	}
	resp, _ = h.do("GET", "user", contentPath(id, "资料包/report.pdf"))
	if got := resp.Header.Get("Content-Disposition"); got != "attachment; filename=report.pdf" {
		t.Fatalf("ASCII member name disposition = %q", got)
	}

	// HEAD advertises the member without decompressing it.
	resp, body = h.do("HEAD", "user", contentPath(id, "资料包/report.pdf"))
	if resp.StatusCode != http.StatusOK || len(body) != 0 || resp.Header.Get("Content-Length") != strconv.Itoa(len(report)) {
		t.Fatalf("HEAD = %d %q %q", resp.StatusCode, body, resp.Header.Get("Content-Length"))
	}
	for _, entry := range []string{"资料包/missing.pdf", "资料包", "docs/link"} {
		resp, body := h.do("GET", "user", contentPath(id, entry))
		expectError(t, resp, body, http.StatusNotFound, "not_found")
	}
}

func TestArchiveEntryRefusesUnsafeMembers(t *testing.T) {
	h := newLocalHarness(t)
	id := h.put("evil.zip", buildZip(t, []member{
		{name: "../etc/passwd", data: []byte("x")},
		{name: "a/../../b", data: []byte("x")},
		{name: "/abs/path", data: []byte("x")},
		{name: "C:/windows/system32", data: []byte("x")},
		{name: "back\\slash.txt", data: []byte("x")},
		{name: "x\x00y", data: []byte("x")},
		{name: "docs/link", data: []byte("docs/real.txt"), mode: os.ModeSymlink | 0o777},
		{name: "docs/real.txt", data: []byte("real")},
		{name: "safe.txt", data: []byte("safe")},
		{name: "fifo", data: nil, mode: os.ModeNamedPipe | 0o600},
	}))

	// Every unsafe member is hidden from browsing, so the folder only an
	// unsafe member would have created never appears either.
	root, resp, raw := h.list("user", entriesPath(id, ""))
	if resp.StatusCode != http.StatusOK || names(root.Entries) != "docs|safe.txt" || root.TotalEntries != 2 {
		t.Fatalf("unsafe members leaked into the listing: %+v %s", root, raw)
	}
	if got, _, _ := h.list("user", entriesPath(id, "docs/")); names(got.Entries) != "real.txt" {
		t.Fatalf("symlink leaked into docs/: %+v", got.Entries)
	}

	for _, refusal := range []struct {
		entry  string
		status int
		key    string
	}{
		{"../etc/passwd", http.StatusBadRequest, "invalid_request"},
		{"a/../../b", http.StatusBadRequest, "invalid_request"},
		{"/abs/path", http.StatusBadRequest, "invalid_request"},
		{"C:/windows/system32", http.StatusBadRequest, "invalid_request"},
		{"back\\slash.txt", http.StatusBadRequest, "invalid_request"},
		{"x\x00y", http.StatusBadRequest, "invalid_request"},
		{"", http.StatusBadRequest, "invalid_request"},
		{"docs/", http.StatusBadRequest, "invalid_request"},
		{"docs/link", http.StatusNotFound, "not_found"},
		{"fifo", http.StatusNotFound, "not_found"},
		{"docs", http.StatusNotFound, "not_found"},
	} {
		resp, body := h.do("GET", "user", contentPath(id, refusal.entry))
		expectError(t, resp, body, refusal.status, refusal.key)
	}
	for _, query := range []string{"safe.txt&path=../etc/passwd", "%zz"} {
		resp, body := h.do("GET", "user", "/api/files/"+id+"/archive-entries/content?path="+query)
		expectError(t, resp, body, http.StatusBadRequest, "invalid_request")
	}
	resp, body := h.do("GET", "user", contentPath(id, "docs/real.txt"))
	if resp.StatusCode != http.StatusOK || string(body) != "real" {
		t.Fatalf("safe member stopped extracting: %d %q", resp.StatusCode, body)
	}
}

func TestArchiveEntryLimits(t *testing.T) {
	h := newLocalHarness(t)
	shrinkLimits(t, 1024, 3)
	bomb := bytes.Repeat([]byte{0}, 64<<10)

	// Declared size over the limit: refused before a byte is decompressed.
	id := h.put("bomb.zip", buildZip(t, []member{{name: "bomb.bin", data: bomb}}))
	resp, body := h.do("GET", "user", contentPath(id, "bomb.bin"))
	expectError(t, resp, body, http.StatusRequestEntityTooLarge, "entry_too_large")

	// A crafted header that understates the member: the declared size passes
	// the pre-check and streaming starts, but the archive/zip checksum reader
	// stops at the declared size, and the response must never finish as
	// though the file were complete. The client either sees the connection
	// cut before any status line, or a body shorter than its Content-Length.
	lying := h.put("lying.zip", patchDirectory(t, buildZip(t, []member{{name: "bomb.bin", data: bomb}}), 24, 10))
	if resp, body, err := h.try("GET", "user", contentPath(lying, "bomb.bin")); err == nil {
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("an understated header must pass the declared-size pre-check: %d %s", resp.StatusCode, body)
		}
		if body != nil && int64(len(body)) == resp.ContentLength {
			t.Fatalf("understated member was delivered as complete: %d bytes", len(body))
		}
	}

	// Entry count over the limit: refused for both listing and extraction.
	many := h.put("many.zip", buildZip(t, []member{{name: "a"}, {name: "b"}, {name: "c"}, {name: "d"}}))
	_, resp, raw := h.list("user", entriesPath(many, ""))
	expectError(t, resp, []byte(raw), http.StatusUnprocessableEntity, "too_many_entries")
	resp, body = h.do("GET", "user", contentPath(many, "a"))
	expectError(t, resp, body, http.StatusUnprocessableEntity, "too_many_entries")

	// A compression method the server cannot decode is an archive problem,
	// not an outage.
	unsupported := h.put("bz2.zip", patchDirectory(t, buildZip(t, []member{{name: "a.txt", data: []byte("hello")}}), 10, 12))
	resp, body = h.do("GET", "user", contentPath(unsupported, "a.txt"))
	expectError(t, resp, body, http.StatusUnprocessableEntity, "entry_unreadable")

	// Not a ZIP at all.
	for name, data := range map[string][]byte{
		"notes.txt":     []byte("plain text, not an archive"),
		"empty.zip":     nil,
		"truncated.zip": buildZip(t, []member{{name: "a"}})[:20],
	} {
		notZip := h.put(name, data)
		_, resp, raw := h.list("user", entriesPath(notZip, ""))
		expectError(t, resp, []byte(raw), http.StatusUnprocessableEntity, "not_a_zip")
		resp, body = h.do("GET", "user", contentPath(notZip, "a"))
		expectError(t, resp, body, http.StatusUnprocessableEntity, "not_a_zip")
	}
}

func TestArchiveEntryAuthorization(t *testing.T) {
	archive := buildZip(t, []member{{name: "docs/report.pdf", data: []byte("report")}})
	h := newLocalHarness(t)
	id := h.put("docs.zip", archive)
	entries, content := entriesPath(id, ""), contentPath(id, "docs/report.pdf")

	// Unauthenticated, out-of-scope and revoked callers are refused by the
	// same gate as the original download, before the archive is touched.
	_, resp, raw := h.list("", entries)
	expectError(t, resp, []byte(raw), http.StatusUnauthorized, "unauthenticated")
	_, resp, raw = h.list("external", entries)
	expectError(t, resp, []byte(raw), http.StatusForbidden, "forbidden")
	resp, body := h.do("GET", "external", content)
	expectError(t, resp, body, http.StatusForbidden, "forbidden")
	_, resp, raw = h.list("revoked", entries)
	expectError(t, resp, []byte(raw), http.StatusNotFound, "not_found")
	resp, body = h.do("GET", "revoked", content)
	expectError(t, resp, body, http.StatusNotFound, "not_found")
	_, resp, raw = h.list("user", entriesPath(download.NewID(), ""))
	expectError(t, resp, []byte(raw), http.StatusNotFound, "not_found")
	_, resp, raw = h.list("user", entriesPath("not-a-uuid", ""))
	expectError(t, resp, []byte(raw), http.StatusBadRequest, "invalid_request")
	resp, body = h.do("GET", "user", contentPath("not-a-uuid", "a"))
	expectError(t, resp, body, http.StatusBadRequest, "invalid_request")

	// A share visitor is admitted only through the composition's allowlist.
	_, resp, raw = h.list("visitor", entries)
	expectError(t, resp, []byte(raw), http.StatusForbidden, "forbidden")
	h.svc.AllowPrincipal(func(p contract.Principal, _ *http.Request) bool { return p.Kind == "share_visitor" })
	if got, resp, _ := h.list("visitor", entries); resp.StatusCode != http.StatusOK || names(got.Entries) != "docs" {
		t.Fatalf("allowed visitor could not list: %d %+v", resp.StatusCode, got)
	}

	// Extraction is a download of original bytes, so it passes delivery
	// admission exactly like the original route; browsing does not.
	h.svc.SetDeliveryAdmission(func(context.Context, contract.Principal, download.Delivery) error {
		return download.ErrForbidden
	})
	resp, body = h.do("GET", "user", content)
	expectError(t, resp, body, http.StatusForbidden, "forbidden")
	if got, resp, _ := h.list("user", entries); resp.StatusCode != http.StatusOK || names(got.Entries) != "docs" {
		t.Fatalf("admission must not gate browsing: %d %+v", resp.StatusCode, got)
	}
	var admitted atomic.Int32
	h.svc.SetDeliveryAdmission(func(_ context.Context, p contract.Principal, delivery download.Delivery) error {
		if p.Kind != contract.InternalUser || string(delivery.Version.FileID) != id || delivery.Name != "docs.zip" {
			t.Errorf("admission saw the wrong delivery: %+v", delivery)
		}
		admitted.Add(1)
		return nil
	})
	resp, body = h.do("GET", "user", content)
	if resp.StatusCode != http.StatusOK || string(body) != "report" || admitted.Load() != 1 {
		t.Fatalf("admitted extraction failed: %d %q", resp.StatusCode, body)
	}

	// An object store whose streams cannot be read at an offset is an
	// outage on our side, not a corrupt archive.
	opaque := newHarness(t, seekOnlyStore{data: archive}, nil)
	opaqueID := opaque.put("docs.zip", archive)
	_, resp, raw = opaque.list("user", entriesPath(opaqueID, ""))
	expectError(t, resp, []byte(raw), http.StatusServiceUnavailable, "unavailable")
	resp, body = opaque.do("GET", "user", contentPath(opaqueID, "docs/report.pdf"))
	expectError(t, resp, body, http.StatusServiceUnavailable, "unavailable")
}

func TestGBKAndUTF8NamesCoexistInOneFolder(t *testing.T) {
	h := newLocalHarness(t)
	payload := []byte("资料包内容")
	id := h.put("资料包.zip", buildZip(t, []member{
		{name: "资料包/说明书.txt", data: payload, gbk: true},
		{name: "资料包/utf8.txt", data: []byte("utf8")},
	}))
	if got, resp, _ := h.list("user", entriesPath(id, "")); resp.StatusCode != http.StatusOK || names(got.Entries) != "资料包" {
		t.Fatalf("GBK folder was not decoded: %+v (%d)", got.Entries, resp.StatusCode)
	}
	inside, _, _ := h.list("user", entriesPath(id, "资料包/"))
	if names(inside.Entries) != "utf8.txt|说明书.txt" {
		t.Fatalf("mixed-encoding folder listing = %+v", inside.Entries)
	}
	resp, body := h.do("GET", "user", contentPath(id, "资料包/说明书.txt"))
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, payload) {
		t.Fatalf("GBK-named member did not extract by its decoded name: %d %q", resp.StatusCode, body)
	}
}
