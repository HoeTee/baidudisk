package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

type Identity struct {
	Version   string `json:"version"`
	SourceSHA string `json:"source_sha"`
}

type readiness struct {
	Status string `json:"status"`
	DB     string `json:"db"`
}

func Handler(identity Identity, probe func(context.Context) error, register func(*http.ServeMux), spa http.Handler, rootRoutes ...func(*http.ServeMux)) http.Handler {
	api := http.NewServeMux()
	api.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, identity)
	})
	if register != nil {
		register(api)
	}
	api.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, struct {
			ErrorType string `json:"error_type"`
			Message   string `json:"message"`
		}{"not_found", "API endpoint not found"})
	})

	root := http.NewServeMux()
	root.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := probe(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, readiness{"unavailable", "unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, readiness{"ok", "ok"})
	})
	root.Handle("/api", api)
	root.Handle("/api/", api)
	root.Handle("/magic/v1/", api)
	for _, mount := range rootRoutes {
		mount(root)
	}
	if spa != nil {
		root.Handle("/", spa)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path == "/login" || strings.HasPrefix(r.URL.Path, "/api/s/") || strings.HasPrefix(r.URL.Path, "/s/") || strings.HasPrefix(r.URL.Path, "/magic/") {
			w.Header().Set("Referrer-Policy", "no-referrer")
		}
		if !safePath(r) {
			http.NotFound(w, r)
			return
		}
		root.ServeHTTP(w, r)
	})
}

func safePath(r *http.Request) bool {
	path := r.URL.Path
	if strings.ContainsAny(path, "\\\x00") || strings.Contains(path, "//") ||
		strings.Contains(strings.ToLower(r.URL.EscapedPath()), "%2f") {
		return false
	}
	for segment := range strings.SplitSeq(path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
