package operationsadmin

import (
	"context"
	"errors"

	admin "github.com/AtalayaLabs/OxiCloud/internal/operationsadmin"
	"github.com/jackc/pgx/v5"
)

func HistoryCleanup() admin.Job {
	minimum, maximum := 1, 3650
	return admin.Job{
		Name: admin.HistoryJob, Description: "Removes your completed and cancelled job history past the retention window.",
		Mutates: "always", Parameters: []admin.Parameter{{
			Name: "retention_days", Type: "number", Default: 30, Min: &minimum, Max: &maximum, Description: "Days of terminal runs to retain.",
		}}, Step: cleanupHistory,
	}
}

func cleanupHistory(ctx context.Context, tx pgx.Tx, run admin.Run) (admin.Step, error) {
	var id string
	err := tx.QueryRow(ctx, `WITH candidate AS (
		SELECT id FROM oxi_go.operator_runs WHERE owner_id=$1 AND state IN ('Completed','Cancelled')
		AND finished_at < $3::timestamptz-make_interval(days => $4)
		AND id>coalesce(nullif($2,'')::uuid,'00000000-0000-0000-0000-000000000000')
		ORDER BY id LIMIT 1 FOR UPDATE
	) DELETE FROM oxi_go.operator_runs r USING candidate c WHERE r.id=c.id RETURNING r.id`,
		run.Owner, run.Cursor, run.Started, run.Params.RetentionDays).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return admin.Step{Done: true}, nil
	}
	return admin.Step{Cursor: id}, err
}
