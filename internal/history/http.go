package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

func Register(mux *http.ServeMux, service Service, auth download.Authenticate, objects contract.ObjectReader) {
	RegisterWithAdmission(mux, service, auth, objects, nil)
}

func RegisterWithAdmission(mux *http.ServeMux, service Service, auth download.Authenticate, objects contract.ObjectReader, admit download.DeliveryAdmission) {
	h := handler{service, auth, objects, make(chan struct{}, download.DefaultLimits().MaxOriginals), admit}
	mux.HandleFunc("GET /api/files/{id}/versions", h.withFile(false, h.list))
	mux.HandleFunc("GET /api/files/{id}/versions/{version}/content", h.withFile(false, h.original))
	mux.HandleFunc("POST /api/files/{id}/versions/{version}/restore", h.withFile(true, h.restore))
}

type handler struct {
	service Service
	auth    download.Authenticate
	objects contract.ObjectReader
	streams chan struct{}
	admit   download.DeliveryAdmission
}

type fileHandler func(http.ResponseWriter, *http.Request, contract.Principal, contract.FileID) error

func (h handler) withFile(mutation bool, next fileHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := h.auth(r, mutation)
		id := r.PathValue("id")
		version := r.PathValue("version")
		if err == nil {
			switch {
			case p.Kind != contract.InternalUser:
				err = download.ErrForbidden
			case !upload.IsUUID(id) || (version != "" && !upload.IsUUID(version)):
				err = download.ErrInvalid
			default:
				err = next(w, r, p, contract.FileID(id))
			}
		}
		if err != nil {
			respondError(w, r, p, err)
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func respondError(w http.ResponseWriter, r *http.Request, p contract.Principal, err error) {
	status, key, message := 503, "unavailable", "File history is temporarily unavailable"
	switch {
	case errors.Is(err, download.ErrInvalid):
		status, key, message = 400, "invalid_request", "Invalid history request"
	case errors.Is(err, download.ErrUnauthenticated), errors.Is(err, upload.ErrUnauthenticated):
		status, key, message = 401, "unauthenticated", "Sign in to continue"
	case errors.Is(err, download.ErrForbidden), errors.Is(err, upload.ErrForbidden):
		status, key, message = 403, "forbidden", "History operation is forbidden"
	case errors.Is(err, download.ErrPasswordPending), errors.Is(err, upload.ErrPasswordPending):
		status, key, message = 403, "PasswordChangeRequired", "Password change required"
	case errors.Is(err, download.ErrNotFound), errors.Is(err, upload.ErrNotFound):
		status, key, message = 404, "not_found", "File or revision not found"
	case errors.Is(err, upload.ErrStaleVersion):
		status, key, message = 412, "stale_version", "File has changed since history was opened"
	case errors.Is(err, download.ErrBusy):
		status, key, message = 429, "busy", "History downloads are busy"
	case errors.Is(err, upload.ErrQuota):
		status, key, message = 507, "quota_exceeded", "Restoring this revision would exceed quota"
	default:
		slog.Error("history request failed", "route", r.Pattern, "error", err)
	}
	if status == 401 || status == 403 || status == 404 {
		slog.Info("history request rejected", "target", "audit", "event", "history.access_rejected", "reason", key,
			"caller_id", p.UserID, "resource_id", r.PathValue("id"), "version_id", r.PathValue("version"), "route", r.Pattern)
	}
	if status == 429 || status == 503 {
		w.Header().Set("Retry-After", "1")
	}
	writeJSON(w, status, map[string]string{"error_type": key, "message": message})
}

func (h handler) list(w http.ResponseWriter, r *http.Request, p contract.Principal, id contract.FileID) error {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return download.ErrInvalid
	}
	q := PageQuery{Limit: DefaultPageSize, After: contract.VersionID(values.Get("cursor"))}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > MaxPageSize || len(values["limit"]) != 1 {
			return download.ErrInvalid
		}
		q.Limit = limit
	}
	if values.Has("cursor") && (!upload.IsUUID(string(q.After)) || len(values["cursor"]) != 1) {
		return download.ErrInvalid
	}
	page, err := h.service.List(r.Context(), p, id, q)
	if err != nil {
		return err
	}
	writeJSON(w, 200, page)
	return nil
}

func (h handler) restore(w http.ResponseWriter, r *http.Request, p contract.Principal, id contract.FileID) error {
	var body struct {
		BaseVersion contract.VersionID `json:"base_version"`
	}
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	controller := http.NewResponseController(w)
	if controller.SetReadDeadline(time.Now().Add(15*time.Second)) == nil {
		defer controller.SetReadDeadline(time.Time{})
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if contentType != "application/json" || decoder.Decode(&body) != nil || !upload.IsUUID(string(body.BaseVersion)) || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return download.ErrInvalid
	}
	result, err := h.service.Restore(r.Context(), p, RestoreCommand{
		FileID: id, SourceVersion: contract.VersionID(r.PathValue("version")), BaseVersion: body.BaseVersion,
	})
	if err != nil {
		return err
	}
	writeJSON(w, 200, result)
	return nil
}

func (h handler) original(w http.ResponseWriter, r *http.Request, p contract.Principal, id contract.FileID) error {
	select {
	case h.streams <- struct{}{}:
		defer func() { <-h.streams }()
	default:
		return download.ErrBusy
	}
	revision := contract.VersionID(r.PathValue("version"))
	file, err := h.service.Open(r.Context(), p, id, revision)
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		if err := file.Release(ctx); err != nil {
			slog.Error("history pin release failed", "version_id", revision, "error", err)
		}
	}()
	v := file.Version
	if v.ID != revision || v.FileID != id || v.SizeBytes < 0 || v.SizeBytes > upload.MaxSafeSize {
		return download.ErrUnavailable
	}
	content, err := h.objects.Open(r.Context(), v.Object)
	if err != nil {
		return err
	}
	defer func() {
		if err := content.Close(); err != nil {
			slog.Error("history stream close failed", "version_id", revision, "error", err)
		}
	}()
	size, err := content.Seek(0, io.SeekEnd)
	if err != nil || size != v.SizeBytes {
		return download.ErrUnavailable
	}
	if _, err := content.Seek(0, io.SeekStart); err != nil {
		return err
	}
	w = download.WithDeliveryAdmission(w, r, p, download.Delivery{Version: v, Name: file.Name}, h.admit)
	serveOriginal(w, r, content, file.Name, v)
	return nil
}

func serveOriginal(w http.ResponseWriter, r *http.Request, content io.ReadSeeker, name string, v contract.Version) {
	mimeType := v.MIMEType
	if _, _, err := mime.ParseMediaType(mimeType); err != nil || strings.ContainsAny(mimeType, "\r\n") {
		mimeType = "application/octet-stream"
	}
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		name = "download"
	}
	etag := v.ID.ETag()
	headers := w.Header()
	headers.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	headers.Set("Content-Type", mimeType)
	headers.Set("X-Content-Type-Options", "nosniff")
	headers.Set("ETag", etag)
	headers.Set("Accept-Ranges", "bytes")
	headers.Set("Cache-Control", "private, no-cache")
	ranges, validators := r.Header.Values("Range"), r.Header.Values("If-Range")
	if len(ranges) > 1 || strings.Contains(r.Header.Get("Range"), ",") || len(validators) > 1 || len(validators) == 1 && strings.TrimSpace(validators[0]) != etag {
		r = r.Clone(r.Context())
		r.Header.Del("Range")
	} else if value := r.Header.Get("Range"); value != "" {
		suffix, isSuffix := strings.CutPrefix(value, "bytes=-")
		if v.SizeBytes == 0 || isSuffix && strings.Trim(suffix, "0") == "" {
			r = r.Clone(r.Context())
			r.Header.Set("Range", "bytes=invalid")
		}
	}
	http.ServeContent(privateErrors{w, v.SizeBytes}, r, "", time.Time{}, content)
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
