package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime/metrics"
	"strings"
	"testing"
	"time"
)

func TestParseMetricsAddress(t *testing.T) {
	cases := []struct{ raw, want, problem string }{
		{"", "", ""},
		{"   ", "", ""},
		{"127.0.0.1:9090", "127.0.0.1:9090", ""},
		{" 0.0.0.0:9090 ", "0.0.0.0:9090", ""},
		{"[::1]:9090", "[::1]:9090", ""},
		{"localhost:9090", "localhost:9090", ""},
		{":9090", "", "must name a host"},
		{"127.0.0.1", "", "must be host:port"},
		{"127.0.0.1:0", "", "port must be between 1 and 65535"},
		{"127.0.0.1:65536", "", "port must be between 1 and 65535"},
		{"127.0.0.1:http", "", "port must be between 1 and 65535"},
	}
	for _, c := range cases {
		got, err := ParseMetricsAddress(c.raw)
		if c.problem == "" {
			if err != nil || got != c.want {
				t.Errorf("ParseMetricsAddress(%q) = %q, %v; want %q, nil", c.raw, got, err, c.want)
			}
			continue
		}
		if err == nil || got != "" || !strings.Contains(err.Error(), c.problem) || !strings.Contains(err.Error(), "OXICLOUD_METRICS_ADDRESS") {
			t.Errorf("ParseMetricsAddress(%q) = %q, %v; want error naming OXICLOUD_METRICS_ADDRESS and %q", c.raw, got, err, c.problem)
		}
	}
}

// The exposition table is filled by one metrics.Read, which only works while
// every listed path is a KindUint64 sample in the running toolchain.
func TestRuntimeMetricsAreUint64Samples(t *testing.T) {
	kinds := map[string]metrics.ValueKind{}
	for _, desc := range metrics.All() {
		kinds[desc.Name] = desc.Kind
	}
	for _, entry := range runtimeMetrics {
		if kinds[entry.path] != metrics.KindUint64 {
			t.Errorf("runtime metric %s is Kind %d; want KindUint64", entry.path, kinds[entry.path])
		}
	}
}

// Disabled by default: no address means no listener and no instrumentation.
func TestMetricsDisabledWhenAddressEmpty(t *testing.T) {
	m, err := ListenMetrics("", Identity{})
	if err != nil {
		t.Fatalf("ListenMetrics(\"\") returned %v", err)
	}
	if m != nil {
		_ = m.Close()
		t.Fatal("ListenMetrics(\"\") returned a listener")
	}
	served := false
	var disabled *Metrics
	handler := disabled.Instrument(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served = true }))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if !served {
		t.Error("a nil Metrics swallowed the request instead of passing it through")
	}
}

func TestListenMetricsReportsBindFailure(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback listener: %v", err)
	}
	defer taken.Close()
	if m, err := ListenMetrics(taken.Addr().String(), Identity{}); err == nil || m != nil {
		_ = m.Close()
		t.Fatalf("binding the busy %s returned %v; want an error", taken.Addr(), err)
	} else if !strings.Contains(err.Error(), "OXICLOUD_METRICS_ADDRESS") {
		t.Errorf("bind error %q does not name OXICLOUD_METRICS_ADDRESS", err)
	}
}

func TestMetricsServedOnlyOnDedicatedListener(t *testing.T) {
	identity := Identity{Version: "go-docker-test", SourceSHA: strings.Repeat("ab", 20)}
	m, err := ListenMetrics("127.0.0.1:0", identity)
	if err != nil {
		t.Fatalf("ListenMetrics: %v", err)
	}
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.Serve(ctx) }()

	base := "http://" + m.Addr().String()
	app := m.Instrument(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	res, err := http.Get(base + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics = %d; want 200", res.StatusCode)
	}
	if got := res.Header.Get("Content-Type"); got != metricsContentType {
		t.Errorf("Content-Type = %q; want %q", got, metricsContentType)
	}
	text := string(body)
	for _, want := range []string{
		"# TYPE oxicloud_build_info gauge\n",
		`oxicloud_build_info{version="go-docker-test",source_sha="` + identity.SourceSHA + `"} 1`,
		"# TYPE oxicloud_uptime_seconds gauge\noxicloud_uptime_seconds ",
		"# TYPE oxicloud_http_requests_total counter\noxicloud_http_requests_total 1\n",
		"# TYPE oxicloud_http_requests_in_flight gauge\noxicloud_http_requests_in_flight 0\n",
		"# TYPE oxicloud_metrics_scrapes_total counter\noxicloud_metrics_scrapes_total 1\n",
		"\ngo_sched_goroutines ",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("exposition lacks %q:\n%s", want, text)
		}
	}
	for _, entry := range runtimeMetrics {
		if !strings.Contains(text, "# TYPE "+entry.name+" "+entry.kind+"\n") {
			t.Errorf("exposition lacks the %s %s declaration", entry.kind, entry.name)
		}
	}

	for path, want := range map[string]int{"/": http.StatusOK, "/metrics/": http.StatusNotFound, "/api/version": http.StatusNotFound, "/health": http.StatusNotFound} {
		res, err := http.Get(base + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("GET %s = %d; want %d", path, res.StatusCode, want)
		}
	}
	res, err = http.Post(base+"/metrics", "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatalf("POST /metrics: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed || res.Header.Get("Allow") != "GET, HEAD" {
		t.Errorf("POST /metrics = %d Allow %q; want 405 with Allow GET, HEAD", res.StatusCode, res.Header.Get("Allow"))
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve after context end returned %v; want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the context ended")
	}
	if res, err := http.Get(base + "/metrics"); err == nil {
		res.Body.Close()
		t.Error("a scrape still succeeded after the listener was shut down")
	}
}

func TestMetricsShutdownWaitsForInFlightScrape(t *testing.T) {
	m, err := ListenMetrics("127.0.0.1:0", Identity{})
	if err != nil {
		t.Fatalf("ListenMetrics: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- m.Serve(context.Background()) }()
	conn, err := net.Dial("tcp", m.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	// A half-written request holds the connection without completing a scrape.
	if _, err := conn.Write([]byte("GET /metrics HTTP/1.1\r\nHost: x\r\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	stopped := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		stopped <- m.Shutdown(ctx)
	}()
	select {
	case err := <-stopped:
		if err == nil {
			t.Error("Shutdown returned nil while a connection was still open after the deadline; want context deadline exceeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not honour its deadline with an in-flight connection")
	}
	_ = m.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve returned %v after Close; want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after Close")
	}
}
