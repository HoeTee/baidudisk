package library

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

type Features struct {
	Search        bool
	ContentSearch bool
}

type endpoint func(*http.Request, contract.Principal) (int, any, error)

func Register(mux *http.ServeMux, backend Backend, auth download.Authenticate, features Features) {
	mount := func(pattern string, write bool, action endpoint) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("Content-Type", "application/json")
			p, err := auth(r, write)
			var status int
			var body any
			if err == nil {
				ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
				defer cancel()
				if r.Body != nil {
					r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
					rc := http.NewResponseController(w)
					if rc.SetReadDeadline(time.Now().Add(10*time.Second)) == nil {
						defer rc.SetReadDeadline(time.Time{})
					}
				}
				status, body, err = action(r.WithContext(ctx), p)
			}
			if err != nil {
				status, body = publicError(r, p, err)
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		})
	}
	if features.Search {
		for _, path := range []string{"/api/search", "/api/search/suggest"} {
			mount("GET "+path, false, func(r *http.Request, p contract.Principal) (int, any, error) {
				q, err := searchQuery(r.URL.RawQuery, path == "/api/search/suggest", features.ContentSearch)
				if err != nil {
					return 0, nil, err
				}
				body, err := backend.SearchLibrary(r.Context(), p, q)
				return 200, body, err
			})
		}
		mount("DELETE /api/admin/search/cache", true, func(r *http.Request, p contract.Principal) (int, any, error) {
			return 200, message("Search cache cleared successfully"), backend.ClearSearchCache(r.Context(), p)
		})
	}

	for _, collection := range []Collection{Favorites, Recent} {
		path := "/api/" + string(collection)
		defaultOrder, saved, removed, status := "name", "Item added to favorites", "Item removed from favorites", 201
		if collection == Recent {
			defaultOrder, saved, removed, status = "accessed_at", "Access recorded successfully", "Item removed from recents", 200
		}
		mount("GET "+path+"/resources", false, func(r *http.Request, p contract.Principal) (int, any, error) {
			values, err := parseQuery(r.URL.RawQuery)
			if err != nil {
				return 0, nil, err
			}
			q, err := pageQuery(values, defaultOrder, 50, 1, 200)
			if err != nil {
				return 0, nil, err
			}
			body, err := backend.ListLibrary(r.Context(), p, collection, q)
			return 200, body, err
		})
		mount("POST "+path+"/{kind}/{id}", true, func(r *http.Request, p contract.Principal) (int, any, error) {
			target := Target{ID: r.PathValue("id"), Kind: r.PathValue("kind")}
			if !target.Valid() {
				return 0, nil, upload.ErrInvalid
			}
			return status, message(saved), backend.SaveLibrary(r.Context(), p, collection, target)
		})
		mount("DELETE "+path+"/{kind}/{id}", true, func(r *http.Request, p contract.Principal) (int, any, error) {
			target := Target{ID: r.PathValue("id"), Kind: r.PathValue("kind")}
			if !target.Valid() {
				return 0, nil, upload.ErrInvalid
			}
			return 200, message(removed), backend.RemoveLibrary(r.Context(), p, collection, target)
		})
	}
	mount("DELETE /api/recent/clear", true, func(r *http.Request, p contract.Principal) (int, any, error) {
		return 200, message("Recent items cleared successfully"), backend.ClearRecent(r.Context(), p)
	})
	mount("POST /api/favorites/batch", true, func(r *http.Request, p contract.Principal) (int, any, error) {
		var req struct {
			Items []Target `json:"items"`
		}
		d := json.NewDecoder(r.Body)
		if d.Decode(&req) != nil || d.Decode(new(json.RawMessage)) != io.EOF || len(req.Items) == 0 || len(req.Items) > 200 {
			return 0, nil, upload.ErrInvalid
		}
		for _, item := range req.Items {
			if !item.Valid() {
				return 0, nil, upload.ErrInvalid
			}
		}
		body, err := backend.BatchFavorites(r.Context(), p, req.Items)
		return 200, body, err
	})
}

func message(text string) map[string]string { return map[string]string{"message": text} }

func publicError(r *http.Request, p contract.Principal, err error) (int, any) {
	status, key, message := 503, "unavailable", "Library operation temporarily unavailable"
	switch {
	case errors.Is(err, upload.ErrInvalid), errors.Is(err, download.ErrInvalid):
		status, key, message = 400, "invalid_request", "Invalid library request"
	case errors.Is(err, upload.ErrUnauthenticated), errors.Is(err, download.ErrUnauthenticated):
		status, key, message = 401, "unauthenticated", "Sign in to continue"
	case errors.Is(err, upload.ErrForbidden), errors.Is(err, download.ErrForbidden):
		status, key, message = 403, "forbidden", "Library operation is forbidden"
	case errors.Is(err, upload.ErrPasswordPending), errors.Is(err, download.ErrPasswordPending):
		status, key, message = 403, "PasswordChangeRequired", "Password change required"
	case errors.Is(err, upload.ErrNotFound), errors.Is(err, download.ErrNotFound):
		status, key, message = 404, "not_found", "Resource not found"
	default:
		slog.Error("library request failed", "route", r.Pattern, "kind", "backend")
	}
	if status == 401 || status == 403 || status == 404 {
		slog.Info("library request rejected", "target", "audit", "event", "library.access_rejected",
			"reason", key, "caller_id", p.UserID, "resource_id", r.PathValue("id"), "route", r.Pattern)
	}
	return status, map[string]string{"error_type": key, "message": message}
}

func parseQuery(raw string) (url.Values, error) {
	v, err := url.ParseQuery(raw)
	if err != nil || len(raw) > 8192 {
		return nil, upload.ErrInvalid
	}
	for _, values := range v {
		if len(values) != 1 {
			return nil, upload.ErrInvalid
		}
	}
	return v, nil
}

func boolValue(v url.Values, key string, defaultValue bool) (bool, error) {
	switch v.Get(key) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		if !v.Has(key) {
			return defaultValue, nil
		}
		return false, upload.ErrInvalid
	}
}

func pageQuery(v url.Values, order string, defaultLimit, minLimit, maxLimit int) (PageQuery, error) {
	q := PageQuery{Order: order, Cursor: v.Get("cursor"), Limit: defaultLimit}
	if v.Has("order_by") {
		q.Order = v.Get("order_by")
	}
	if v.Has("limit") {
		n, err := strconv.Atoi(v.Get("limit"))
		if err != nil || n < 0 {
			return q, upload.ErrInvalid
		}
		q.Limit = min(max(n, minLimit), maxLimit)
	}
	if v.Has("resource_types") {
		q.Kinds = []string{}
		for _, k := range strings.Split(v.Get("resource_types"), ",") {
			k = strings.TrimSpace(k)
			if (k == "file" || k == "folder") && !slices.Contains(q.Kinds, k) {
				q.Kinds = append(q.Kinds, k)
			}
		}
		slices.Sort(q.Kinds)
	}
	var err error
	q.Reverse, err = boolValue(v, "reverse", false)
	return q, err
}

func searchQuery(raw string, suggest, content bool) (SearchQuery, error) {
	var q SearchQuery
	v, err := parseQuery(raw)
	if err != nil {
		return q, err
	}
	q.Text = strings.TrimSpace(v.Get("query"))
	q.Folder, q.Category = v.Get("folder_id"), v.Get("type")
	q.Suggest, q.Content = suggest, content && !suggest
	if !utf8.ValidString(q.Text) || len(q.Text) > 1024 || strings.ContainsRune(q.Text, 0) ||
		v.Has("folder_id") && !upload.IsUUID(q.Folder) || suggest && !v.Has("query") {
		return q, upload.ErrInvalid
	}
	if suggest {
		values := url.Values{}
		if v.Has("limit") {
			values.Set("limit", v.Get("limit"))
		}
		q.PageQuery, err = pageQuery(values, "relevance", 10, 0, 20)
		return q, err
	}
	q.PageQuery, err = pageQuery(v, "relevance", 50, 1, 200)
	if err != nil {
		return q, err
	}
	q.Recursive, err = boolValue(v, "recursive", true)
	if err != nil {
		return q, err
	}
	for key, dest := range map[string]**int64{
		"min_size": &q.MinSize, "max_size": &q.MaxSize,
		"created_after": &q.CreatedAfter, "created_before": &q.CreatedBefore,
		"modified_after": &q.ModifiedAfter, "modified_before": &q.ModifiedBefore,
	} {
		if !v.Has(key) {
			continue
		}
		n, err := strconv.ParseInt(v.Get(key), 10, 64)
		if err != nil || n < 0 || (key != "min_size" && key != "max_size" && n > 253402300799) {
			return q, upload.ErrInvalid
		}
		*dest = &n
	}
	return q, nil
}
