package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	metricsAddressEnv       = "OXICLOUD_METRICS_ADDRESS"
	metricsContentType      = "text/plain; version=0.0.4; charset=utf-8"
	metricsReadTimeout      = 5 * time.Second
	metricsShutdownDeadline = 5 * time.Second
)

var labelEscaper = strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)

type runtimeMetric struct {
	path, name, help, kind string
}

// Every entry is a KindUint64 runtime/metrics sample, so one metrics.Read
// call fills the whole table. A test pins each path against metrics.All().
var runtimeMetrics = []runtimeMetric{
	{"/sched/goroutines:goroutines", "go_sched_goroutines", "Number of goroutines that currently exist.", "gauge"},
	{"/sched/gomaxprocs:threads", "go_sched_gomaxprocs_threads", "The current runtime.GOMAXPROCS value.", "gauge"},
	{"/memory/classes/total:bytes", "go_memory_classes_total_bytes", "Bytes of memory obtained from the OS.", "gauge"},
	{"/memory/classes/heap/objects:bytes", "go_memory_classes_heap_objects_bytes", "Bytes occupied by live heap objects.", "gauge"},
	{"/memory/classes/heap/unused:bytes", "go_memory_classes_heap_unused_bytes", "Bytes reserved for heap objects but not yet used.", "gauge"},
	{"/memory/classes/heap/released:bytes", "go_memory_classes_heap_released_bytes", "Bytes of unused heap returned to the OS.", "gauge"},
	{"/gc/heap/goal:bytes", "go_gc_heap_goal_bytes", "Heap size target for the next GC cycle.", "gauge"},
	{"/gc/cycles/total:gc-cycles", "go_gc_cycles_total", "Total number of completed garbage collection cycles.", "counter"},
}

// ParseMetricsAddress reads OXICLOUD_METRICS_ADDRESS. Empty disables the
// listener; anything else must be an explicit host:port. An omitted host is
// refused so that listening on every interface is always a stated choice.
func ParseMetricsAddress(raw string) (string, error) {
	address := strings.TrimSpace(raw)
	if address == "" {
		return "", nil
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", fmt.Errorf("%s must be host:port: %w", metricsAddressEnv, err)
	}
	if host == "" {
		return "", fmt.Errorf("%s must name a host; use 0.0.0.0 to listen on every interface", metricsAddressEnv)
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return "", fmt.Errorf("%s port must be between 1 and 65535", metricsAddressEnv)
	}
	return address, nil
}

// Metrics serves the Prometheus scrape on a listener of its own. The
// application handler never mounts it: OXICLOUD_METRICS_ADDRESS decides
// whether it exists, and ListenMetrics returns nil when it does not. Every
// method accepts a nil receiver so the disabled path needs no checks.
type Metrics struct {
	identity Identity
	started  time.Time
	listener net.Listener
	server   *http.Server
	requests atomic.Int64
	inFlight atomic.Int64
	scrapes  atomic.Int64
}

// ListenMetrics binds the dedicated metrics listener. An empty address
// reports a disabled listener as (nil, nil); every other failure is returned
// so a requested listener can never be silently absent.
func ListenMetrics(address string, identity Identity) (*Metrics, error) {
	if address == "" {
		return nil, nil
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", metricsAddressEnv, err)
	}
	m := &Metrics{identity: identity, started: time.Now(), listener: listener}
	m.server = &http.Server{
		Handler:           http.HandlerFunc(m.serve),
		ReadHeaderTimeout: metricsReadTimeout,
		IdleTimeout:       time.Minute,
	}
	return m, nil
}

// Addr is the bound address, or nil while the listener is disabled.
func (m *Metrics) Addr() net.Addr {
	if m == nil {
		return nil
	}
	return m.listener.Addr()
}

// Instrument counts the requests crossing the application handler.
func (m *Metrics) Instrument(next http.Handler) http.Handler {
	if m == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.inFlight.Add(1)
		defer m.inFlight.Add(-1)
		m.requests.Add(1)
		next.ServeHTTP(w, r)
	})
}

// Serve handles scrapes until Shutdown or Close is called, or ctx ends, and
// then returns nil. A serve error that is not a shutdown is returned. With
// the listener disabled it only waits for ctx.
func (m *Metrics) Serve(ctx context.Context) error {
	if m == nil {
		<-ctx.Done()
		return nil
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			stopping, cancel := context.WithTimeout(context.Background(), metricsShutdownDeadline)
			defer cancel()
			_ = m.Shutdown(stopping)
		case <-stop:
		}
	}()
	if err := m.server.Serve(m.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown stops accepting scrapes and waits for the active one to finish.
func (m *Metrics) Shutdown(ctx context.Context) error {
	if m == nil {
		return nil
	}
	return m.server.Shutdown(ctx)
}

// Close releases the listener immediately, dropping any active scrape.
func (m *Metrics) Close() error {
	if m == nil {
		return nil
	}
	return m.server.Close()
}

func (m *Metrics) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "OxiCloud metrics listener. Scrape GET /metrics.\n")
		return
	case "/metrics":
	default:
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	m.scrapes.Add(1)
	w.Header().Set("Content-Type", metricsContentType)
	m.render(w)
}

func (m *Metrics) render(w io.Writer) {
	samples := make([]metrics.Sample, len(runtimeMetrics))
	for i, entry := range runtimeMetrics {
		samples[i].Name = entry.path
	}
	metrics.Read(samples)
	for i, entry := range runtimeMetrics {
		if samples[i].Value.Kind() == metrics.KindUint64 {
			writeSample(w, entry.name, entry.help, entry.kind, "", float64(samples[i].Value.Uint64()))
		}
	}
	labels := fmt.Sprintf(`{version="%s",source_sha="%s"}`, labelEscaper.Replace(m.identity.Version), labelEscaper.Replace(m.identity.SourceSHA))
	writeSample(w, "oxicloud_build_info", "Version and source commit of the running server.", "gauge", labels, 1)
	writeSample(w, "oxicloud_uptime_seconds", "Seconds the server has been running.", "gauge", "", time.Since(m.started).Seconds())
	writeSample(w, "oxicloud_http_requests_total", "Requests received on the application listener.", "counter", "", float64(m.requests.Load()))
	writeSample(w, "oxicloud_http_requests_in_flight", "Requests currently being served on the application listener.", "gauge", "", float64(m.inFlight.Load()))
	writeSample(w, "oxicloud_metrics_scrapes_total", "Scrapes served by the metrics listener.", "counter", "", float64(m.scrapes.Load()))
	if open, ok := openFDs(); ok {
		writeSample(w, "process_open_fds", "Open file descriptors of the server process.", "gauge", "", float64(open))
	}
}

func writeSample(w io.Writer, name, help, kind, labels string, value float64) {
	_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s%s %s\n",
		name, help, name, kind, name, labels, strconv.FormatFloat(value, 'g', -1, 64))
}

// openFDs counts the descriptor table on Linux, where /proc is available.
func openFDs() (uint64, bool) {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return 0, false
	}
	return uint64(len(entries)), true
}
