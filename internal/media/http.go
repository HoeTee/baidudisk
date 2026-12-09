package media

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

// Register installs signed-in preview routes. GET patterns include HEAD.
func Register(mux *http.ServeMux, s *Service) {
	mux.Handle("GET /api/web/files/{id}/preview", s.RepresentationHandler(s.cfg.Authenticate, s.cfg.Pin))
	if s.cfg.Thumbnails {
		mux.Handle("GET /api/files/{id}/thumbnail/{variant}", s.RepresentationHandler(s.cfg.Authenticate, s.cfg.Pin))
	}
}

// RepresentationHandler permits a separate composition to supply public-link
// authorization and pinning. Its pin must check the exact live link, resource
// and preview grant together before capturing the current immutable generation.
// It never invokes the original-download admission hook.
func (s *Service) RepresentationHandler(auth download.Authenticate, pin download.PinOriginal) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		variant := r.PathValue("variant")
		p, err := auth(r, false)
		if err == nil && (!upload.IsUUID(id) || variant != "" && (!s.cfg.Thumbnails || thumbnailSizes[variant] == 0)) {
			err = download.ErrNotFound
		}
		if err == nil {
			err = s.serve(w, r, p, contract.FileID(id), variant, pin)
		}
		if err != nil {
			writeError(w, r, p, err)
		}
	})
}

func (s *Service) serve(w http.ResponseWriter, r *http.Request, p contract.Principal, id contract.FileID, variant string, pin download.PinOriginal) error {
	return s.withSource(r, p, id, pin, func(file download.Original, src contract.ReadSeekCloser) error {
		rep, err := s.represent(r.Context(), src, file.Version.SizeBytes, file.Version.MIMEType, variant)
		if err != nil {
			return err
		}
		serveRepresentation(w, r, file.Version.ID, variant, rep)
		return nil
	})
}

func (s *Service) withSource(r *http.Request, p contract.Principal, id contract.FileID, pin download.PinOriginal, use func(download.Original, contract.ReadSeekCloser) error) error {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return download.ErrBusy
	}
	file, err := pin(r.Context(), p, id)
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		if err := file.Release(ctx); err != nil {
			slog.Error("media pin release failed", "version_id", file.Version.ID, "error", err)
		}
	}()
	v := file.Version
	if v.FileID != id || !upload.IsUUID(string(v.ID)) {
		return download.ErrUnavailable
	}
	src, err := s.cfg.Objects.Open(r.Context(), v.Object)
	if err != nil {
		return err
	}
	defer func() {
		if err := src.Close(); err != nil {
			slog.Error("media stream close failed", "version_id", v.ID, "error", err)
		}
	}()
	return use(file, src)
}

func serveRepresentation(w http.ResponseWriter, r *http.Request, version contract.VersionID, variant string, rep representation) {
	key := sha256.Sum256([]byte(rep.codec + "\x00" + variant + "\x00" + rep.mime))
	etag := fmt.Sprintf("\"media-%s-%x\"", version, key[:])
	h := w.Header()
	h.Set("Content-Disposition", "inline")
	h.Set("Content-Type", rep.mime)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Accept-Ranges", "bytes")
	h.Set("ETag", etag)

	ranges := r.Header.Values("Range")
	validators := r.Header.Values("If-Range")
	if len(ranges) > 1 || strings.Contains(r.Header.Get("Range"), ",") ||
		len(validators) > 1 || len(validators) == 1 && strings.TrimSpace(validators[0]) != etag {
		r = r.Clone(r.Context())
		r.Header.Del("Range")
	} else if suffix, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes=-"); ok && strings.Trim(suffix, "0") == "" {
		r = r.Clone(r.Context())
		r.Header.Set("Range", "bytes=invalid")
	}
	http.ServeContent(privateResponse{w, rep.size}, r, "", time.Time{}, rep.body)
}

type privateResponse struct {
	http.ResponseWriter
	size int64
}

func (w privateResponse) WriteHeader(status int) {
	if status >= 400 {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Del("Content-Disposition")
		w.Header().Del("ETag")
		if status == http.StatusRequestedRangeNotSatisfiable {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", w.size))
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func writeError(w http.ResponseWriter, r *http.Request, p contract.Principal, err error) {
	status, key := http.StatusServiceUnavailable, "unavailable"
	switch {
	case errors.Is(err, ErrUnsupported):
		status, key = http.StatusUnsupportedMediaType, "unsupported_media"
	case errors.Is(err, download.ErrUnauthenticated):
		status, key = http.StatusUnauthorized, "unauthenticated"
	case errors.Is(err, download.ErrPasswordPending):
		status, key = http.StatusForbidden, "PasswordChangeRequired"
	case errors.Is(err, download.ErrForbidden):
		status, key = http.StatusForbidden, "forbidden"
	case errors.Is(err, download.ErrNotFound):
		status, key = http.StatusNotFound, "not_found"
	case errors.Is(err, download.ErrBusy):
		status, key = http.StatusTooManyRequests, "busy"
	case errors.Is(err, download.ErrInvalid):
		status, key = http.StatusBadRequest, "invalid_request"
	default:
		slog.Error("media request failed", "error", err)
	}
	if status == 401 || status == 403 || status == 404 {
		slog.Info("media access rejected", "target", "audit", "event", "media.access_rejected",
			"reason", key, "caller_id", p.UserID, "resource_id", r.PathValue("id"), "route", r.Pattern)
	}
	if status == 429 || status == 503 {
		w.Header().Set("Retry-After", "1")
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error_type": key, "message": http.StatusText(status)})
}
