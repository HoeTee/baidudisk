package identity

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

type Authenticate func(*http.Request, bool) (contract.Principal, error)
type action func(http.ResponseWriter, *http.Request, contract.Principal) (any, error)

// Register installs the identity browser routes. An optional guard wraps each
// handler before dispatch so the composition can apply the session proof policy
// without this package depending on it.
func Register(mux *http.ServeMux, backend Backend, authenticate Authenticate, locales []string, guards ...func(http.Handler) http.Handler) {
	supported := make(map[string]string, len(locales))
	for _, locale := range locales {
		supported[strings.ToLower(locale)] = locale
	}
	mount := func(pattern string, mutation bool, run action) {
		var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			p, err := authenticate(r, mutation)
			if err != nil {
				if p.Kind != contract.InternalUser {
					p.UserID, p.SessionID = "", ""
				}
				slog.Info("identity authentication rejected", "target", "audit", "event", "identity.access_rejected",
					"reason", "request_authentication", "caller_id", p.UserID, "session_id", p.SessionID, "route", r.Pattern)
				fail(w, r, err)
				return
			}
			value, err := run(w, r, p)
			if err != nil {
				fail(w, r, err)
				return
			}
			if value == nil {
				w.WriteHeader(http.StatusOK)
				return
			}
			respond(w, http.StatusOK, value)
		})
		for _, guard := range guards {
			if guard != nil {
				handler = guard(handler)
			}
		}
		mux.Handle(pattern, handler)
	}
	mount("PATCH /api/auth/me/profile", true, func(w http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		var patch ProfilePatch
		if err := decode(w, r, &patch, 64<<10); err != nil {
			return nil, err
		}
		if err := validateProfile(&patch, supported); err != nil {
			return nil, err
		}
		return backend.UpdateProfile(r.Context(), p, patch)
	})
	mount("PUT /api/auth/me/image", true, func(w http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		var input struct {
			Image *string `json:"image"`
		}
		if err := decode(w, r, &input, 1<<20); err != nil {
			return nil, err
		}
		if input.Image != nil && !validImage(*input.Image) {
			return nil, ErrInvalid
		}
		return nil, backend.UpdateImage(r.Context(), p, input.Image)
	})
	mount("PUT /api/auth/change-password", true, func(w http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		var input struct {
			Current string `json:"current_password"`
			New     string `json:"new_password"`
		}
		if err := decode(w, r, &input, 16<<10); err != nil {
			return nil, err
		}
		if err := backend.ChangePassword(r.Context(), p, input.Current, input.New); err != nil {
			return nil, err
		}
		return map[string]string{"message": "Password changed successfully"}, nil
	})
	for _, set := range []struct {
		path string
		view SessionView
	}{
		{"/api/auth/sessions", OwnSessions}, {"/api/admin/sessions", AdminSessions},
	} {
		mount("GET "+set.path, false, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
			filter, err := parseFilter(r.URL.RawQuery, set.view)
			if err != nil {
				return nil, err
			}
			return backend.ListSessions(r.Context(), p, set.view, filter)
		})
		mount("DELETE "+set.path+"/{id}", true, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
			id := strings.ToLower(r.PathValue("id"))
			if !upload.IsUUID(id) {
				return nil, ErrInvalid
			}
			if err := backend.RevokeSession(r.Context(), p, set.view, contract.SessionID(id)); err != nil {
				return nil, err
			}
			return map[string]string{"message": "Session revoked"}, nil
		})
	}
}

// PasswordRecoveryRoute is the shared pending-password middleware allowlist.
func PasswordRecoveryRoute(method, path string) bool {
	switch method + " " + path {
	case "GET /api/auth/me", "HEAD /api/auth/me", "PUT /api/auth/change-password", "POST /api/auth/refresh", "POST /api/auth/logout":
		return true
	}
	return false
}

func decode(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	content, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || content != "application/json" {
		return ErrInvalid
	}
	body := http.MaxBytesReader(w, r.Body, limit)
	defer body.Close()
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(15 * time.Second))
	raw, err := io.ReadAll(body)
	_ = controller.SetReadDeadline(time.Time{})
	raw = bytes.TrimSpace(raw)
	if err != nil || len(raw) == 0 || raw[0] != '{' || !utf8.Valid(raw) {
		return ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(dst) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return ErrInvalid
	}
	return nil
}

func validateProfile(p *ProfilePatch, supported map[string]string) error {
	for _, name := range []*string{p.Given, p.Family} {
		if name != nil && (strings.TrimSpace(*name) == "" || utf8.RuneCountInString(*name) > 256 || strings.ContainsAny(*name, "\x00\r\n")) {
			return ErrInvalid
		}
	}
	if p.Locale != nil {
		locale := strings.TrimSpace(*p.Locale)
		if locale != "" {
			locale = supported[strings.ToLower(locale)]
			if locale == "" {
				return ErrInvalid
			}
		}
		p.Locale = &locale
	}
	return nil
}

func validImage(image string) bool {
	if len(image) > 512<<10 || strings.ContainsFunc(image, unicode.IsControl) {
		return false
	}
	prefix, data, ok := strings.Cut(image, ",")
	switch prefix {
	case "data:image/png;base64", "data:image/webp;base64", "data:image/jpeg;base64":
		if !ok || data == "" {
			return false
		}
		_, err := base64.StdEncoding.Strict().DecodeString(data)
		return err == nil
	}
	u, err := url.Parse(image)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil
}

func parseFilter(raw string, view SessionView) (SessionFilter, error) {
	q, err := url.ParseQuery(raw)
	filter := SessionFilter{Limit: 100}
	if err != nil {
		return filter, ErrInvalid
	}
	if q.Has("limit") {
		n, err := strconv.ParseInt(q.Get("limit"), 10, 64)
		if err != nil || n <= 0 {
			return filter, ErrInvalid
		}
		filter.Limit = int(min(500, n))
	}
	if q.Has("offset") {
		filter.Offset, err = strconv.ParseInt(q.Get("offset"), 10, 64)
		if err != nil || filter.Offset < 0 {
			return filter, ErrInvalid
		}
	}
	if q.Has("include_revoked") {
		switch q.Get("include_revoked") {
		case "true":
			filter.IncludeRevoked = true
		case "false":
		default:
			return filter, ErrInvalid
		}
	}
	if q.Has("user_id") {
		filter.User = strings.ToLower(q.Get("user_id"))
		if view != AdminSessions || !upload.IsUUID(filter.User) {
			return filter, ErrInvalid
		}
	}
	return filter, nil
}

func respond(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	status, key, message := 503, "unavailable", "Request temporarily unavailable"
	switch {
	case errors.Is(err, ErrInvalid):
		status, key, message = 400, "invalid_request", "Invalid request"
	case errors.Is(err, ErrSession), errors.Is(err, upload.ErrUnauthenticated):
		status, key, message = 401, "unauthenticated", "Sign in to continue"
	case errors.Is(err, ErrDenied), errors.Is(err, upload.ErrForbidden):
		status, key, message = 403, "forbidden", "Request forbidden"
	case errors.Is(err, ErrCurrentPassword):
		status, key, message = 403, "AccessDenied", ErrCurrentPassword.Error()
	case errors.Is(err, ErrPasswordUnchanged):
		status, key, message = 400, "PasswordUnchanged", ErrPasswordUnchanged.Error()
	case errors.Is(err, ErrPasswordPending):
		status, key, message = 403, "PasswordChangeRequired", "Password change required before accessing this endpoint"
	case errors.Is(err, ErrUsernameTaken):
		status, key, message = 409, "AlreadyExists", ErrUsernameTaken.Error()
	case errors.Is(err, ErrUsernameClaimed):
		status, key, message = 409, "AlreadyExists", ErrUsernameClaimed.Error()
	case errors.Is(err, ErrMissing):
		status, key, message = 404, "not_found", "Session not found"
	case errors.Is(err, ErrBusy):
		status, key, message = 429, "busy", "Password workers are busy"
	default:
		slog.Error("identity request failed", "route", r.Pattern)
	}
	respond(w, status, map[string]string{"error_type": key, "message": message})
}
