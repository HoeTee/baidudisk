package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

type Authenticate func(*http.Request, bool) (contract.Principal, error)
type endpoint func(*http.Request, contract.Principal) (any, error)

var errFilter = errors.New("invalid notification filter")

func Register(mux *http.ServeMux, backend Backend, authenticate Authenticate) {
	mount := func(pattern string, write bool, run endpoint) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			r = r.WithContext(ctx)
			p, err := authenticate(r, write)
			var body any
			if err == nil {
				body, err = run(r, p)
			}
			if err != nil {
				status, key := errorResponse(err)
				if status == 401 || status == 403 || status == 404 {
					slog.Info("notification request rejected", "target", "audit", "event", "notifications.request_rejected", "reason", key,
						"caller_id", p.UserID, "session_id", p.SessionID, "resource_id", r.PathValue("id"), "route", r.Pattern)
				} else if status == 503 {
					slog.Error("notification request failed", "route", r.Pattern, "error", err)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]string{"error_type": key, "message": http.StatusText(status)})
				return
			}
			if body == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(body)
		})
	}
	mount("GET /api/notifications", false, func(r *http.Request, p contract.Principal) (any, error) {
		filter, err := parseFilter(r.URL.RawQuery)
		if err != nil {
			return nil, err
		}
		return backend.List(r.Context(), p, filter)
	})
	mount("GET /api/notifications/unread", false, func(r *http.Request, p contract.Principal) (any, error) {
		n, err := backend.Unread(r.Context(), p)
		return map[string]int64{"unread_count": n}, err
	})
	mount("POST /api/notifications/{id}/read", true, func(r *http.Request, p contract.Principal) (any, error) {
		return nil, backend.ReadOne(r.Context(), p, r.PathValue("id"))
	})
	mount("POST /api/notifications/read-all", true, func(r *http.Request, p contract.Principal) (any, error) {
		n, err := backend.ReadAll(r.Context(), p)
		return map[string]int64{"marked": n}, err
	})
	mount("DELETE /api/notifications/{id}", true, func(r *http.Request, p contract.Principal) (any, error) {
		return nil, backend.Delete(r.Context(), p, r.PathValue("id"))
	})
	mount("POST /api/grants/{id}/notify", true, func(r *http.Request, p contract.Principal) (any, error) {
		id := r.PathValue("id")
		if !operations.ValidID(id) {
			return nil, ErrMissingGrant
		}
		outcomes, err := backend.NotifyGrant(r.Context(), p, id)
		if err != nil {
			return nil, err
		}
		for _, outcome := range outcomes {
			if outcome.Kind != "sent" {
				return struct {
					Total    int       `json:"total_recipients"`
					Outcomes []Outcome `json:"outcomes"`
				}{len(outcomes), outcomes}, nil
			}
		}
		return nil, nil
	})
}

func parseFilter(rawQuery string) (Filter, error) {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return Filter{}, errFilter
	}
	f := Filter{Limit: 50}
	for key, values := range q {
		if key != "unread" && key != "limit" && key != "before" && key != "after" {
			continue
		}
		if len(values) != 1 {
			return Filter{}, errFilter
		}
		value := values[0]
		switch key {
		case "unread":
			if value != "true" && value != "false" {
				return Filter{}, errFilter
			}
			f.Unread = value == "true"
		case "limit":
			n, err := strconv.ParseUint(value, 10, 32)
			if err != nil {
				return Filter{}, errFilter
			}
			f.Limit = int(min(500, max(1, n)))
		case "before", "after":
			t, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				return Filter{}, errFilter
			}
			if key == "before" {
				f.Before = &t
			} else {
				f.After = &t
			}
		}
	}
	return f, nil
}

func errorResponse(err error) (int, string) {
	switch {
	case errors.Is(err, errFilter):
		return 400, "invalid_query"
	case errors.Is(err, identity.ErrSession), errors.Is(err, upload.ErrUnauthenticated):
		return 401, "unauthenticated"
	case errors.Is(err, identity.ErrPasswordPending), errors.Is(err, upload.ErrPasswordPending):
		return 403, "password_change_required"
	case errors.Is(err, identity.ErrDenied), errors.Is(err, upload.ErrForbidden):
		return 403, "forbidden"
	case errors.Is(err, ErrMissingGrant):
		return 404, "not_found"
	default:
		return 503, "unavailable"
	}
}
