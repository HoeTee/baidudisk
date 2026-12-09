package upload

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

// Authenticate resolves the cookie session and checks Origin and session-bound
// CSRF for mutation requests. Authorization is repeated by the service in SQL.
type Authenticate func(*http.Request, bool) (contract.Principal, error)

func Register(mux *http.ServeMux, service *Service, authenticate Authenticate) {
	type handler func(http.ResponseWriter, *http.Request, contract.Principal) error
	route := func(pattern string, mutation bool, handle handler) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			principal, err := authenticate(r, mutation)
			if err == nil {
				err = handle(w, r, principal)
			}
			if err == nil {
				return
			}
			api := publicError(err)
			if denial(api.Status) {
				slog.InfoContext(r.Context(), "upload request denied", "target", "audit", "event", "upload.denied",
					"reason", api.Type, "caller_id", principal.UserID, "session_id", principal.SessionID,
					"upload_id", r.PathValue("id"), "method", r.Method)
			}
			if api.Status == http.StatusServiceUnavailable && err != ErrUnavailable {
				slog.ErrorContext(r.Context(), "upload request unavailable", "upload_id", r.PathValue("id"), "error", err)
			}
			if api.Status == http.StatusServiceUnavailable || api.Status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "2")
			}
			write(w, api.Status, struct {
				Type    string `json:"error_type"`
				Message string `json:"message"`
			}{api.Type, api.Message})
		})
	}
	route("POST /api/web/uploads", true, service.createHTTP)
	route("PUT /api/web/uploads/{id}/parts/{index}", true, service.putHTTP)
	route("GET /api/web/uploads/{id}", false, service.statusHTTP)
	route("POST /api/web/uploads/{id}/complete", true, service.completeHTTP)
	route("DELETE /api/web/uploads/{id}", true, service.cancelHTTP)
}

func write(w http.ResponseWriter, status int, value any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func header(r *http.Request, key string) string {
	if values := r.Header.Values(key); len(values) == 1 {
		return values[0]
	}
	return ""
}

func bodyDeadline(w http.ResponseWriter, limit time.Duration) func() {
	controller := http.NewResponseController(w)
	if controller.SetReadDeadline(time.Now().Add(limit)) == nil {
		return func() { _ = controller.SetReadDeadline(time.Time{}) }
	}
	return func() {}
}

func (s *Service) createHTTP(w http.ResponseWriter, r *http.Request, principal contract.Principal) error {
	var body struct {
		FolderID    contract.FolderID       `json:"folder_id"`
		Name        string                  `json:"name"`
		Size        *int64                  `json:"size_bytes"`
		Digest      *contract.SHA256        `json:"sha256"`
		Conflict    contract.ConflictPolicy `json:"conflict"`
		FileID      contract.FileID         `json:"file_id"`
		BaseVersion contract.VersionID      `json:"base_version"`
	}
	contentType, _, err := mime.ParseMediaType(header(r, "Content-Type"))
	if err != nil || contentType != "application/json" {
		return ErrInvalid
	}
	clearDeadline := bodyDeadline(w, 15*time.Second)
	encoded, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	clearDeadline()
	if readErr != nil || !utf8.Valid(encoded) {
		return ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF || body.Digest == nil || body.Size == nil {
		return ErrInvalid
	}
	input := contract.CreateUpload{
		FolderID: body.FolderID, Name: body.Name, SizeBytes: *body.Size, SHA256: *body.Digest,
		Conflict: body.Conflict, FileID: body.FileID, BaseVersion: body.BaseVersion,
	}
	status, created, err := s.Create(r.Context(), principal, header(r, "Idempotency-Key"), input)
	if err != nil {
		return err
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	write(w, code, status)
	return nil
}

func (s *Service) putHTTP(w http.ResponseWriter, r *http.Request, principal contract.Principal) error {
	if header(r, "Content-Type") != "application/octet-stream" {
		return ErrInvalid
	}
	rawIndex := r.PathValue("index")
	index, err := strconv.ParseInt(rawIndex, 10, 64)
	var digest contract.SHA256
	if err != nil || index < 0 || strconv.FormatInt(index, 10) != rawIndex ||
		digest.UnmarshalText([]byte(header(r, "X-Part-SHA256"))) != nil {
		return ErrInvalid
	}
	defer bodyDeadline(w, s.config.PartTimeout)()
	part, err := s.PutPart(r.Context(), principal, r.PathValue("id"), index, digest, r.ContentLength, r.Body)
	if err != nil {
		return err
	}
	write(w, http.StatusOK, part)
	return nil
}

func (s *Service) statusHTTP(w http.ResponseWriter, r *http.Request, principal contract.Principal) error {
	status, err := s.Status(r.Context(), principal, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, http.StatusOK, status)
	return nil
}

func (s *Service) completeHTTP(w http.ResponseWriter, r *http.Request, principal contract.Principal) error {
	if r.ContentLength > 0 {
		return ErrInvalid
	}
	clearDeadline := bodyDeadline(w, 15*time.Second)
	var peek [1]byte
	_, readErr := io.ReadFull(r.Body, peek[:])
	clearDeadline()
	if readErr != io.EOF {
		return ErrInvalid
	}
	status, receipt, err := s.Complete(r.Context(), principal, r.PathValue("id"))
	if err != nil {
		return err
	}
	if receipt != nil {
		write(w, http.StatusOK, receipt)
		return nil
	}
	w.Header().Set("Retry-After", "2")
	write(w, http.StatusAccepted, status)
	return nil
}

func (s *Service) cancelHTTP(w http.ResponseWriter, r *http.Request, principal contract.Principal) error {
	status, err := s.Cancel(r.Context(), principal, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, http.StatusOK, status)
	return nil
}
