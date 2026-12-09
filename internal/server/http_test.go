package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The container HEALTHCHECK and compose healthcheck probe this exact body.
func TestReadyReportsDatabaseProbe(t *testing.T) {
	for _, c := range []struct {
		name   string
		probe  func(context.Context) error
		status int
		body   string
	}{
		{"ok", func(context.Context) error { return nil }, http.StatusOK, `{"status":"ok","db":"ok"}` + "\n"},
		{"unavailable", func(context.Context) error { return io.ErrUnexpectedEOF }, http.StatusServiceUnavailable, `{"status":"unavailable","db":"unavailable"}` + "\n"},
	} {
		handler := Handler(Identity{}, c.probe, nil, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
		if rec.Code != c.status || rec.Body.String() != c.body {
			t.Errorf("/ready (%s) = %d %q; want %d %q", c.name, rec.Code, rec.Body.String(), c.status, c.body)
		}
	}
}

func TestVersionReportsBuildIdentity(t *testing.T) {
	identity := Identity{Version: "go-docker-test", SourceSHA: strings.Repeat("0b", 20)}
	rec := httptest.NewRecorder()
	Handler(identity, func(context.Context) error { return nil }, nil, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/version", nil))
	want := `{"version":"go-docker-test","source_sha":"` + identity.SourceSHA + `"}` + "\n"
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Errorf("/api/version = %d %q; want 200 %q", rec.Code, rec.Body.String(), want)
	}
}

// OXICLOUD_METRICS_ADDRESS opts in to a dedicated listener; the application
// handler must stay blind to /metrics whether or not the SPA is mounted, so
// a scrape can never be reached through the public port.
func TestHandlerNeverServesMetrics(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><title>shell</title>"), 0o600); err != nil {
		t.Fatal(err)
	}
	spa, err := OpenSPA(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer spa.Close()
	for name, static := range map[string]http.Handler{"without spa": nil, "with spa": spa} {
		handler := Handler(Identity{}, func(context.Context) error { return nil }, func(mux *http.ServeMux) {
			mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		}, static)
		for _, path := range []string{"/metrics", "/metrics/", "/api/metrics", "/metrics?x=1"} {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusNotFound {
				t.Errorf("GET %s (%s) = %d; want 404", path, name, rec.Code)
			}
			if strings.Contains(rec.Body.String(), "oxicloud_") {
				t.Errorf("GET %s (%s) leaked an exposition body", path, name)
			}
		}
	}
}
