// Package operationsadmin implements browser operator controls and recoverable jobs.
package operationsadmin

import (
	"context"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/jackc/pgx/v5"
)

var (
	ErrInvalid         = errors.New("invalid operations request")
	ErrMissing         = errors.New("operation not found")
	ErrConflict        = errors.New("operation conflicts with current state")
	ErrUnavailable     = errors.New("operation is unavailable")
	ErrUnauthenticated = errors.New("sign in to continue")
	ErrForbidden       = errors.New("request forbidden")
)

type State string

const (
	ConsistencyJob = "blobs_consistency"
	CollectorJob   = "dedup_gc"
	HistoryJob     = "job_runs_cleanup"
)

const (
	Running   State = "Running"
	Paused    State = "Paused"
	Completed State = "Completed"
	Cancelled State = "Cancelled"
)

type Params struct {
	Deep          bool `json:"deep,omitempty"`
	RetentionDays int  `json:"retention_days,omitempty"`
}

type Parameter struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Default     any    `json:"default"`
	Description string `json:"description"`
	Min         *int   `json:"min,omitempty"`
	Max         *int   `json:"max,omitempty"`
}

type Job struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Mutates     string      `json:"mutates"`
	Parameters  []Parameter `json:"parameters"`
	Step        StepFunc    `json:"-"`
	IntervalMS  int         `json:"interval_ms,omitempty"`
}

type StepFunc func(context.Context, pgx.Tx, Run) (Step, error)

// Step commits either one item, a durable intent before external work, or exhaustion.
type Step struct {
	Done    bool
	Cursor  string
	Staged  string
	Finding *Finding
}

type Run struct {
	ID           string           `json:"id"`
	Name         string           `json:"job_name"`
	Owner        string           `json:"-"`
	State        State            `json:"status"`
	Started      time.Time        `json:"started_at"`
	Progress     time.Time        `json:"last_progress_at"`
	StagedAt     *time.Time       `json:"staged_at,omitempty"`
	Finished     *time.Time       `json:"completed_at,omitempty"`
	Params       Params           `json:"params"`
	Stats        RunStats         `json:"stats"`
	CursorHex    string           `json:"cursor_hex,omitempty"`
	ErrorReason  string           `json:"error_reason,omitempty"`
	ErrorMessage string           `json:"error_message,omitempty"`
	Cursor       string           `json:"-"`
	Staged       string           `json:"-"`
	Severities   map[string]int64 `json:"-"`
}

type RunStats struct {
	Scanned  int64 `json:"scanned_count"`
	Failures int64 `json:"failures"`
}

func (r *Run) PrepareResponse() {
	r.CursorHex = hex.EncodeToString([]byte(r.Cursor))
	switch r.ErrorReason {
	case "backend_timeout":
		r.ErrorMessage = "The current item timed out. Retry to continue."
	case "backend_unavailable":
		r.ErrorMessage = "The current item is temporarily unavailable. Retry to continue."
	case "job_failed":
		r.ErrorMessage = "The current item failed. Retry to continue."
	}
}

type Finding struct {
	ID         string         `json:"id"`
	RunID      string         `json:"run_id"`
	Kind       string         `json:"kind"`
	Severity   string         `json:"severity"`
	ResourceID string         `json:"resource_id,omitempty"`
	Detail     map[string]any `json:"detail"`
	Created    time.Time      `json:"created_at"`
}

type Summary struct {
	Job
	Recoverable bool             `json:"recoverable"`
	Running     bool             `json:"running"`
	LastState   State            `json:"last_run_status,omitempty"`
	LastRun     *time.Time       `json:"last_run_at,omitempty"`
	LastReason  string           `json:"last_run_error_reason,omitempty"`
	Severities  map[string]int64 `json:"last_run_severity_counts,omitempty"`
	Paused      *PausedRun       `json:"paused_run,omitempty"`
}

type PausedRun struct {
	ID      string `json:"id"`
	Scanned int64  `json:"scanned"`
}

type RunAction string

const (
	Trigger RunAction = "trigger"
	Pause   RunAction = "pause"
	Cancel  RunAction = "cancel"
)

type Access struct {
	Principal contract.Principal
	Gate      func(context.Context, pgx.Tx) error
}

type Jobs interface {
	Last(context.Context, Access, []Job) ([]Summary, error)
	Runs(context.Context, Access, string, int) ([]Run, error)
	Run(context.Context, Access, string, string) (Run, error)
	Findings(context.Context, Access, string, string, int, int) ([]Finding, error)
	Control(context.Context, Access, Job, RunAction, Params, bool) (string, error)
}

func parseParams(job Job, query url.Values) (Params, error) {
	if len(query) > len(job.Parameters) {
		return Params{}, ErrInvalid
	}
	var result Params
	for _, field := range job.Parameters {
		values, supplied := query[field.Name]
		if supplied && len(values) != 1 {
			return Params{}, ErrInvalid
		}
		switch field.Name {
		case "deep":
			if supplied && values[0] != "true" && values[0] != "false" {
				return Params{}, ErrInvalid
			}
			result.Deep = supplied && values[0] == "true"
		case "retention_days":
			result.RetentionDays = field.Default.(int)
			if supplied {
				n, err := strconv.Atoi(values[0])
				if err != nil || n < *field.Min || n > *field.Max {
					return Params{}, ErrInvalid
				}
				result.RetentionDays = n
			}
		}
		if supplied {
			delete(query, field.Name)
		}
	}
	if len(query) != 0 {
		return Params{}, ErrInvalid
	}
	return result, nil
}
