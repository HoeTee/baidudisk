package download

import (
	"archive/zip"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// MaxArchiveEntries bounds the central directory one preview parses. A var so
// tests can shrink it without building a ten-thousand-member archive.
var MaxArchiveEntries = 10_000

// MaxExtractBytes bounds the decompressed size of one extracted member, both
// as declared in the central directory and as actually streamed.
var MaxExtractBytes int64 = 256 << 20

var (
	ErrNotArchive      = &apiError{422, "not_a_zip", "The file is not a valid ZIP archive"}
	ErrTooManyEntries  = &apiError{422, "too_many_entries", "The archive has more entries than can be previewed"}
	ErrEntryTooLarge   = &apiError{413, "entry_too_large", "The archive entry exceeds the extraction size limit"}
	ErrEntryUnreadable = &apiError{422, "entry_unreadable", "The archive entry cannot be decoded"}
)

type ArchiveEntry struct {
	Name            string     `json:"name"`
	Path            string     `json:"path"`
	IsDir           bool       `json:"is_dir"`
	SizeBytes       int64      `json:"size_bytes"`
	CompressedBytes int64      `json:"compressed_bytes"`
	ModifiedAt      *time.Time `json:"modified_at"`
}

type ArchiveListing struct {
	FileID       string         `json:"file_id"`
	FileName     string         `json:"file_name"`
	Prefix       string         `json:"prefix"`
	TotalEntries int            `json:"total_entries"`
	Entries      []ArchiveEntry `json:"entries"`
}

// archiveIndex is the validated central directory: every member name is
// decoded and normalized once. A member that fails validation is dropped from
// the browsable set and remembered only so a later request for it can be
// explained.
type archiveIndex struct {
	files  map[string]*zip.File
	dirs   map[string]time.Time
	hidden map[string]struct{}
}

func indexArchive(zr *zip.Reader) *archiveIndex {
	idx := &archiveIndex{
		files:  make(map[string]*zip.File),
		dirs:   make(map[string]time.Time),
		hidden: make(map[string]struct{}),
	}
	gbk := simplifiedchinese.GBK.NewDecoder()
	for _, f := range zr.File {
		name := memberName(f, gbk)
		clean, isDir, ok := cleanMemberPath(f, name)
		if !ok {
			idx.hidden[strings.TrimSuffix(name, "/")] = struct{}{}
			continue
		}
		if isDir {
			if _, seen := idx.dirs[clean]; !seen {
				idx.dirs[clean] = f.Modified
			}
		} else if _, seen := idx.files[clean]; !seen {
			idx.files[clean] = f
		}
	}
	return idx
}

// memberName decodes a member name. The UTF-8 flag or valid UTF-8 wins;
// otherwise the bytes are GBK, the de-facto encoding of archives written by
// Chinese Windows tools. A name that decodes as neither is sanitized rather
// than shown as raw mojibake.
func memberName(f *zip.File, gbk *encoding.Decoder) string {
	if f.Flags&0x800 != 0 || utf8.ValidString(f.Name) {
		return f.Name
	}
	if decoded, err := gbk.String(f.Name); err == nil {
		return decoded
	}
	return strings.ToValidUTF8(f.Name, "\uFFFD")
}

// cleanMemberPath validates a decoded member name. ok is false for anything
// that must never be listed or extracted: absolute paths, parent or current
// directory segments, empty segments, backslashes, drive letters, NUL bytes,
// and symlinks or other special file types.
func cleanMemberPath(f *zip.File, name string) (string, bool, bool) {
	switch f.Mode() & os.ModeType {
	case 0, os.ModeDir:
	default:
		return "", false, false
	}
	clean, isDir, ok := cleanPath(name)
	if !ok {
		return "", false, false
	}
	return clean, isDir || f.Mode().IsDir(), true
}

// cleanPath normalizes a `/`-separated member path to `a/b/c` form, stripping
// a leading `./` and a trailing `/`. A trailing slash marks a directory.
func cleanPath(name string) (clean string, isDir bool, ok bool) {
	if name == "" || strings.ContainsRune(name, 0) || strings.Contains(name, `\`) {
		return "", false, false
	}
	for strings.HasPrefix(name, "./") {
		name = strings.TrimPrefix(name, "./")
	}
	isDir = strings.HasSuffix(name, "/")
	clean = strings.TrimSuffix(name, "/")
	if clean == "" || strings.HasPrefix(clean, "/") || len(clean) >= 2 && clean[1] == ':' && isASCIILetter(clean[0]) {
		return "", false, false
	}
	for _, segment := range strings.Split(clean, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return "", false, false
		}
	}
	return clean, isDir, true
}

func isASCIILetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

type archiveChild struct {
	name     string
	dir      bool
	file     *zip.File
	modified *time.Time
}

// children lists the direct children of prefix. Archives commonly omit the
// directory entries of nested members (`docs/report.pdf` without a `docs/`
// header), so parents are synthesized; modified is set only on a directory the
// archive recorded explicitly. exists is false when no member lives under
// prefix at all.
func (idx *archiveIndex) children(prefix string) (rows []archiveChild, exists bool) {
	byKey := make(map[string]*archiveChild)
	exists = prefix == ""
	if _, explicit := idx.dirs[strings.TrimSuffix(prefix, "/")]; explicit {
		exists = true
	}
	add := func(p string, dir bool, f *zip.File, modified *time.Time) {
		name, nested, ok := directChild(p, prefix)
		if !ok {
			return
		}
		exists = true
		key := prefix + name
		dir = dir || nested
		if dir {
			key += "/"
		}
		row, seen := byKey[key]
		if !seen {
			row = &archiveChild{name: name, dir: dir}
			byKey[key] = row
		}
		if nested {
			return
		}
		row.file, row.modified = f, modified
	}
	for p, f := range idx.files {
		add(p, false, f, &f.Modified)
	}
	for p, modified := range idx.dirs {
		add(p, true, nil, &modified)
	}
	rows = make([]archiveChild, 0, len(byKey))
	for _, row := range byKey {
		rows = append(rows, *row)
	}
	slices.SortFunc(rows, func(a, b archiveChild) int {
		switch {
		case a.dir != b.dir:
			if b.dir {
				return 1
			}
			return -1
		case !strings.EqualFold(a.name, b.name):
			return strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
		default:
			return strings.Compare(a.name, b.name)
		}
	})
	return rows, exists
}

// directChild maps a member path under prefix to its direct child name.
// nested is true when the member sits deeper, so the child is a directory.
func directChild(p, prefix string) (name string, nested bool, ok bool) {
	if !strings.HasPrefix(p, prefix) || len(p) == len(prefix) {
		return "", false, false
	}
	rest := p[len(prefix):]
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return rest[:i], true, true
	}
	return rest, false, true
}

// singleQuery reads a query parameter that may appear at most once.
func singleQuery(r *http.Request, key string) (string, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q[key]) > 1 {
		return "", ErrInvalid
	}
	return q.Get(key), nil
}

// archivePrefix normalizes the optional listing prefix: leading slashes are
// tolerated and a trailing slash is added, but every segment must be a plain
// name.
func archivePrefix(r *http.Request) (string, error) {
	raw, err := singleQuery(r, "prefix")
	if err != nil {
		return "", err
	}
	if raw = strings.TrimLeft(raw, "/"); raw == "" {
		return "", nil
	}
	clean, _, ok := cleanPath(raw)
	if !ok {
		return "", ErrInvalid
	}
	return clean + "/", nil
}

func (s *Service) archiveEntries(w http.ResponseWriter, r *http.Request) {
	p, err := s.principal(r, false)
	if err != nil {
		writeError(w, r, err)
		return
	}
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) {
		writeError(w, r, ErrInvalid)
		return
	}
	prefix, err := archivePrefix(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	file, release, err := s.pinOriginal(r, p, id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	defer release()
	zr, closeArchive, err := s.readArchive(r, file, id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	defer closeArchive()
	idx := indexArchive(zr)
	rows, exists := idx.children(prefix)
	if !exists {
		writeError(w, r, ErrNotFound)
		return
	}
	entries := make([]ArchiveEntry, 0, len(rows))
	for _, row := range rows {
		entry := ArchiveEntry{Name: row.name, Path: prefix + row.name, IsDir: row.dir, ModifiedAt: row.modified}
		if row.dir {
			entry.Path += "/"
		} else {
			entry.SizeBytes, entry.CompressedBytes = clampInt64(row.file.UncompressedSize64), clampInt64(row.file.CompressedSize64)
		}
		entries = append(entries, entry)
	}
	writeJSON(w, http.StatusOK, ArchiveListing{
		FileID: id, FileName: file.Name, Prefix: prefix,
		TotalEntries: len(idx.files) + len(idx.dirs), Entries: entries,
	})
}

func (s *Service) archiveEntryContent(w http.ResponseWriter, r *http.Request) {
	p, err := s.principal(r, false)
	if err != nil {
		writeError(w, r, err)
		return
	}
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) {
		writeError(w, r, ErrInvalid)
		return
	}
	raw, err := singleQuery(r, "path")
	entryPath, isDir, ok := cleanPath(raw)
	if err != nil || !ok || isDir {
		slog.Info("archive entry path rejected", "target", "audit", "event", "download.archive_entry_rejected",
			"reason", "unsafe_path", "caller_id", p.UserID, "resource_id", id)
		writeError(w, r, ErrInvalid)
		return
	}
	file, release, err := s.pinOriginal(r, p, id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	defer release()
	zr, closeArchive, err := s.readArchive(r, file, id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	defer closeArchive()
	idx := indexArchive(zr)
	entry, found := idx.files[entryPath]
	if !found {
		if _, unsafe := idx.hidden[entryPath]; unsafe {
			slog.Info("archive entry rejected", "target", "audit", "event", "download.archive_entry_rejected",
				"reason", "unsafe_entry", "caller_id", p.UserID, "resource_id", id)
		}
		writeError(w, r, ErrNotFound)
		return
	}
	if entry.UncompressedSize64 > uint64(MaxExtractBytes) {
		writeError(w, r, ErrEntryTooLarge)
		return
	}
	if s.admit != nil {
		if err := s.admit(r.Context(), p, Delivery{Version: file.Version, Name: file.Name}); err != nil {
			writeError(w, r, err)
			return
		}
	}
	content, err := entry.Open()
	if err != nil {
		writeError(w, r, ErrEntryUnreadable)
		return
	}
	defer content.Close()
	size := int64(entry.UncompressedSize64)
	h := w.Header()
	h.Set("Content-Disposition", disposition(path.Base(entryPath)))
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	n, err := io.Copy(w, io.LimitReader(content, MaxExtractBytes+1))
	if err != nil || n != size || n > MaxExtractBytes {
		if r.Context().Err() != nil {
			// The client went away; the server closes the connection itself.
			return
		}
		// A member that decompresses to anything other than its declared size
		// (a bomb whose header lies, a truncated stream) must never reach the
		// client as a complete file: drop the connection instead of finishing
		// the body, so the short Content-Length reads as a failed download.
		slog.Warn("archive entry stream aborted", "version_id", file.Version.ID, "error", err, "written", n, "declared", size)
		panic(http.ErrAbortHandler)
	}
}

func clampInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

// readArchive parses the central directory of a pinned ZIP original without
// extracting anything. The returned function closes the object stream.
func (s *Service) readArchive(r *http.Request, file Original, id string) (*zip.Reader, func(), error) {
	v := file.Version
	if string(v.FileID) != id || !uuidPattern.MatchString(string(v.ID)) || v.SizeBytes < 0 || v.SizeBytes >= 1<<53 {
		return nil, nil, ErrUnavailable
	}
	stream, err := s.objects.Open(r.Context(), v.Object)
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) (*zip.Reader, func(), error) {
		closeStream(stream)
		return nil, nil, err
	}
	ra, ok := stream.(io.ReaderAt)
	if !ok {
		return fail(ErrUnavailable)
	}
	// Unsafe member names are refused by indexArchive, so ErrInsecurePath (a
	// GODEBUG-gated pre-check) still yields a usable reader.
	zr, err := zip.NewReader(ra, v.SizeBytes)
	if err != nil && (!errors.Is(err, zip.ErrInsecurePath) || zr == nil) {
		return fail(ErrNotArchive)
	}
	if len(zr.File) > MaxArchiveEntries {
		return fail(ErrTooManyEntries)
	}
	return zr, func() { closeStream(stream) }, nil
}
