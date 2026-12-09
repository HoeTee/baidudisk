package operations_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	pgoperations "github.com/AtalayaLabs/OxiCloud/internal/postgres/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
)

type admissionWriter struct {
	http.ResponseWriter
	method  string
	admit   func() error
	blocked bool
}

func (w *admissionWriter) WriteHeader(status int) {
	if operations.AdmitsDownload(w.method, status) && w.admit() != nil {
		w.blocked = true
		clear(w.Header())
		http.Error(w.ResponseWriter, "fixture admission failed", http.StatusServiceUnavailable)
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *admissionWriter) Write(body []byte) (int, error) {
	if w.blocked {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseWriter.Write(body)
}

func fixtureDownloads(t *testing.T, store core.Store, api *webbase.API, objects contract.ObjectReader, workspace string) http.Handler {
	t.Helper()
	jobs := pgdownload.Store{Pool: store.Pool, Catalog: store}
	service, err := download.Open(t.Context(), workspace, api.AuthenticateDownload,
		pgdownload.Originals(store.Pool, store), objects, jobs, download.DefaultLimits())
	must(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
		must(t, service.Close())
	})
	mux := http.NewServeMux()
	download.Register(mux, service)
	// This fixture fixes one known logical intent. R3S owns production intent
	// binding and the transfer owner wires a native pre-header admission hook.
	intent := operations.OperationID(core.NewID())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		original := strings.HasPrefix(r.URL.Path, "/api/files/") && r.URL.Query().Get("original") == "true"
		archive := strings.HasSuffix(r.URL.Path, "/content")
		if !original && !archive {
			mux.ServeHTTP(w, r)
			return
		}
		resource := r.PathValue("id")
		wrapped := &admissionWriter{ResponseWriter: w, method: r.Method, admit: func() error {
			p, err := api.AuthenticateDownload(r, false)
			if err != nil {
				return err
			}
			ctx := r.Context()
			etag := w.Header().Get("ETag")
			return pgx.BeginFunc(ctx, store.Pool, func(tx pgx.Tx) error {
				if err := store.BeginRead(ctx, tx, p); err != nil {
					return err
				}
				e := operations.Event{Actor: operations.Actor{Kind: operations.UserActor, ID: string(p.UserID)},
					Action: operations.DownloadStarted, OperationID: intent,
					Target: operations.Target{Kind: operations.ArchiveTarget, ID: resource}}
				if original {
					var drive, name string
					if err := tx.QueryRow(ctx, `SELECT drive_id,name FROM oxi_go.nodes WHERE id=$1
 AND kind='file' AND NOT trashed AND oxi_go.permission(id,$2,drive_id,true)>=1`, resource, p.UserID).Scan(&drive, &name); err != nil {
						return err
					}
					version := strings.TrimSuffix(strings.TrimPrefix(etag, `"v-`), `"`)
					e.DriveID, e.FileID, e.VersionID = &drive, &resource, &version
					e.Target = operations.Target{Kind: operations.FileTarget, ID: resource, Name: &name}
				} else {
					// The fixture archives a single authorized file. Read its
					// owning drive through the job's fixed manifest and recheck it.
					var drive string
					if err := tx.QueryRow(ctx, `SELECT n.drive_id FROM oxi_go.archive_jobs j
 JOIN oxi_go.nodes n ON n.id=(j.manifest->'entries'->0->'version'->>'FileID')::uuid
 WHERE j.id=$1 AND j.owner_id=$2 AND j.state='ready' AND j.expires_at>clock_timestamp()
 AND NOT n.trashed AND oxi_go.permission(n.id,$2,n.drive_id,true)>=1`, resource, p.UserID).Scan(&drive); err != nil {
						return err
					}
					e.DriveID = &drive
				}
				return pgoperations.Record(ctx, tx, operations.Append{Event: e, Fingerprint: sha256.Sum256([]byte(etag))})
			})
		}}
		mux.ServeHTTP(wrapped, r)
	})
}

func assertDownloads(t *testing.T, owner, member browser, drive string, file contract.UploadReceipt) {
	t.Helper()
	path := "/api/files/" + string(file.File.ID) + "?original=true"
	owner.call(t, http.MethodHead, path, nil, nil, 200)
	owner.call(t, http.MethodGet, path, nil, map[string]string{"If-None-Match": file.VersionID.ETag()}, 304)
	owner.call(t, http.MethodGet, path, nil, map[string]string{"Range": "bytes=999-"}, 416)
	member.call(t, http.MethodGet, path, nil, nil, 404).expectError(t, "not_found")
	params := url.Values{"action": {"download_started"}, "drive_id": {drive}}
	var page operations.Page
	must(t, json.Unmarshal(owner.get(t, listPath, params).body, &page))
	if len(page.Items) != 0 {
		t.Fatalf("HEAD, 304, 416 or denied request created a delivery event: %+v", page.Items)
	}
	full := owner.call(t, http.MethodGet, path, nil, nil, 200)
	if sha256.Sum256(full.body) != file.SHA256 || len(full.body) < 4 {
		t.Fatal("downloaded original has the wrong digest or size")
	}
	for range 2 {
		part := owner.call(t, http.MethodGet, path, nil, map[string]string{"Range": "bytes=0-3"}, 206)
		if !bytes.Equal(part.body, full.body[:4]) {
			t.Fatalf("original range bytes %q", part.body)
		}
	}
	archive := owner.call(t, http.MethodPost, "/api/web/archives", encode(t, contract.CreateArchive{FileIDs: []contract.FileID{file.File.ID}}),
		map[string]string{"Content-Type": "application/json", "Idempotency-Key": core.NewID()}, 202)
	var status contract.ArchiveStatus
	must(t, json.Unmarshal(archive.body, &status))
	archiveID := status.ID
	deadline := time.Now().Add(10 * time.Second)
	for status.State != contract.ArchiveReady && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		polled := owner.call(t, http.MethodGet, "/api/web/archives/"+archiveID, nil, nil, 200)
		must(t, json.Unmarshal(polled.body, &status))
		if status.State == contract.ArchiveFailed {
			t.Fatalf("archive failed: %+v", status)
		}
	}
	if status.State != contract.ArchiveReady || status.DownloadURL == "" {
		t.Fatalf("archive never became ready: %+v", status)
	}
	zipBody := owner.call(t, http.MethodGet, status.DownloadURL, nil, nil, 200)
	archiveFile, err := zip.NewReader(bytes.NewReader(zipBody.body), int64(len(zipBody.body)))
	must(t, err)
	if len(archiveFile.File) != 1 {
		t.Fatalf("ZIP contains %d entries", len(archiveFile.File))
	}
	stream, err := archiveFile.File[0].Open()
	must(t, err)
	extracted, err := io.ReadAll(stream)
	must(t, err)
	must(t, stream.Close())
	if sha256.Sum256(extracted) != file.SHA256 {
		t.Fatal("ZIP entry has the wrong digest")
	}
	must(t, json.Unmarshal(owner.get(t, listPath, params).body, &page))
	if len(page.Items) != 2 || page.Items[0].Target.Kind != operations.ArchiveTarget || page.Items[0].Target.ID != archiveID ||
		page.Items[1].Target.Kind != operations.FileTarget || page.Items[1].Target.ID != string(file.File.ID) ||
		page.Items[0].OperationID != page.Items[1].OperationID {
		t.Fatalf("unexpected original/ZIP admission rows: %+v", page.Items)
	}
	t.Logf("native original and ready ZIP ledger has two targets, range retries share one record, ZIP entry SHA256=%x", sha256.Sum256(extracted))
}
