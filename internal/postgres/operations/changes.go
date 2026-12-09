package operations

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/jackc/pgx/v5"
)

// ChangesReader reuses the catalog's BeginRead session and policy fence.
// Keep DTO hydration on this transaction for the same caller.
type ChangesReader struct {
	BeginRead func(context.Context, pgx.Tx, contract.Principal) error
}

func (s ChangesReader) Read(ctx context.Context, tx pgx.Tx, caller contract.Principal, q operations.ChangeQuery) (operations.ChangePage, error) {
	if caller.Kind != contract.InternalUser || !operations.ValidID(string(caller.UserID)) ||
		!operations.ValidID(string(caller.SessionID)) || s.BeginRead == nil {
		slog.Info("Changes reader denied", "target", "audit", "event", "operations.changes_rejected",
			"reason", "internal_session_required", "caller_id", caller.UserID)
		return operations.ChangePage{}, operations.ErrForbidden
	}
	if err := q.Validate(); err != nil {
		return operations.ChangePage{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	if _, err := tx.Exec(ctx, statementBudget); err != nil {
		return operations.ChangePage{}, err
	}
	if err := s.BeginRead(ctx, tx, caller); err != nil {
		slog.Info("Changes reader admission failed", "target", "audit", "event", "operations.changes_rejected",
			"reason", "live_catalog_access_required", "caller_id", caller.UserID)
		return operations.ChangePage{}, err
	}
	args := []any{caller.UserID, q.From, q.Until, q.Limit + max(1, q.PerLane)}
	person := ""
	if q.PersonID != "" {
		person = ` AND e.actor_id=$5`
		args = append(args, q.PersonID)
	}
	// Resolve the latest content touch per file and person. Only then check
	// each distinct current file once, using the current drive and ancestry.
	sql := `WITH touches AS MATERIALIZED (
 SELECT DISTINCT ON (e.file_id,e.actor_id) e.file_id,e.actor_id,e.occurred_at,e.event_id
 FROM oxi_go.operation_events e
 WHERE e.actor_kind='user' AND e.action IN ('upload_committed','content_replaced','version_restored')
   AND e.occurred_at >= $2 AND e.occurred_at < $3` + person + `
 ORDER BY e.file_id,e.actor_id,e.occurred_at DESC,e.event_id DESC
), visible_files AS MATERIALIZED (
 SELECT n.id
 FROM (SELECT DISTINCT file_id FROM touches) f JOIN oxi_go.nodes n ON n.id=f.file_id
 WHERE n.kind='file' AND NOT n.trashed AND oxi_go.permission(n.id,$1,n.drive_id,false) >= 1
), visible_touches AS (
 SELECT t.* FROM touches t JOIN visible_files f ON f.id=t.file_id JOIN oxi_go.users u ON u.id=t.actor_id
), ranked AS (
 SELECT t.*, `
	order := `occurred_at DESC,event_id DESC`
	if q.Order == operations.Modifier {
		sql += `max(t.occurred_at) OVER actor AS lane_latest,count(*) OVER actor AS lane_total,
 row_number() OVER (PARTITION BY actor_id ORDER BY occurred_at DESC,event_id DESC) AS lane_rank
 FROM visible_touches t WINDOW actor AS (PARTITION BY t.actor_id)`
		order = `lane_latest DESC,actor_id,` + order
	} else {
		sql += `t.occurred_at AS lane_latest,NULL::bigint AS lane_total FROM visible_touches t`
	}
	sql += `) SELECT file_id,actor_id,occurred_at,event_id,lane_latest,lane_total FROM ranked WHERE true`
	if q.PerLane > 0 {
		args = append(args, q.PerLane)
		sql += fmt.Sprintf(` AND lane_rank <= $%d`, len(args))
	}
	if q.After != nil && q.PerLane > 0 {
		position := len(args) + 1
		sql += fmt.Sprintf(` AND (lane_latest < $%[1]d OR (lane_latest = $%[1]d AND actor_id > $%[2]d))`, position, position+1)
		args = append(args, q.After.LaneLatest, q.After.ModifierID)
	} else if q.After != nil {
		position := len(args) + 1
		before := fmt.Sprintf(`(occurred_at,event_id) < ($%d,$%d)`, position, position+1)
		sql += ` AND `
		args = append(args, q.After.OccurredAt, q.After.ID)
		if q.Order == operations.Modifier {
			sql += fmt.Sprintf(`(lane_latest < $%[1]d OR (lane_latest = $%[1]d AND
 (actor_id > $%[2]d OR (actor_id = $%[2]d AND %[3]s))))`, position+2, position+3, before)
			args = append(args, q.After.LaneLatest, q.After.ModifierID)
		} else {
			sql += before
		}
	}
	rows, err := tx.Query(ctx, sql+` ORDER BY `+order+` LIMIT $4`, args...)
	if err != nil {
		return operations.ChangePage{}, err
	}
	items, err := pgx.CollectRows(rows, scanTouch)
	if err != nil {
		return operations.ChangePage{}, err
	}
	page := operations.ChangePage{Items: items}
	end := min(len(items), q.Limit)
	if q.PerLane > 0 {
		end = 0
		for end < len(items) {
			size := min(q.PerLane, int(*items[end].LaneTotal))
			if end > 0 && end+size > q.Limit {
				break
			}
			end += size
		}
	}
	if end < len(items) {
		page.Items = items[:end]
		last := items[end-1].ChangePosition
		page.Next = &last
	}
	return page, nil
}

func scanTouch(row pgx.CollectableRow) (touch operations.ChangeTouch, err error) {
	err = row.Scan(&touch.FileID, &touch.ModifierID, &touch.OccurredAt, &touch.ID, &touch.LaneLatest, &touch.LaneTotal)
	touch.OccurredAt = touch.OccurredAt.UTC()
	touch.LaneLatest = touch.LaneLatest.UTC()
	return touch, err
}
