package download

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

// Register installs only R2 routes. GET patterns also handle HEAD.
func Register(mux *http.ServeMux, s *Service) {
	mux.HandleFunc("GET /api/files/{id}", s.original)
	mux.HandleFunc(ArchiveEntriesRoute, s.archiveEntries)
	mux.HandleFunc(ArchiveEntryContentRoute, s.archiveEntryContent)
	mux.HandleFunc("POST /api/web/archives", s.createArchive)
	mux.HandleFunc("GET /api/web/archives/{id}", s.archiveStatus)
	mux.HandleFunc("GET /api/web/archives/{id}/content", s.archiveContent)
}

const ExternalOriginalRoute = "GET /api/web/external/files/{id}"

// Read-only ZIP preview routes. They live on the originals mux, so the
// composition root must mount them behind the same transfer handler.
const (
	ArchiveEntriesRoute      = "GET /api/files/{id}/archive-entries"
	ArchiveEntryContentRoute = "GET /api/files/{id}/archive-entries/content"
)

func RegisterExternalOriginal(mux *http.ServeMux, s *Service) {
	mux.HandleFunc(ExternalOriginalRoute, s.original)
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var public *apiError
	if !errors.As(err, &public) {
		slog.Error("download request failed", "error", err)
		public = ErrUnavailable
	}
	switch public {
	case ErrForbidden, ErrNotFound, ErrUnauthenticated, ErrPasswordPending:
		slog.Info("download request denied", "target", "audit", "event", "download.access_rejected",
			"reason", public.key, "resource_id", r.PathValue("id"), "method", r.Method, "route", r.Pattern)
	}
	if public == ErrBusy || public == ErrUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	writeJSON(w, public.status, struct {
		Type    string `json:"error_type"`
		Message string `json:"message"`
	}{public.key, public.message})
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

func (s *Service) principal(r *http.Request, mutation bool) (contract.Principal, error) {
	p, err := s.auth(r, mutation)
	if err != nil {
		return contract.Principal{}, err
	}
	if p.Kind != contract.InternalUser && (s.allowedPrincipal == nil || !s.allowedPrincipal(p, r)) {
		slog.Info("download principal rejected", "target", "audit", "event", "download.principal_rejected",
			"reason", "internal_user_required", "caller_id", p.UserID, "resource_id", r.PathValue("id"))
		return contract.Principal{}, ErrForbidden
	}
	return p, nil
}

// pinOriginal takes one original-delivery slot and an authorized read pin
// for a file. Release must be deferred by the caller; it releases the pin
// and then the slot, whether or not the response completed.
func (s *Service) pinOriginal(r *http.Request, p contract.Principal, id string) (Original, func(), error) {
	select {
	case s.originals <- struct{}{}:
	default:
		return Original{}, nil, ErrBusy
	}
	file, err := s.pin(r.Context(), p, contract.FileID(id))
	if err != nil {
		<-s.originals
		return Original{}, nil, err
	}
	return file, func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		if err := file.Release(ctx); err != nil {
			slog.Error("failed to release original pin", "version_id", file.Version.ID, "error", err)
		}
		<-s.originals
	}, nil
}

func (s *Service) original(w http.ResponseWriter, r *http.Request) {
	if r.Pattern != ExternalOriginalRoute && r.URL.Query().Get("original") != "true" {
		writeError(w, r, ErrNotFound)
		return
	}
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
	file, release, err := s.pinOriginal(r, p, id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	defer release()
	v := file.Version
	if string(v.FileID) != id || !uuidPattern.MatchString(string(v.ID)) || v.SizeBytes < 0 || v.SizeBytes >= 1<<53 {
		writeError(w, r, ErrUnavailable)
		return
	}
	stream, err := s.objects.Open(r.Context(), v.Object)
	if err != nil {
		writeError(w, r, err)
		return
	}
	defer closeStream(stream)
	s.serveBytes(w, r, stream, v.SizeBytes, v.ID.ETag(), file.Name, v.MIMEType, p, Delivery{Version: v, Name: file.Name})
}

func (s *Service) createArchive(w http.ResponseWriter, r *http.Request) {
	p, err := s.principal(r, true)
	if err != nil {
		writeError(w, r, err)
		return
	}
	key := r.Header.Values("Idempotency-Key")
	if len(key) != 1 || !uuidPattern.MatchString(key[0]) {
		writeError(w, r, ErrInvalid)
		return
	}
	var selection contract.CreateArchive
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&selection); err != nil {
		writeError(w, r, decodeError(err))
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		writeError(w, r, decodeError(err))
		return
	}
	if len(selection.FileIDs)+len(selection.FolderIDs) > s.limits.MaxNodes {
		writeError(w, r, ErrLimit)
		return
	}
	if !validIDs(selection.FileIDs) || !validIDs(selection.FolderIDs) {
		writeError(w, r, ErrInvalid)
		return
	}
	slices.Sort(selection.FileIDs)
	slices.Sort(selection.FolderIDs)
	selection.FileIDs = slices.Compact(selection.FileIDs)
	selection.FolderIDs = slices.Compact(selection.FolderIDs)
	if len(selection.FileIDs)+len(selection.FolderIDs) == 0 {
		writeError(w, r, ErrInvalid)
		return
	}
	if selection.FileIDs == nil {
		selection.FileIDs = []contract.FileID{}
	}
	if selection.FolderIDs == nil {
		selection.FolderIDs = []contract.FolderID{}
	}
	normalized, _ := json.Marshal(selection)
	job, replay, err := s.jobs.Create(r.Context(), p, Request{
		ID: NewID(), Key: key[0], Selection: selection, Fingerprint: sha256.Sum256(normalized),
	}, s.limits)
	if err != nil {
		writeError(w, r, err)
		return
	}
	status := http.StatusAccepted
	if replay {
		status = http.StatusOK
	}
	s.wakeWorker()
	writeJSON(w, status, archiveResponse(r, job))
}

func decodeError(err error) error {
	var max *http.MaxBytesError
	if errors.As(err, &max) {
		return ErrLimit
	}
	return ErrInvalid
}

func validIDs[T ~string](ids []T) bool {
	for _, id := range ids {
		if !uuidPattern.MatchString(string(id)) {
			return false
		}
	}
	return true
}

func (s *Service) archiveStatus(w http.ResponseWriter, r *http.Request) {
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
	job, err := s.jobs.Status(r.Context(), p, id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, archiveResponse(r, job))
}

func archiveResponse(r *http.Request, job Job) contract.ArchiveStatus {
	status := job.status()
	if share := r.URL.Query().Get("share"); share != "" && status.DownloadURL != "" {
		status.DownloadURL += "?" + url.Values{"share": {share}}.Encode()
	}
	return status
}

func (s *Service) archiveContent(w http.ResponseWriter, r *http.Request) {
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
	select {
	case s.archiveReads <- struct{}{}:
		defer func() { <-s.archiveReads }()
	default:
		writeError(w, r, ErrBusy)
		return
	}
	defer s.retain(id)()
	job, err := s.jobs.AuthorizeContent(r.Context(), p, id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	if job.State != contract.ArchiveReady || job.Artifact == nil {
		writeError(w, r, ErrNotReady)
		return
	}
	stream, err := s.root.Open(id + ".zip")
	if err != nil {
		writeError(w, r, err)
		return
	}
	defer closeStream(stream)
	s.serveBytes(w, r, stream, job.Artifact.Size, job.etag(), "OxiCloud.zip", "application/zip", p, Delivery{ArchiveID: id, ArchiveDigest: job.Artifact.Digest, Name: "OxiCloud.zip"})
}

func closeStream(stream io.Closer) {
	if err := stream.Close(); err != nil {
		slog.Error("failed to close download stream", "error", err)
	}
}

func (s *Service) serveBytes(w http.ResponseWriter, r *http.Request, stream io.ReadSeeker, length int64, etag, name, contentType string, principal contract.Principal, delivery Delivery) {
	size, err := stream.Seek(0, io.SeekEnd)
	if err != nil || size != length {
		writeError(w, r, ErrUnavailable)
		return
	}
	if _, err = stream.Seek(0, io.SeekStart); err != nil {
		writeError(w, r, err)
		return
	}
	if _, _, err = mime.ParseMediaType(contentType); err != nil || strings.ContainsAny(contentType, "\r\n") {
		contentType = "application/octet-stream"
	}
	h := w.Header()
	h.Set("Content-Disposition", disposition(name))
	h.Set("Content-Type", contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("ETag", etag)
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "private, no-cache")

	rangeHeader := r.Header.Values("Range")
	validators := r.Header.Values("If-Range")
	if len(rangeHeader) > 1 || strings.Contains(r.Header.Get("Range"), ",") ||
		len(validators) > 1 || len(validators) == 1 && strings.TrimSpace(validators[0]) != etag {
		r = r.Clone(r.Context())
		r.Header.Del("Range")
	} else if len(rangeHeader) == 1 && rangeHeader[0] != "" {
		suffix, isSuffix := strings.CutPrefix(rangeHeader[0], "bytes=-")
		if length == 0 || isSuffix && strings.Trim(suffix, "0") == "" {
			// Retain ServeContent's precondition order while requiring 416
			// when the selected representation has no satisfiable bytes.
			r = r.Clone(r.Context())
			r.Header.Set("Range", "bytes=invalid")
		}
	}
	w = WithDeliveryAdmission(w, r, principal, delivery, s.admit)
	http.ServeContent(privateErrors{w, length}, r, "", time.Time{}, stream)
}

// WithDeliveryAdmission defers the durable admission until ServeContent has
// selected a successful response status for an open, pinned representation.
func WithDeliveryAdmission(w http.ResponseWriter, r *http.Request, principal contract.Principal, delivery Delivery, admit DeliveryAdmission) http.ResponseWriter {
	if admit == nil || r.Method != http.MethodGet {
		return w
	}
	return &admissionResponse{ResponseWriter: w, request: r, admit: func() error {
		return admit(r.Context(), principal, delivery)
	}}
}

type admissionResponse struct {
	http.ResponseWriter
	request  *http.Request
	admit    func() error
	rejected bool
}

func (w *admissionResponse) WriteHeader(status int) {
	if status == http.StatusOK || status == http.StatusPartialContent {
		if err := w.admit(); err != nil {
			w.rejected = true
			for _, key := range []string{"Content-Disposition", "Content-Length", "Content-Range", "ETag", "Accept-Ranges"} {
				w.Header().Del(key)
			}
			writeError(w.ResponseWriter, w.request, err)
			return
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *admissionResponse) Write(data []byte) (int, error) {
	if w.rejected {
		return 0, http.ErrAbortHandler
	}
	return w.ResponseWriter.Write(data)
}

type privateErrors struct {
	http.ResponseWriter
	size int64
}

func (w privateErrors) WriteHeader(status int) {
	if status >= 400 {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Del("Content-Disposition")
		if status == http.StatusRequestedRangeNotSatisfiable {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", w.size))
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func disposition(name string) string {
	if name == "" || name == "." || name == ".." {
		name = "download"
	}
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	fallback := strings.Map(func(r rune) rune {
		if r > 126 || r == '%' {
			return '_'
		}
		return r
	}, name)
	header := mime.FormatMediaType("attachment", map[string]string{"filename": fallback})
	if fallback == name {
		return header
	}
	var encoded strings.Builder
	const hex = "0123456789ABCDEF"
	for _, c := range []byte(name) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', strings.ContainsRune("!#$&+-.^_\x60|~", rune(c)):
			encoded.WriteByte(c)
		default:
			encoded.WriteByte('%')
			encoded.WriteByte(hex[c>>4])
			encoded.WriteByte(hex[c&15])
		}
	}
	return header + "; filename*=UTF-8''" + encoded.String()
}
