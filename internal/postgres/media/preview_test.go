package media_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/media"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	pgmedia "github.com/AtalayaLabs/OxiCloud/internal/postgres/media"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const password = "fixture password for R3P"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixturePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("OXICLOUD_R3P_TEST_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_R3P_TEST_PG to the disposable loopback oxi_media database")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "oxi_media" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("fixture requires its loopback oxi_media database")
	}
	admin, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(admin.Close)
	name := "r3p_" + strings.ReplaceAll(core.NewID(), "-", "")
	quoted := pgx.Identifier{name}.Sanitize()
	_, err = admin.Exec(t.Context(), "CREATE DATABASE "+quoted)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := admin.Exec(ctx, "DROP DATABASE "+quoted)
		must(t, err)
	})
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	must(t, err)
	t.Cleanup(pool.Close)
	t.Logf("fresh PostgreSQL database %s on loopback port %d", name, cfg.ConnConfig.Port)
	return pool
}

type fixture struct {
	pool                 *pgxpool.Pool
	store                core.Store
	objects              *objectstore.Local
	api                  *webbase.API
	originals            *http.ServeMux
	uploads              *upload.Service
	root, drive, owner   string
	member, fixtureFiles string
}

func start(t *testing.T) fixture {
	t.Helper()
	pool := fixturePool(t)
	parent := os.Getenv("OXICLOUD_R3P_ARTIFACTS")
	if parent == "" {
		t.Fatal("set OXICLOUD_R3P_ARTIFACTS to the directory with tone.wav and seek.webm")
	}
	root, err := os.MkdirTemp(parent, "fixture-")
	must(t, err)
	paths := migrations.Paths{Objects: filepath.Join(root, "objects"), Staging: filepath.Join(root, "staging"), Archives: filepath.Join(root, "archives")}
	for _, path := range []string{paths.Objects, paths.Staging, paths.Archives} {
		must(t, os.Mkdir(path, 0700))
	}
	ctx := t.Context()
	must(t, migrations.Apply(ctx, pool, paths))
	store := core.Store{Pool: pool, BrowserIdentity: true, LibraryMarks: true}
	hash := core.HashPassword(password, nil)
	owner, err := store.Setup(ctx, "r3p-owner", "r3p-owner@example.invalid", hash)
	must(t, err)
	f := fixture{pool: pool, store: store, owner: owner.ID, member: core.NewID(), fixtureFiles: parent}
	must(t, pool.QueryRow(ctx, "SELECT id,root_id FROM oxi_go.drives WHERE default_for=$1", owner.ID).Scan(&f.drive, &f.root))
	_, err = pool.Exec(ctx, `INSERT INTO oxi_go.users(id,username,email,password,role)
		VALUES($1,'r3p-member','r3p-member@example.invalid',$2,'user')`, f.member, hash)
	must(t, err)
	_, err = pool.Exec(ctx, "INSERT INTO oxi_go.user_quota(id) VALUES($1)", f.member)
	must(t, err)
	f.api, err = webbase.New(store, "r3p-fixture", "")
	must(t, err)
	f.objects, err = objectstore.New(paths.Objects)
	must(t, err)
	t.Cleanup(func() { must(t, f.objects.Close()) })
	repository, err := pgupload.New(pool, store, store, store, objectstore.Backend, pgupload.DefaultLimits())
	must(t, err)
	repository.RequireContinuationAuthorization()
	f.uploads, err = upload.NewService(repository, f.objects, paths.Staging, upload.DefaultConfig())
	must(t, err)
	archives, err := download.Open(ctx, paths.Archives, f.api.AuthenticateDownload, pgdownload.Originals(pool, store), f.objects,
		pgdownload.Store{Pool: pool, Catalog: store}, download.DefaultLimits())
	must(t, err)
	t.Cleanup(func() { must(t, archives.Close()) })
	f.originals = http.NewServeMux()
	download.Register(f.originals, archives)
	return f
}

func (f fixture) publish(t *testing.T, id, name, typ string, data []byte) string {
	t.Helper()
	ref, version := contract.ObjectRef{Backend: objectstore.Backend, Key: core.NewID()}, core.NewID()
	digest := sha256.Sum256(data)
	must(t, f.objects.Put(t.Context(), contract.ObjectSpec{Ref: ref, SizeBytes: int64(len(data)), SHA256: digest}, bytes.NewReader(data)))
	must(t, pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		if _, err := tx.Exec(ctx, "INSERT INTO oxi_go.objects(backend,key,size,sha256) VALUES($1,$2,$3,$4)", ref.Backend, ref.Key, len(data), digest[:]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id,current_version)
			VALUES($1,$2,$3,'file',$4,$5,$6) ON CONFLICT(id) DO UPDATE SET current_version=excluded.current_version`,
			id, f.drive, f.root, name, f.owner, version); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO oxi_go.versions(id,file_id,backend,object_key,mime) VALUES($1,$2,$3,$4,$5)", version, id, ref.Backend, ref.Key, typ); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE oxi_go.user_quota SET used=used+$2 WHERE id=$1", f.owner, len(data)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE oxi_go.drive_quota SET used=used+$2 WHERE id=$1", f.drive, len(data))
		return err
	}))
	return ref.Key
}

func pngFixture(t *testing.T, shade uint8) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 400, 200))
	for y := range 200 {
		for x := range 400 {
			img.SetNRGBA(x, y, color.NRGBA{shade, uint8(x), uint8(y), 255})
		}
	}
	var data bytes.Buffer
	must(t, png.Encode(&data, img))
	return data.Bytes()
}

type gatedWriter struct {
	http.ResponseWriter
	started, resume chan struct{}
}

type meter struct {
	contract.ObjectReader
	read atomic.Int64
}

func (m *meter) Open(ctx context.Context, ref contract.ObjectRef) (contract.ReadSeekCloser, error) {
	src, err := m.ObjectReader.Open(ctx, ref)
	if err != nil {
		return nil, err
	}
	return meteredStream{src, &m.read}, nil
}

type meteredStream struct {
	contract.ReadSeekCloser
	total *atomic.Int64
}

func (s meteredStream) Read(p []byte) (int, error) {
	n, err := s.ReadSeekCloser.Read(p)
	s.total.Add(int64(n))
	return n, err
}

func (w *gatedWriter) Write(p []byte) (int, error) {
	if w.started != nil {
		close(w.started)
		w.started = nil
		<-w.resume
	}
	return w.ResponseWriter.Write(p)
}

func TestPreviewPostgresHTTP(t *testing.T) {
	f := start(t)
	picture, video, audio, unsafe, pdfID := core.NewID(), core.NewID(), core.NewID(), core.NewID(), core.NewID()
	pixels := pngFixture(t, 32)
	movie, err := os.ReadFile(filepath.Join(f.fixtureFiles, "seek.webm"))
	must(t, err)
	tone, err := os.ReadFile(filepath.Join(f.fixtureFiles, "tone.wav"))
	must(t, err)
	f.publish(t, picture, "图片.png", "image/png", pixels)
	oldKey := f.publish(t, video, "视频.webm", "video/webm", movie)
	f.publish(t, audio, "音频.wav", "audio/wav", tone)
	f.publish(t, unsafe, "disguised.png", "image/png", []byte("<html><script>1</script>"))
	pdf := sourcePDF()
	f.publish(t, pdfID, "文档.pdf", "application/pdf", pdf)
	_, err = f.pool.Exec(t.Context(), "INSERT INTO oxi_go.grants(id,node_id,user_id,level) VALUES($1,$2,$3,1)", core.NewID(), picture, f.member)
	must(t, err)
	var renderer media.PDFRenderer
	if os.Getenv("OXICLOUD_R3P_PDF") == "1" {
		renderer = fixturePDF{filepath.Join(f.fixtureFiles, "pdf-python")}
	}
	metered := &meter{ObjectReader: f.objects}
	preview, err := media.New(media.Config{Authenticate: f.api.AuthenticateDownload, Pin: pgmedia.PreviewPins(f.store), Objects: metered, Thumbnails: true, Concurrency: 4, PDF: renderer})
	must(t, err)
	mux := http.NewServeMux()
	f.api.Register(mux, f.originals)
	upload.Register(mux, f.uploads, f.api.AuthenticateUpload)
	media.Register(mux, preview)
	mux.HandleFunc("GET /r3p-fixture", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<img src="/api/web/files/%s/preview"><video src="/api/web/files/%s/preview" muted></video><audio src="/api/web/files/%s/preview" muted></audio>
			<a href="/api/files/%s?original=true">Save original</a><a href="/api/files/%s?original=true">Save video</a>`, picture, video, audio, picture, video)
		if renderer != nil {
			fmt.Fprintf(w, `<canvas data-pdf="/api/web/files/%s/preview"></canvas>`, pdfID)
		}
	})
	if renderer != nil {
		mux.Handle("GET /r3p-pdfjs/", http.StripPrefix("/r3p-pdfjs/", http.FileServer(http.Dir(filepath.Join(f.fixtureFiles, "node_modules", "pdfjs-dist", "build")))))
	}
	started, resume := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-R3P-Pause") == "1" {
			w = &gatedWriter{w, started, resume}
		}
		mux.ServeHTTP(w, r)
	}))
	defer server.Close()
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	t.Logf("loopback HTTP at %s", server.URL)
	owner := login(t, server.URL, "r3p-owner")
	member := login(t, server.URL, "r3p-member")
	previewURL := "/api/web/files/" + picture + "/preview"
	thumb := "/api/files/" + picture + "/thumbnail/"
	_, head := request(t, member, server.URL, "HEAD", previewURL, nil, 200)
	if head.Get("Content-Disposition") != "inline" || head.Get("Cache-Control") != "private, no-cache" || head.Get("Content-Type") != "image/png" {
		t.Fatalf("unexpected preview headers: %v", head)
	}
	request(t, member, server.URL, "GET", previewURL, map[string]string{"If-None-Match": head.Get("ETag")}, 304)
	logo, icon := request(t, member, server.URL, "GET", thumb+"icon", nil, 200)
	cfg, err := png.DecodeConfig(bytes.NewReader(logo))
	must(t, err)
	_, large := request(t, member, server.URL, "GET", thumb+"large", nil, 200)
	if cfg.Width != 64 || cfg.Height != 32 || icon.Get("ETag") == large.Get("ETag") || large.Get("ETag") == head.Get("ETag") {
		t.Fatal("thumbnail variants collapsed")
	}
	_, err = f.pool.Exec(t.Context(), "UPDATE oxi_go.drives SET downloadable=false WHERE id=$1", f.drive)
	must(t, err)
	request(t, owner, server.URL, "GET", "/api/files/"+picture+"?original=true", nil, 404)
	request(t, owner, server.URL, "HEAD", previewURL, nil, 200)
	_, err = f.pool.Exec(t.Context(), "UPDATE oxi_go.drives SET downloadable=true WHERE id=$1", f.drive)
	must(t, err)
	request(t, owner, server.URL, "GET", "/api/web/files/"+unsafe+"/preview", nil, 415)
	pdfURL := "/api/web/files/" + pdfID + "/preview"
	if renderer == nil {
		request(t, owner, server.URL, "GET", pdfURL, nil, 415)
	} else {
		rendered, h := request(t, owner, server.URL, "GET", pdfURL, nil, 200)
		if h.Get("Content-Type") != "application/pdf" || bytes.Contains(rendered, []byte("/Annots")) ||
			bytes.Contains(rendered, []byte("example.invalid")) || !bytes.Contains(rendered, []byte("/Subtype /Image")) {
			t.Fatal("PDF representation carried source objects or lost raster pixels")
		}
		t.Logf("PDF original %d bytes SHA-256 %x, raster PDF %d bytes SHA-256 %x", len(pdf), sha256.Sum256(pdf), len(rendered), sha256.Sum256(rendered))
	}
	vpath := "/api/web/files/" + video + "/preview"
	beforeRange := metered.read.Load()
	span, rangeHead := request(t, owner, server.URL, "GET", vpath, map[string]string{"Range": "bytes=100-149"}, 206)
	if !bytes.Equal(span, movie[100:150]) || rangeHead.Get("Content-Range") != fmt.Sprintf("bytes 100-149/%d", len(movie)) {
		t.Fatal("preview range returned different bytes")
	}
	read := metered.read.Load() - beforeRange
	if read != 512+int64(len(span)) {
		t.Fatalf("local adapter read %d bytes for a %d-byte range", read, len(span))
	}
	t.Logf("local object read %d bytes for a %d-byte preview range, including the 512-byte type probe", read, len(span))
	suffix, _ := request(t, owner, server.URL, "GET", vpath, map[string]string{"Range": "bytes=-15", "If-Range": rangeHead.Get("ETag")}, 206)
	if !bytes.Equal(suffix, movie[len(movie)-15:]) {
		t.Fatal("matching If-Range returned the wrong suffix")
	}
	request(t, owner, server.URL, "GET", vpath, map[string]string{"Range": "bytes=-0"}, 416)
	t.Logf("video %s SHA-256 %x, span SHA-256 %x", rangeHead.Get("Content-Range"), sha256.Sum256(movie), sha256.Sum256(span))
	if os.Getenv("OXICLOUD_R3P_PLAYWRIGHT") == "1" {
		runBrowser(t, f.fixtureFiles, server.URL, "old", pixels, movie)
	}
	op := "/api/files/" + video + "?original=true"
	req, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+op, nil)
	must(t, err)
	req.Header.Set("X-R3P-Pause", "1")
	type result struct {
		res *http.Response
		err error
	}
	old := make(chan result, 1)
	go func() {
		res, err := owner.Do(req)
		old <- result{res, err}
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("original response never reached its first write")
	}
	var pins int
	must(t, f.pool.QueryRow(t.Context(), "SELECT count(*) FROM oxi_go.object_pins WHERE object_key=$1", oldKey).Scan(&pins))
	if pins != 1 {
		t.Fatalf("old admitted generation has %d pins", pins)
	}
	replacement := append(bytes.Clone(movie), 0xec, 0x80) // EBML Void element, no data.
	f.replace(t, owner, server.URL, video, "视频.webm", replacement)
	whole, replacementHead := request(t, owner, server.URL, "GET", vpath, map[string]string{
		"Range": "bytes=100-149", "If-Range": rangeHead.Get("ETag"),
	}, 200)
	if !bytes.Equal(whole, replacement) || replacementHead.Get("ETag") == rangeHead.Get("ETag") {
		t.Fatal("stale If-Range failed to select the new generation")
	}
	close(resume)
	outcome := <-old
	must(t, outcome.err)
	saved, err := io.ReadAll(outcome.res.Body)
	must(t, err)
	must(t, outcome.res.Body.Close())
	if outcome.res.StatusCode != 200 || !bytes.Equal(saved, movie) {
		t.Fatal("admitted original changed during replacement")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		must(t, f.pool.QueryRow(t.Context(), "SELECT count(*) FROM oxi_go.object_pins WHERE object_key=$1", oldKey).Scan(&pins))
		if pins == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("old generation retained %d response pins", pins)
		}
		time.Sleep(10 * time.Millisecond)
	}
	replacementOriginal, _ := request(t, owner, server.URL, "GET", op, nil, 200)
	if !bytes.Equal(replacementOriginal, replacement) {
		t.Fatal("replacement original differs")
	}
	t.Logf("old admitted original %d bytes SHA-256 %x, new original %d bytes SHA-256 %x", len(saved), sha256.Sum256(saved), len(replacementOriginal), sha256.Sum256(replacementOriginal))
	if os.Getenv("OXICLOUD_R3P_PLAYWRIGHT") == "1" {
		runBrowser(t, f.fixtureFiles, server.URL, "new", pixels, replacement)
	}
	f.replace(t, owner, server.URL, picture, "图片.png", pngFixture(t, 245))
	newLogo, newIcon := request(t, member, server.URL, "GET", thumb+"icon", map[string]string{"If-None-Match": icon.Get("ETag")}, 200)
	if bytes.Equal(logo, newLogo) || newIcon.Get("ETag") == icon.Get("ETag") {
		t.Fatal("source replacement reused thumbnail")
	}
	_, beforeRevoke := request(t, member, server.URL, "HEAD", previewURL, nil, 200)
	_, err = f.pool.Exec(t.Context(), "DELETE FROM oxi_go.grants WHERE node_id=$1 AND user_id=$2", picture, f.member)
	must(t, err)
	beforeRevokeReads := metered.read.Load()
	for path, etag := range map[string]string{previewURL: beforeRevoke.Get("ETag"), thumb + "icon": newIcon.Get("ETag")} {
		for _, method := range []string{"GET", "HEAD"} {
			_, h := request(t, member, server.URL, method, path, map[string]string{"If-None-Match": etag, "Range": "bytes=0-4"}, 404)
			if h.Get("ETag") != "" || h.Get("Content-Range") != "" || h.Get("Cache-Control") != "no-store" {
				t.Fatalf("revoked request leaked a cached representation: %v", h)
			}
		}
	}
	if metered.read.Load() != beforeRevokeReads {
		t.Fatal("revoked requests opened a generation")
	}
	_, err = f.pool.Exec(t.Context(), "UPDATE oxi_go.sessions SET scopes=ARRAY['profile:ro'] WHERE user_id=$1", f.owner)
	must(t, err)
	request(t, owner, server.URL, "GET", vpath, map[string]string{"If-None-Match": replacementHead.Get("ETag")}, 403)
}

func login(t *testing.T, base, user string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	must(t, err)
	c := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	data, err := json.Marshal(map[string]string{"username": user, "password": password})
	must(t, err)
	request(t, c, base, "POST", "/api/auth/login", map[string]string{"Origin": base, "Content-Type": "application/json"}, 200, data)
	return c
}

func request(t *testing.T, c *http.Client, base, method, path string, headers map[string]string, want int, data ...[]byte) ([]byte, http.Header) {
	t.Helper()
	var body io.Reader
	if len(data) > 0 {
		body = bytes.NewReader(data[0])
	}
	r, err := http.NewRequestWithContext(t.Context(), method, base+path, body)
	must(t, err)
	for key, value := range headers {
		r.Header.Set(key, value)
	}
	res, err := c.Do(r)
	must(t, err)
	defer res.Body.Close()
	payload, err := io.ReadAll(res.Body)
	must(t, err)
	if res.StatusCode != want {
		t.Fatalf("%s %s returned %d, want %d: %.200s", method, path, res.StatusCode, want, payload)
	}
	return payload, res.Header
}

func runBrowser(t *testing.T, artifacts, base, stage string, original, video []byte) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "node", filepath.Join("testdata", "browser.cjs"), base, artifacts, stage,
		fmt.Sprintf("%x", sha256.Sum256(original)), fmt.Sprintf("%x", sha256.Sum256(video)))
	out, err := cmd.CombinedOutput()
	t.Logf("native browser proof: %s", out)
	must(t, err)
}

func sessionHeaders(t *testing.T, c *http.Client, base, contentType string) map[string]string {
	t.Helper()
	u, err := url.Parse(base)
	must(t, err)
	headers := map[string]string{"Origin": base, "Content-Type": contentType}
	for _, cookie := range c.Jar.Cookies(u) {
		if cookie.Name == "oxicloud_csrf" {
			headers["X-CSRF-Token"] = cookie.Value
		}
	}
	return headers
}

func (f fixture) replace(t *testing.T, c *http.Client, base, file, name string, data []byte) {
	t.Helper()
	var current contract.VersionID
	must(t, f.pool.QueryRow(t.Context(), "SELECT current_version FROM oxi_go.nodes WHERE id=$1", file).Scan(&current))
	digest := sha256.Sum256(data)
	create, err := json.Marshal(contract.CreateUpload{
		FolderID: contract.FolderID(f.root), Name: name, Conflict: contract.Replace, SizeBytes: int64(len(data)),
		SHA256: digest, FileID: contract.FileID(file), BaseVersion: current,
	})
	must(t, err)
	const uploads = "/api/web/uploads"
	headers := sessionHeaders(t, c, base, "application/json")
	headers["Idempotency-Key"] = core.NewID()
	created, _ := request(t, c, base, "POST", uploads, headers, 201, create)
	var session contract.UploadStatus
	must(t, json.Unmarshal(created, &session))
	headers = sessionHeaders(t, c, base, "application/octet-stream")
	headers["X-Part-SHA256"] = fmt.Sprintf("%x", digest)
	request(t, c, base, "PUT", uploads+"/"+session.ID+"/parts/0", headers, 200, data)
	receipt, _ := request(t, c, base, "POST", uploads+"/"+session.ID+"/complete", sessionHeaders(t, c, base, "application/json"), 200)
	var published contract.UploadReceipt
	must(t, json.Unmarshal(receipt, &published))
	if published.File.ID != contract.FileID(file) || published.VersionID == current || published.SHA256 != digest {
		t.Fatalf("unexpected replacement receipt: %+v", published)
	}
}
