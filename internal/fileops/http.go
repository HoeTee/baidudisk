package fileops

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

type handler struct {
	backend Backend
	auth    download.Authenticate
}

func Register(mux *http.ServeMux, backend Backend, auth download.Authenticate) {
	h := handler{backend, auth}
	mux.HandleFunc("GET /api/files", h.endpoint(h.listFiles))
	mux.HandleFunc("GET /api/trash/resources", h.endpoint(h.listTrash))
	for _, kind := range []string{"file", "folder"} {
		base := "/api/" + kind + "s/{id}"
		mux.HandleFunc("PUT "+base+"/rename", h.endpoint(h.mutate(Rename, kind)))
		mux.HandleFunc("PUT "+base+"/move", h.endpoint(h.mutate(Move, kind)))
		mux.HandleFunc("DELETE "+base, h.endpoint(h.mutate(Trash, kind)))
		mux.HandleFunc("POST /api/batch/"+kind+"s/copy", h.endpoint(h.batch(Copy, kind)))
	}
	mux.HandleFunc("POST /api/batch/trash", h.endpoint(h.batch(Trash, "")))
	mux.HandleFunc("POST /api/trash/{id}/restore", h.endpoint(h.mutate(Restore, "")))
	mux.HandleFunc("DELETE /api/trash/{id}", h.endpoint(h.mutate(Purge, "")))
	mux.HandleFunc("DELETE /api/trash/empty", h.endpoint(h.mutate(Empty, "")))
	mux.HandleFunc("DELETE /api/trash/drive/{id}", h.endpoint(h.mutate(Empty, "")))
}

type endpoint func(http.ResponseWriter, *http.Request, contract.Principal) error

func (h handler) endpoint(next endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mutation := r.Method != http.MethodGet && r.Method != http.MethodHead
		p, err := h.auth(r, mutation)
		if err == nil {
			err = next(w, r, p)
		}
		if err != nil {
			status, fail := failure(r, p, r.PathValue("id"), err)
			writeJSON(w, status, map[string]string{"error_type": fail.Type, "message": fail.Error})
		}
	}
}

func decode(w http.ResponseWriter, r *http.Request, input any) error {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" {
		return upload.ErrInvalid
	}
	body := http.MaxBytesReader(w, r.Body, 1<<20)
	defer body.Close()
	d := json.NewDecoder(body)
	if d.Decode(input) != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		return upload.ErrInvalid
	}
	return nil
}

func (h handler) mutate(action Action, kind string) endpoint {
	return func(w http.ResponseWriter, r *http.Request, p contract.Principal) error {
		c := Command{Action: action, ID: r.PathValue("id"), Kind: kind}
		if action == Restore || action == Purge {
			c.TrashTag = r.Header.Get("If-Match")
		}
		if action == Empty {
			c.Key = r.Header.Get("Idempotency-Key")
			if c.Key != "" && len(r.Header.Values("Idempotency-Key")) != 1 {
				return upload.ErrInvalid
			}
		}
		if action == Rename || action == Move {
			var input struct {
				Name   string `json:"name"`
				Folder string `json:"folder_id"`
				Parent string `json:"parent_id"`
			}
			if err := decode(w, r, &input); err != nil {
				return err
			}
			c.Name, c.Destination = input.Name, input.Folder
			if kind == "folder" {
				c.Destination = input.Parent
			}
		}
		result, err := h.backend.Execute(r.Context(), p, c)
		if err != nil {
			return err
		}
		switch action {
		case Trash:
			w.WriteHeader(http.StatusNoContent)
		case Restore:
			writeJSON(w, 200, map[string]any{"success": true, "message": "Item restored successfully"})
		case Purge:
			writeJSON(w, 200, map[string]any{"success": true, "message": "Item deleted permanently"})
		case Empty:
			if c.ID != "" {
				writeJSON(w, 200, map[string]any{"success": true, "drive_id": c.ID})
			} else {
				writeJSON(w, 200, map[string]any{"success": true, "message": "Trash emptied successfully"})
			}
		default:
			writeJSON(w, 200, result)
		}
		return nil
	}
}

type batchFailure struct {
	ID    string `json:"id"`
	Error string `json:"error"`
	Type  string `json:"error_type"`
}

type batchResult struct {
	Successful []any          `json:"successful"`
	Failed     []batchFailure `json:"failed"`
	Stats      struct {
		Total      int   `json:"total"`
		Successful int   `json:"successful"`
		Failed     int   `json:"failed"`
		Millis     int64 `json:"execution_time_ms"`
	} `json:"stats"`
}

func (h handler) batch(action Action, kind string) endpoint {
	return func(w http.ResponseWriter, r *http.Request, p contract.Principal) error {
		var input struct {
			Files       []string `json:"file_ids"`
			Folders     []string `json:"folder_ids"`
			Destination string   `json:"target_folder_id"`
		}
		if err := decode(w, r, &input); err != nil {
			return err
		}
		total := len(input.Files) + len(input.Folders)
		if total < 1 || total > 1000 || kind == "file" && len(input.Folders) != 0 || kind == "folder" && len(input.Files) != 0 ||
			(action == Trash && input.Destination != "") ||
			(input.Destination != "" && !operations.ValidID(input.Destination)) {
			return upload.ErrInvalid
		}
		key := r.Header.Get("Idempotency-Key")
		if key != "" && (action != Copy || !operations.ValidID(key) || len(r.Header.Values("Idempotency-Key")) != 1) {
			return upload.ErrInvalid
		}
		start := time.Now()
		result := batchResult{Successful: make([]any, 0), Failed: make([]batchFailure, 0)}
		soleStatus, soleType := 0, ""
		for _, group := range []struct {
			kind string
			ids  []string
		}{{"file", input.Files}, {"folder", input.Folders}} {
			for _, id := range group.ids {
				value, err := h.backend.Execute(r.Context(), p, Command{
					Action: action, Kind: group.kind, ID: id, Destination: input.Destination, Key: key,
				})
				if err == nil {
					if action == Trash {
						value = id
					}
					result.Successful = append(result.Successful, value)
					continue
				}
				status, failed := failure(r, p, id, err)
				result.Failed = append(result.Failed, failed)
				if soleStatus == 0 {
					soleStatus, soleType = status, failed.Type
				} else if soleType != failed.Type {
					soleStatus = 400
				}
			}
		}
		result.Stats.Total = total
		result.Stats.Successful = len(result.Successful)
		result.Stats.Failed = len(result.Failed)
		result.Stats.Millis = time.Since(start).Milliseconds()
		status := 200
		if len(result.Failed) > 0 {
			status = 206
			if len(result.Successful) == 0 {
				status = soleStatus
			}
		}
		writeJSON(w, status, result)
		return nil
	}
}

func (h handler) listFiles(w http.ResponseWriter, r *http.Request, p contract.Principal) error {
	result, err := h.backend.ListFiles(r.Context(), p, r.URL.Query().Get("folder_id"))
	if err != nil {
		return err
	}
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	tag := fmt.Sprintf(`"%x"`, sha256.Sum256(body))
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", "private, no-cache")
	for _, candidate := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		candidate = strings.TrimPrefix(strings.TrimSpace(candidate), "W/")
		if candidate == tag || candidate == "*" {
			w.WriteHeader(http.StatusNotModified)
			return nil
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
	return nil
}

func (h handler) listTrash(w http.ResponseWriter, r *http.Request, p contract.Principal) error {
	v := r.URL.Query()
	q := TrashQuery{Limit: 50, Order: v.Get("order_by"), Cursor: v.Get("cursor"), Reverse: v.Get("reverse") == "true"}
	if v.Has("limit") {
		q.Limit, _ = strconv.Atoi(v.Get("limit"))
	}
	if q.Order == "" {
		q.Order = "expires_at"
	}
	if kinds := v.Get("resource_types"); kinds != "" {
		q.Kinds = strings.Split(kinds, ",")
	}
	body, err := h.backend.ListTrash(r.Context(), p, q)
	if err == nil {
		writeJSON(w, 200, body)
	}
	return err
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func failure(r *http.Request, p contract.Principal, id string, err error) (int, batchFailure) {
	status, kind, detail := 503, "TransientBackend", "File operation is temporarily unavailable"
	switch {
	case errors.Is(err, upload.ErrInvalid), errors.Is(err, ErrCycle), errors.Is(err, ErrRoot):
		status, kind, detail = 400, "InvalidInput", err.Error()
	case errors.Is(err, download.ErrUnauthenticated), errors.Is(err, upload.ErrUnauthenticated):
		status, kind, detail = 401, "Unauthorized", "Sign in to continue"
	case errors.Is(err, download.ErrForbidden), errors.Is(err, upload.ErrForbidden):
		status, kind, detail = 403, "AccessDenied", "Access denied"
	case errors.Is(err, download.ErrPasswordPending), errors.Is(err, upload.ErrPasswordPending):
		status, kind, detail = 403, "PasswordChangeRequired", "Password change required"
	case errors.Is(err, upload.ErrNotFound):
		status, kind, detail = 404, "NotFound", "Resource not found"
	case errors.Is(err, upload.ErrNameConflict):
		status, kind, detail = 409, "AlreadyExists", "An entry already uses this name"
	case errors.Is(err, ErrParentTrashed), errors.Is(err, ErrKeyConflict), errors.Is(err, ErrCrossDrive):
		status, kind, detail = 409, "InvalidInput", err.Error()
	case errors.Is(err, ErrTrashChanged):
		status, kind, detail = 412, "PreconditionFailed", err.Error()
	case errors.Is(err, ErrTooLarge):
		status, kind, detail = 413, "InvalidInput", err.Error()
	case errors.Is(err, upload.ErrQuota):
		status, kind, detail = 507, "QuotaExceeded", "This operation would exceed quota"
	default:
		slog.Error("file operation failed", "route", r.Pattern, "resource_id", id, "error", err)
	}
	if status == 401 || status == 403 || status == 404 {
		slog.Info("file operation request rejected", "target", "audit", "event", "fileops.request_rejected",
			"reason", kind, "caller_id", p.UserID, "resource_id", id, "route", r.Pattern)
	}
	return status, batchFailure{ID: id, Error: detail, Type: kind}
}
