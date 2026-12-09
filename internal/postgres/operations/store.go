// Package operations persists the product operation log in PostgreSQL.
package operations

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var Schema string

//go:embed admin.sql
var AdminSchema string

type Store struct{ Pool *pgxpool.Pool }

const columns = `event_id, occurred_at, actor_kind, actor_id, actor_name, action, drive_id,
target_kind, target_id, target_name, operation_id, parent_before_id, parent_after_id, file_id, version_id`

// Record appends inside the caller's transaction. A nil result is provisional
// until that transaction commits. The caller must roll back on any error.
func Record(ctx context.Context, tx pgx.Tx, input operations.Append) error {
	_, err := RecordID(ctx, tx, input)
	return err
}

func RecordID(ctx context.Context, tx pgx.Tx, input operations.Append) (id int64, err error) {
	if err := input.Validate(); err != nil {
		return 0, err
	}
	args := []any{input.Actor.Kind, input.Actor.ID, input.Actor.Name, input.Action, input.DriveID,
		input.Target.Kind, input.Target.ID, input.Target.Name, input.OperationID,
		input.ParentBeforeID, input.ParentAfterID, input.FileID, input.VersionID, input.Fingerprint[:]}
	err = tx.QueryRow(ctx, `INSERT INTO oxi_go.operation_events
 (actor_kind, actor_id, actor_name, action, drive_id, target_kind, target_id, target_name, operation_id,
  parent_before_id, parent_after_id, file_id, version_id, fingerprint)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
 ON CONFLICT (actor_kind, actor_id, action, operation_id, target_kind, target_id) DO NOTHING RETURNING event_id`, args...).Scan(&id)
	if !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	// The second statement sees an uncommitted competing insert after it wins
	// and commits. Labels are descriptive snapshots and are kept from the winner.
	var same bool
	err = tx.QueryRow(ctx, `SELECT event_id, fingerprint=$7 AND drive_id IS NOT DISTINCT FROM $8::uuid
 AND parent_before_id IS NOT DISTINCT FROM $9::uuid AND parent_after_id IS NOT DISTINCT FROM $10::uuid
 AND file_id IS NOT DISTINCT FROM $11::uuid AND version_id IS NOT DISTINCT FROM $12::uuid
 FROM oxi_go.operation_events
 WHERE actor_kind=$1 AND actor_id=$2 AND action=$3 AND operation_id=$4 AND target_kind=$5 AND target_id=$6`,
		input.Actor.Kind, input.Actor.ID, input.Action, input.OperationID, input.Target.Kind, input.Target.ID,
		input.Fingerprint[:], input.DriveID, input.ParentBeforeID, input.ParentAfterID, input.FileID, input.VersionID).Scan(&id, &same)
	if err == nil && !same {
		return 0, operations.ErrConflict
	}
	return id, err
}

const queryTimeout = 5 * time.Second
const statementBudget = `SELECT set_config('statement_timeout',
 least(4000, coalesce(nullif(setting::int, 0), 4000))::text, true)
 FROM pg_catalog.pg_settings WHERE name='statement_timeout'`

func (s Store) Read(ctx context.Context, q operations.ReadQuery) ([]operations.Record, string, error) {
	return s.ReadAuthorized(ctx, q, nil)
}

func (s Store) ReadAuthorized(ctx context.Context, q operations.ReadQuery, gate func(context.Context, pgx.Tx) error) ([]operations.Record, string, error) {
	if err := q.Validate(); err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var items []operations.Record
	options := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	if gate != nil {
		options.AccessMode = pgx.ReadWrite
	}
	err := pgx.BeginTxFunc(ctx, s.Pool, options, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, statementBudget); err != nil {
			return err
		}
		if gate != nil {
			if err := gate(ctx, tx); err != nil {
				return err
			}
		}
		if q.Snapshot == "" {
			if err := tx.QueryRow(ctx, `SELECT pg_current_snapshot()::text`).Scan(&q.Snapshot); err != nil {
				return err
			}
		}
		var err error
		items, err = readPage(ctx, tx, q)
		return err
	})
	return items, q.Snapshot, err
}

func readPage(ctx context.Context, tx pgx.Tx, q operations.ReadQuery) ([]operations.Record, error) {
	// The original snapshot records both an upper XID bound and transactions
	// still in progress. A keyset alone can include a late commit between pages.
	predicates := []string{`pg_visible_in_snapshot(writer_xid, $1::text::pg_snapshot)`}
	args := []any{q.Snapshot, q.Limit + 1}
	add := func(shape string, values ...any) {
		slots := make([]any, len(values))
		for i, value := range values {
			args = append(args, value)
			slots[i] = len(args)
		}
		predicates = append(predicates, fmt.Sprintf(shape, slots...))
	}
	f := q.Filter
	if f.ActorID != "" {
		add(`actor_kind=$%d AND actor_id=$%d`, f.ActorKind, f.ActorID)
	}
	if f.Action != "" {
		add(`action=$%d`, f.Action)
	}
	if f.DriveID != "" {
		add(`drive_id=$%d`, f.DriveID)
	}
	if !f.From.IsZero() {
		add(`occurred_at >= $%d`, f.From)
	}
	if !f.Until.IsZero() {
		add(`occurred_at < $%d`, f.Until)
	}
	if q.After != nil {
		add(`(occurred_at, event_id) < ($%d, $%d)`, q.After.OccurredAt, q.After.ID)
	}
	rows, err := tx.Query(ctx, `SELECT `+columns+` FROM oxi_go.operation_events WHERE `+
		strings.Join(predicates, ` AND `)+` ORDER BY occurred_at DESC, event_id DESC LIMIT $2`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanRecord)
}

func scanRecord(row pgx.CollectableRow) (r operations.Record, err error) {
	err = row.Scan(&r.ID, &r.OccurredAt, &r.Actor.Kind, &r.Actor.ID, &r.Actor.Name, &r.Action, &r.DriveID,
		&r.Target.Kind, &r.Target.ID, &r.Target.Name, &r.OperationID, &r.ParentBeforeID, &r.ParentAfterID, &r.FileID, &r.VersionID)
	r.OccurredAt = r.OccurredAt.UTC()
	return r, err
}
