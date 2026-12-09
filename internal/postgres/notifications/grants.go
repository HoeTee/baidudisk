package notifications

import (
	"context"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	inbox "github.com/AtalayaLabs/OxiCloud/internal/notifications"
	"github.com/jackc/pgx/v5"
)

const grantRecipients = `
 SELECT g.id,g.granted_by,r.id AS recipient_id,r.notify_on_share
 FROM oxi_go.grants g JOIN oxi_go.nodes n ON n.id=g.node_id
 CROSS JOIN LATERAL (
   SELECT g.user_id AS id WHERE g.user_id IS NOT NULL
   UNION ALL SELECT m.user_id FROM oxi_go.members m WHERE m.group_id=g.group_id
 ) subjects
 JOIN oxi_go.users r ON r.id=subjects.id
 WHERE g.id=$1 AND g.granted_by=$2 AND r.active AND NOT r.external AND r.id<>g.granted_by
 AND (g.expires_at IS NULL OR g.expires_at>statement_timestamp())
 AND oxi_go.permission(n.id,r.id,n.drive_id,false)>=1
 ORDER BY r.id
`

func EnqueueManualGrant(ctx context.Context, tx pgx.Tx, grantID string, actor contract.UserID, key string) ([]inbox.Outcome, error) {
	rows, err := tx.Query(ctx, `WITH recipients AS MATERIALIZED (`+grantRecipients+` LIMIT 10001),
 admitted AS (
   INSERT INTO oxi_go.notification_throttles(grant_id,user_id)
   SELECT id,recipient_id FROM recipients WHERE notify_on_share AND (SELECT count(*) FROM recipients)<=10000
   ORDER BY recipient_id
   ON CONFLICT(grant_id,user_id) DO UPDATE SET last_enqueued_at=clock_timestamp()
   WHERE oxi_go.notification_throttles.last_enqueued_at<=clock_timestamp()-interval '5 minutes'
   RETURNING user_id
 ), queued AS (
   INSERT INTO oxi_go.notification_outbox(event_key,grant_id,recipient_id,granter_id)
   SELECT $3,$1,user_id,$2 FROM admitted
 )
 SELECT a.user_id IS NOT NULL,r.notify_on_share,t.last_enqueued_at
 FROM recipients r LEFT JOIN admitted a ON a.user_id=r.recipient_id
 LEFT JOIN oxi_go.notification_throttles t ON t.grant_id=$1 AND t.user_id=r.recipient_id`, grantID, actor, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	outcomes := []inbox.Outcome{}
	for rows.Next() {
		var sent, optedIn bool
		var previous *time.Time
		if err := rows.Scan(&sent, &optedIn, &previous); err != nil {
			return nil, err
		}
		switch {
		case sent:
			outcomes = append(outcomes, inbox.Outcome{Kind: "sent", Detail: "plain_notification"})
		case !optedIn:
			outcomes = append(outcomes, inbox.Outcome{Kind: "not_applicable", Reason: "recipient_opted_out"})
		default:
			outcomes = append(outcomes, inbox.Outcome{Kind: "coalesced", LastSentAt: previous})
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(outcomes) > 10000 {
		return nil, inbox.ErrUnavailable
	}
	if len(outcomes) == 0 {
		return []inbox.Outcome{{Kind: "not_applicable", Reason: "no_eligible_recipient"}}, nil
	}
	return outcomes, nil
}

func EnqueueOperationGrant(ctx context.Context, tx pgx.Tx, eventID int64, grantID, key string) error {
	var actor contract.UserID
	if err := tx.QueryRow(ctx, `SELECT actor_id FROM oxi_go.operation_events
 WHERE event_id=$1 AND actor_kind='user' AND action='grant_changed' AND target_kind='grant' AND target_id=$2`, eventID, grantID).Scan(&actor); err != nil {
		return err
	}
	var count int
	err := tx.QueryRow(ctx, `WITH recipients AS MATERIALIZED (`+grantRecipients+` LIMIT 10001),
 queued AS (
   INSERT INTO oxi_go.notification_outbox(event_key,grant_id,recipient_id,granter_id)
   SELECT $3,id,recipient_id,granted_by FROM recipients
   WHERE notify_on_share AND (SELECT count(*) FROM recipients)<=10000
   ON CONFLICT DO NOTHING
 )
 SELECT count(*) FROM recipients`, grantID, actor, key).Scan(&count)
	if err == nil && count > 10000 {
		return inbox.ErrUnavailable
	}
	return err
}
