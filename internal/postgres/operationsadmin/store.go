// Package operationsadmin implements the PostgreSQL operator settings and job ledger.
package operationsadmin

import (
	"context"
	_ "embed"
	"errors"
	"log/slog"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/download"
	admin "github.com/AtalayaLabs/OxiCloud/internal/operationsadmin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var Schema string

// Hooks run in the same transaction as the corresponding operation.
type Store struct {
	Pool    *pgxpool.Pool
	Record  func(context.Context, pgx.Tx, admin.Access, string, string, string) error
	Publish func(context.Context, pgx.Tx, string) error
}

func (s Store) authorized(ctx context.Context, a admin.Access, fn func(pgx.Tx) error) error {
	if a.Gate == nil {
		return admin.ErrForbidden
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := a.Gate(ctx, tx); err != nil {
			return err
		}
		return fn(tx)
	})
}

func (s Store) Check(ctx context.Context, a admin.Access) error {
	return s.authorized(ctx, a, func(pgx.Tx) error { return nil })
}

const runColumns = `id,name,coalesce(owner_id::text,''),state,started_at,progress_at,staged_at,finished_at,params,scanned,failures,cursor,staged,error_reason,severities`

// Filesystem reclamation is deployment-wide. Other runs belong to their operator.
const ownedRun = `(name='dedup_gc' OR owner_id=$1)`

func scanRun(row pgx.Row) (r admin.Run, err error) {
	err = row.Scan(&r.ID, &r.Name, &r.Owner, &r.State, &r.Started, &r.Progress, &r.StagedAt, &r.Finished,
		&r.Params, &r.Stats.Scanned, &r.Stats.Failures, &r.Cursor, &r.Staged, &r.ErrorReason, &r.Severities)
	r.PrepareResponse()
	return
}

func (s Store) Last(ctx context.Context, a admin.Access, jobs []admin.Job) ([]admin.Summary, error) {
	result := make([]admin.Summary, 0, len(jobs))
	err := s.authorized(ctx, a, func(tx pgx.Tx) error {
		for _, job := range jobs {
			row := admin.Summary{Job: job, Recoverable: true}
			run, err := scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM oxi_go.operator_runs
				WHERE `+ownedRun+` AND name=$2 ORDER BY started_at DESC,id DESC LIMIT 1`, a.Principal.UserID, job.Name))
			if errors.Is(err, pgx.ErrNoRows) {
				result = append(result, row)
				continue
			}
			if err != nil {
				return err
			}
			row.LastRun, row.LastState, row.LastReason = &run.Started, run.State, run.ErrorReason
			row.Severities = run.Severities
			row.Running = run.State == admin.Running
			if run.State == admin.Paused {
				row.Paused = &admin.PausedRun{ID: run.ID, Scanned: run.Stats.Scanned}
			}
			result = append(result, row)
		}
		return nil
	})
	return result, err
}

func (s Store) Runs(ctx context.Context, a admin.Access, name string, limit int) ([]admin.Run, error) {
	result := make([]admin.Run, 0)
	err := s.authorized(ctx, a, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+runColumns+` FROM oxi_go.operator_runs
			WHERE `+ownedRun+` AND name=$2 ORDER BY started_at DESC,id DESC LIMIT $3`, a.Principal.UserID, name, limit)
		if err != nil {
			return err
		}
		result, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (admin.Run, error) { return scanRun(row) })
		return err
	})
	return result, err
}

func getRun(ctx context.Context, tx pgx.Tx, a admin.Access, name, id string) (admin.Run, error) {
	r, err := scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM oxi_go.operator_runs
		WHERE `+ownedRun+` AND name=$2 AND id=$3`, a.Principal.UserID, name, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return r, admin.ErrMissing
	}
	return r, err
}

func (s Store) Run(ctx context.Context, a admin.Access, name, id string) (r admin.Run, err error) {
	err = s.authorized(ctx, a, func(tx pgx.Tx) error {
		r, err = getRun(ctx, tx, a, name, id)
		return err
	})
	return
}

func (s Store) Findings(ctx context.Context, a admin.Access, name, id string, limit, offset int) ([]admin.Finding, error) {
	result := make([]admin.Finding, 0)
	err := s.authorized(ctx, a, func(tx pgx.Tx) error {
		if _, err := getRun(ctx, tx, a, name, id); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id::text,run_id,kind,severity,resource_id,detail,created_at
		  FROM oxi_go.operator_findings WHERE run_id=$1 ORDER BY id LIMIT $2 OFFSET $3`, id, limit, offset)
		if err != nil {
			return err
		}
		result, err = pgx.CollectRows(rows, pgx.RowToStructByPos[admin.Finding])
		return err
	})
	return result, err
}

func (s Store) Control(ctx context.Context, a admin.Access, job admin.Job, action admin.RunAction, params admin.Params, explicitParams bool) (string, error) {
	var id string
	err := s.authorized(ctx, a, func(tx pgx.Tx) error {
		r, err := scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM oxi_go.operator_runs
			WHERE `+ownedRun+` AND name=$2 AND state IN ('Running','Paused') FOR UPDATE`, a.Principal.UserID, job.Name))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		event := string(action)
		switch action {
		case admin.Trigger:
			switch r.State {
			case admin.Running:
				return admin.ErrConflict
			case admin.Paused:
				if explicitParams && params != r.Params {
					return admin.ErrConflict
				}
				id, event = r.ID, "retry"
				_, err = tx.Exec(ctx, `UPDATE oxi_go.operator_runs SET state='Running',error_reason='' WHERE id=$1`, id)
			default:
				id = download.NewID()
				_, err = tx.Exec(ctx, `INSERT INTO oxi_go.operator_runs(id,name,owner_id,state,params)
					VALUES ($1,$2,$3,'Running',$4)`, id, job.Name, a.Principal.UserID, params)
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && (pgErr.ConstraintName == "operator_runs_one_active" || pgErr.ConstraintName == "operator_runs_gc_active") {
					return admin.ErrConflict
				}
			}
		case admin.Pause:
			if r.State != admin.Running {
				return nil
			}
			id = r.ID
			_, err = tx.Exec(ctx, `UPDATE oxi_go.operator_runs SET state='Paused',error_reason='' WHERE id=$1`, id)
		case admin.Cancel:
			if r.ID == "" {
				return nil
			}
			id = r.ID
			_, err = tx.Exec(ctx, `UPDATE oxi_go.operator_runs SET state='Cancelled',finished_at=clock_timestamp() WHERE id=$1`, id)
		default:
			return admin.ErrInvalid
		}
		if err != nil {
			return err
		}
		return s.changed(ctx, tx, a, event, job.Name, id, "job:"+job.Name)
	})
	return id, err
}

// ScheduleCollector puts automatic GC in the same queue as manual GC. A
// paused collector owns the scope until an operator resumes or cancels it.
func (s Store) ScheduleCollector(ctx context.Context, hasWork func(context.Context, pgx.Tx) (bool, error)) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM oxi_go.operator_runs WHERE id IN (
			SELECT id FROM oxi_go.operator_runs WHERE name='dedup_gc' AND owner_id IS NULL
			AND state IN ('Completed','Cancelled') AND finished_at < statement_timestamp()-interval '30 days'
			ORDER BY started_at,id LIMIT 32 FOR UPDATE SKIP LOCKED)`); err != nil {
			return err
		}
		pending, err := hasWork(ctx, tx)
		if err != nil || !pending {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.operator_runs(id,name,state,params)
			VALUES ($1,'dedup_gc','Running','{}') ON CONFLICT DO NOTHING`, download.NewID())
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.publish(ctx, tx, "job:"+admin.CollectorJob)
	})
}

func (s Store) changed(ctx context.Context, tx pgx.Tx, a admin.Access, action, name, id, topic string) error {
	if s.Record != nil {
		if err := s.Record(ctx, tx, a, action, name, id); err != nil {
			return err
		}
	}
	return s.publish(ctx, tx, topic)
}

func (s Store) publish(ctx context.Context, tx pgx.Tx, topic string) error {
	if s.Publish == nil {
		return nil
	}
	return s.Publish(ctx, tx, topic)
}

// Advance processes one bounded item. A dead process loses the row lock and
// its successor reads the last committed cursor or external-work intent.
func (s Store) Advance(ctx context.Context, jobs []admin.Job) (advanced bool, err error) {
	if len(jobs) == 0 {
		return false, nil
	}
	names := make([]string, 0, len(jobs))
	for _, job := range jobs {
		names = append(names, job.Name)
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		r, err := scanRun(tx.QueryRow(ctx, `SELECT `+runColumns+` FROM oxi_go.operator_runs
		  WHERE state='Running' AND name=ANY($1) ORDER BY progress_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`, names))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, job := range jobs {
			if job.Name == r.Name {
				advanced = true
				return s.advance(ctx, tx, r, job.Step)
			}
		}
		return admin.ErrUnavailable
	})
	return advanced && err == nil, err
}

func (s Store) advance(ctx context.Context, tx pgx.Tx, r admin.Run, work admin.StepFunc) error {
	var step admin.Step
	workErr := pgx.BeginFunc(ctx, tx, func(item pgx.Tx) error {
		if _, err := item.Exec(ctx, `SELECT set_config('lock_timeout','1500',true),
			set_config('statement_timeout','2200',true)`); err != nil {
			return err
		}
		if work == nil {
			return admin.ErrUnavailable
		}
		workCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var err error
		step, err = work(workCtx, item, r)
		if err == nil && workCtx.Err() != nil {
			return workCtx.Err()
		}
		if err == nil && !validStep(r, step) {
			return errors.New("job returned invalid progress")
		}
		return err
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if workErr != nil {
		reason := "job_failed"
		var sqlErr *pgconn.PgError
		switch {
		case errors.Is(workErr, context.DeadlineExceeded):
			reason = "backend_timeout"
		case errors.As(workErr, &sqlErr) && (sqlErr.Code == "57014" || sqlErr.Code == "55P03"):
			reason = "backend_timeout"
		case errors.Is(workErr, admin.ErrUnavailable):
			reason = "backend_unavailable"
		}
		slog.Warn("operator job paused", "job", r.Name, "run_id", r.ID, "reason", reason)
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.operator_runs SET state='Paused',error_reason=$2,failures=least(failures+1,1000000)
		  WHERE id=$1`, r.ID, reason); err != nil {
			return err
		}
	} else if err := saveStep(ctx, tx, r, step); err != nil {
		return err
	}
	if workErr != nil || step.Done {
		return s.publish(ctx, tx, "job:"+r.Name)
	}
	return nil
}

func validStep(r admin.Run, step admin.Step) bool {
	switch {
	case step.Done:
		return r.Staged == "" && step.Cursor == "" && step.Staged == "" && step.Finding == nil
	case step.Staged != "":
		return r.Staged == "" && step.Cursor == "" && step.Finding == nil
	default:
		return step.Cursor != "" && step.Cursor != r.Cursor && (r.Staged == "" || step.Cursor == r.Staged)
	}
}

func saveStep(ctx context.Context, tx pgx.Tx, r admin.Run, step admin.Step) error {
	if step.Finding != nil {
		f := step.Finding
		if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.operator_findings(run_id,kind,severity,resource_id,detail)
		  VALUES($1,$2,$3,$4,$5)`, r.ID, f.Kind, f.Severity, f.ResourceID, f.Detail); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.operator_runs SET severities=jsonb_set(severities,ARRAY[$2::text],
			to_jsonb(coalesce((severities->>$2)::bigint,0)+1)) WHERE id=$1`, r.ID, f.Severity); err != nil {
			return err
		}
	}
	switch {
	case step.Done:
		_, err := tx.Exec(ctx, `UPDATE oxi_go.operator_runs SET state='Completed',finished_at=clock_timestamp(),progress_at=clock_timestamp()
			WHERE id=$1`, r.ID)
		return err
	case step.Staged != "":
		_, err := tx.Exec(ctx, `UPDATE oxi_go.operator_runs SET staged=$2,staged_at=clock_timestamp(),progress_at=clock_timestamp() WHERE id=$1`, r.ID, step.Staged)
		return err
	default:
		_, err := tx.Exec(ctx, `UPDATE oxi_go.operator_runs SET cursor=$2,scanned=scanned+1,staged='',staged_at=NULL,
			progress_at=clock_timestamp() WHERE id=$1`, r.ID, step.Cursor)
		return err
	}
}

// RunWorker serves enabled jobs until shutdown. The tick backs off both idle
// polls and database outages, while the burst bounds continuous claims.
func (s Store) RunWorker(ctx context.Context, jobs []admin.Job) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		for range 16 {
			poll, cancel := context.WithTimeout(ctx, 6*time.Second)
			advanced, err := s.Advance(poll, jobs)
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Warn("operator job claim unavailable")
			}
			if !advanced || err != nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
