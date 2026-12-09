package operationsadmin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/operations"
)

type Authenticate func(*http.Request, bool) (Access, error)

type HTTP struct {
	Authenticate Authenticate
	Store        Jobs
	Registry     []Job
	Settings     Settings
	Themes       *Themes
	Diagnostics  *Diagnostics
}

type NotifyInfo struct {
	MinSeverity     string   `json:"min_severity"`
	Sinks           []string `json:"sinks"`
	EmailRecipients []string `json:"email_recipients"`
}

type SMTPInfo struct {
	Enabled   bool   `json:"enabled"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	TLS       string `json:"tls"`
	From      string `json:"from"`
	UserState string `json:"user_state"`
}

type WebhookInfo struct {
	Enabled bool   `json:"enabled"`
	Format  string `json:"format"`
	Host    string `json:"host"`
	Target  string `json:"target"`
}

type TransportTest struct {
	Success bool   `json:"success"`
	Code    int    `json:"code,omitempty"`
	Sink    string `json:"sink,omitempty"`
	Message string `json:"message"`
}

type StorageInfo struct {
	CurrentBackend string         `json:"current_backend"`
	Entries        []StorageEntry `json:"entries"`
	*StorageSample
}

type StorageSample struct {
	TotalBlobs int64 `json:"total_blobs"`
	TotalBytes int64 `json:"total_bytes_stored"`
}

type StorageEntry struct {
	Name            string     `json:"name"`
	Backend         string     `json:"backend"`
	Active          bool       `json:"is_active"`
	Encryption      bool       `json:"encryption_enabled"`
	EncryptionPairs []struct{} `json:"encryption_pairs"`
}

// Diagnostics contains public-safe projections of runtime adapters. Transport
// callbacks return only a protocol status; error payloads never reach the wire.
type Diagnostics struct {
	Notify        NotifyInfo
	SMTP          SMTPInfo
	Webhook       WebhookInfo
	Storage       StorageInfo
	SampleStorage func(context.Context) (StorageSample, error)
	TestSMTP      func(context.Context, string) (int, error)
	TestWebhook   func(context.Context) (int, error)
}

func (h HTTP) Register(mux *http.ServeMux) {
	if h.Store != nil && len(h.Registry) != 0 {
		mux.HandleFunc("GET /api/admin/jobs", h.endpoint(false, func(ctx context.Context, _ *http.Request, a Access) (int, any, error) {
			rows, err := h.Store.Last(ctx, a, h.Registry)
			return http.StatusOK, rows, err
		}))
		mux.HandleFunc("GET /api/admin/jobs/{name}/runs", h.endpoint(false, h.listRuns))
		mux.HandleFunc("GET /api/admin/jobs/{name}/runs/{id}", h.endpoint(false, h.getRun))
		mux.HandleFunc("GET /api/admin/jobs/{name}/runs/{id}/findings", h.endpoint(false, h.findings))
		for _, action := range []RunAction{Trigger, Pause, Cancel} {
			mux.HandleFunc("POST /api/admin/jobs/{name}/"+string(action), h.endpoint(true, h.control(action)))
		}
	}
	if h.Settings != nil {
		mux.HandleFunc("GET /api/admin/banners", h.endpoint(false, func(ctx context.Context, _ *http.Request, a Access) (int, any, error) {
			rows, err := h.Settings.Banners(ctx, &a)
			return http.StatusOK, rows, err
		}))
		mux.HandleFunc("POST /api/admin/banners", h.endpoint(true, h.banner))
		mux.HandleFunc("PUT /api/admin/banners/{id}", h.endpoint(true, h.banner))
		mux.HandleFunc("DELETE /api/admin/banners/{id}", h.endpoint(true, h.banner))
		if h.Themes != nil {
			mux.HandleFunc("GET /api/admin/settings/appearance", h.endpoint(false, h.appearance))
			mux.HandleFunc("PUT /api/admin/settings/appearance", h.endpoint(true, h.appearance))
			mux.HandleFunc("POST /api/admin/settings/appearance/reload", h.endpoint(true, h.appearance))
		}
	}
	if h.Diagnostics != nil {
		h.registerDiagnostics(mux)
	}
	// This literal would otherwise match the name wildcard.
	mux.HandleFunc("POST /api/admin/jobs/runs/purge", func(w http.ResponseWriter, r *http.Request) {
		failure(w, r, Access{}, ErrMissing)
	})
}

func (h HTTP) registerDiagnostics(mux *http.ServeMux) {
	d := *h.Diagnostics
	if target, err := url.Parse(d.Webhook.Host); err == nil && target.Host != "" &&
		(target.Scheme == "http" || target.Scheme == "https") {
		d.Webhook.Host = target.Scheme + "://" + target.Host
	} else {
		d.Webhook.Host = ""
	}
	if d.Notify.Sinks == nil {
		d.Notify.Sinks = []string{}
	}
	if d.Notify.EmailRecipients == nil {
		d.Notify.EmailRecipients = []string{}
	}
	if d.Notify.MinSeverity == "" {
		d.Notify.MinSeverity = "none"
	}
	if d.Storage.Entries == nil {
		d.Storage.Entries = []StorageEntry{}
	}
	for path, info := range map[string]any{
		"notify/info":  d.Notify,
		"smtp/info":    d.SMTP,
		"webhook/info": d.Webhook,
	} {
		mux.HandleFunc("GET /api/admin/"+path, h.endpoint(false, func(ctx context.Context, _ *http.Request, a Access) (int, any, error) {
			return http.StatusOK, info, h.check(ctx, a)
		}))
	}
	mux.HandleFunc("GET /api/admin/settings/storage", h.endpoint(false, func(ctx context.Context, _ *http.Request, a Access) (int, any, error) {
		if err := h.check(ctx, a); err != nil {
			return 0, nil, err
		}
		info := d.Storage
		if d.SampleStorage != nil {
			if sample, err := d.SampleStorage(ctx); err == nil {
				info.StorageSample = &sample
			}
		}
		return http.StatusOK, info, nil
	}))
	mux.HandleFunc("POST /api/admin/smtp/test", h.endpoint(true, func(ctx context.Context, r *http.Request, a Access) (int, any, error) {
		if err := h.check(ctx, a); err != nil {
			return 0, nil, err
		}
		if !d.SMTP.Enabled || d.TestSMTP == nil {
			return 0, nil, ErrUnavailable
		}
		var input struct {
			To string `json:"to"`
		}
		if err := decode(r, &input); err != nil {
			return 0, nil, err
		}
		address, err := mail.ParseAddress(input.To)
		if err != nil || address.Address != input.To || len(input.To) > 254 {
			return 0, nil, ErrInvalid
		}
		code, err := d.TestSMTP(ctx, input.To)
		return http.StatusOK, testResult("smtp", code, err), nil
	}))
	if d.TestWebhook == nil {
		return
	}
	mux.HandleFunc("POST /api/admin/webhook/test", h.endpoint(true, func(ctx context.Context, _ *http.Request, a Access) (int, any, error) {
		if err := h.check(ctx, a); err != nil {
			return 0, nil, err
		}
		if !d.Webhook.Enabled {
			return 0, nil, ErrUnavailable
		}
		code, err := d.TestWebhook(ctx)
		return http.StatusOK, testResult("webhook", code, err), nil
	}))
}

// Liveness can be mounted on the root router. Readiness remains the
// application's PostgreSQL-backed /ready endpoint.
func Liveness(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func testResult(sink string, code int, err error) TransportTest {
	result := TransportTest{Success: err == nil, Code: code, Sink: sink, Message: "Test accepted by configured transport."}
	if err != nil {
		result.Message = "The configured transport did not accept the test."
	}
	return result
}

type frontDoor func(context.Context, *http.Request, Access) (int, any, error)

func (h HTTP) endpoint(mutate bool, fn frontDoor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		if h.Authenticate == nil {
			failure(w, r, Access{}, ErrUnavailable)
			return
		}
		a, err := h.Authenticate(r, mutate)
		if err != nil {
			failure(w, r, a, err)
			return
		}
		status, body, err := fn(ctx, r, a)
		if err != nil {
			failure(w, r, a, err)
			return
		}
		writeJSON(w, status, body)
	}
}

// Check is the existing identity adapter's transactional admin check for
// diagnostics and authorization before external filesystem reload.
func (h HTTP) check(ctx context.Context, a Access) error {
	if h.Settings == nil {
		return ErrUnavailable
	}
	return h.Settings.Check(ctx, a)
}

func (h HTTP) job(name string) (Job, error) {
	for _, job := range h.Registry {
		if job.Name == name {
			return job, nil
		}
	}
	return Job{}, ErrMissing
}

func (h HTTP) listRuns(ctx context.Context, r *http.Request, a Access) (int, any, error) {
	job, err := h.job(r.PathValue("name"))
	if err != nil {
		return 0, nil, err
	}
	limit, err := bounded(r.URL.Query(), "limit", 20, 1, 100)
	if err != nil {
		return 0, nil, err
	}
	rows, err := h.Store.Runs(ctx, a, job.Name, limit)
	return http.StatusOK, rows, err
}

func (h HTTP) getRun(ctx context.Context, r *http.Request, a Access) (int, any, error) {
	job, err := h.job(r.PathValue("name"))
	id := r.PathValue("id")
	if err != nil || !operations.ValidID(id) {
		return 0, nil, ErrMissing
	}
	row, err := h.Store.Run(ctx, a, job.Name, id)
	return http.StatusOK, row, err
}

func (h HTTP) findings(ctx context.Context, r *http.Request, a Access) (int, any, error) {
	job, err := h.job(r.PathValue("name"))
	id := r.PathValue("id")
	if err != nil || !operations.ValidID(id) {
		return 0, nil, ErrMissing
	}
	query := r.URL.Query()
	limit, err := bounded(query, "limit", 100, 1, 500)
	if err != nil {
		return 0, nil, err
	}
	offset, err := bounded(query, "offset", 0, 0, 1000000)
	if err != nil {
		return 0, nil, err
	}
	rows, err := h.Store.Findings(ctx, a, job.Name, id, limit, offset)
	return http.StatusOK, rows, err
}

func bounded(values url.Values, key string, fallback, lowest, highest int) (int, error) {
	raw, ok := values[key]
	if !ok {
		return fallback, nil
	}
	if len(raw) != 1 {
		return 0, ErrInvalid
	}
	n, err := strconv.Atoi(raw[0])
	if err != nil || n < lowest || n > highest {
		return 0, ErrInvalid
	}
	return n, nil
}

func (h HTTP) control(action RunAction) frontDoor {
	return func(ctx context.Context, r *http.Request, a Access) (int, any, error) {
		job, err := h.job(r.PathValue("name"))
		if err != nil {
			return 0, nil, err
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return 0, nil, ErrInvalid
		}
		explicit := len(query) > 0
		var params Params
		if action == Trigger {
			params, err = parseParams(job, query)
		} else if explicit {
			err = ErrInvalid
		}
		if err != nil {
			return 0, nil, err
		}
		id, err := h.Store.Control(ctx, a, job, action, params, explicit)
		if err != nil {
			return 0, nil, err
		}
		switch action {
		case Trigger:
			return http.StatusAccepted, map[string]any{"ok": true, "dispatched": true, "detached": true, "run_id": id}, nil
		case Pause:
			return http.StatusOK, controlResult("paused", id), nil
		default:
			return http.StatusOK, controlResult("cancelled", id), nil
		}
	}
}

func controlResult(key, id string) map[string]any {
	if id == "" {
		return map[string]any{key: false, "reason": "no_active_run"}
	}
	return map[string]any{key: true, "run_id": id}
}

func (h HTTP) banner(ctx context.Context, r *http.Request, a Access) (int, any, error) {
	id := r.PathValue("id")
	if r.Method != http.MethodPost && !operations.ValidID(id) {
		return 0, nil, ErrMissing
	}
	if r.Method == http.MethodDelete {
		_, err := h.Settings.SaveBanner(ctx, a, id, nil)
		return http.StatusNoContent, nil, err
	}
	var input BannerInput
	if err := decode(r, &input); err != nil {
		return 0, nil, err
	}
	result, err := h.Settings.SaveBanner(ctx, a, id, &input)
	if r.Method == http.MethodPost {
		return http.StatusCreated, result, err
	}
	return http.StatusOK, result, err
}

func (h HTTP) appearance(ctx context.Context, r *http.Request, a Access) (int, any, error) {
	selected, err := h.Settings.SelectedTheme(ctx, &a)
	if err != nil {
		return 0, nil, err
	}
	current, _ := h.Themes.snapshot(selected)
	switch r.Method {
	case http.MethodPut:
		if current.Warning == "forced_default" {
			return 0, nil, ErrConflict
		}
		var input struct {
			ID string `json:"theme_id"`
		}
		if err := decode(r, &input); err != nil {
			return 0, nil, err
		}
		for _, id := range current.Available {
			if id == input.ID {
				if err := h.Settings.SetTheme(ctx, a, id); err != nil {
					return 0, nil, err
				}
				current, _ = h.Themes.snapshot(id)
				return http.StatusOK, current, nil
			}
		}
		return 0, nil, ErrInvalid
	case http.MethodPost:
		if err := h.Themes.Reload(); err != nil {
			return 0, nil, err
		}
		current, _ = h.Themes.snapshot(selected)
	}
	return http.StatusOK, current, nil
}

func decode(r *http.Request, into any) error {
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 72<<10))
	d.DisallowUnknownFields()
	if d.Decode(into) != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		return ErrInvalid
	}
	return nil
}

func failure(w http.ResponseWriter, r *http.Request, a Access, err error) {
	status, key, message := http.StatusServiceUnavailable, "unavailable", "Operation temporarily unavailable."
	switch {
	case errors.Is(err, ErrUnauthenticated):
		status, key, message = http.StatusUnauthorized, "unauthenticated", "Sign in to continue."
	case errors.Is(err, ErrForbidden):
		status, key, message = http.StatusForbidden, "forbidden", "Request forbidden."
	case errors.Is(err, ErrMissing):
		status, key, message = http.StatusNotFound, "not_found", "Operation not found."
	case errors.Is(err, ErrInvalid):
		status, key, message = http.StatusBadRequest, "invalid_request", "Invalid operation parameters."
	case errors.Is(err, ErrConflict):
		status, key, message = http.StatusConflict, "conflict", "Operation conflicts with current state."
	}
	if status == http.StatusForbidden || status == http.StatusUnauthorized {
		slog.Info("operator request rejected", "target", "audit", "event", "operations_admin.rejected",
			"reason", key, "caller_id", a.Principal.UserID, "route", r.Pattern)
	}
	writeJSON(w, status, map[string]string{"error_type": key, "error": message, "message": message})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Cache-Control", "no-store")
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
