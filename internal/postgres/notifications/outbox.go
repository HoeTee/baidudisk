package notifications

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const channel = "oxi_go_realtime"

type Outbox struct{ Pool *pgxpool.Pool }

type delivery struct {
	id                                int64
	key                               string
	folder, recipient, grant, granter *string
}

// Drain claims a bounded batch without an allocation-order checkpoint.
// A row becomes claimable when its originating transaction commits.
func (s Outbox) Drain(ctx context.Context, limit int) (int, error) {
	limit = min(64, max(1, limit))
	count := 0
	for count < limit {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		found, err := s.deliverOne(ctx)
		cancel()
		if err != nil || !found {
			return count, err
		}
		count++
	}
	return count, nil
}

func (s Outbox) deliverOne(ctx context.Context) (found bool, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var fence bool
		if err := tx.QueryRow(ctx, `SELECT singleton FROM oxi_go.policy_fence FOR SHARE`).Scan(&fence); err != nil {
			return err
		}
		var d delivery
		err := tx.QueryRow(ctx, `SELECT id,event_key,folder_id,recipient_id,grant_id,granter_id
    FROM oxi_go.notification_outbox WHERE ready_at<=statement_timestamp()
    ORDER BY ready_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&d.id, &d.key, &d.folder, &d.recipient, &d.grant, &d.granter)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error { return deliver(ctx, savepoint, d) })
		if err != nil {
			slog.Error("notification delivery retry scheduled", "outbox_id", d.id, "error", err)
			_, err = tx.Exec(ctx, `UPDATE oxi_go.notification_outbox SET attempts=least(attempts,20)+1,
      ready_at=clock_timestamp()+make_interval(secs=>least(3600,(1 << least(attempts,12))))
      WHERE id=$1`, d.id)
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM oxi_go.notification_outbox WHERE id=$1`, d.id)
		return err
	})
	return
}

func deliver(ctx context.Context, tx pgx.Tx, d delivery) error {
	topic := ""
	if d.folder != nil {
		topic = "folder:" + *d.folder
	} else {
		var recipient string
		err := tx.QueryRow(ctx, `SELECT r.id
   FROM oxi_go.grants g JOIN oxi_go.nodes n ON n.id=g.node_id JOIN oxi_go.users r ON r.id=$2
   JOIN oxi_go.users a ON a.id=g.granted_by
   WHERE g.id=$1 AND g.granted_by=$3 AND a.active AND NOT a.external AND r.active AND NOT r.external AND r.notify_on_share
    AND (g.expires_at IS NULL OR g.expires_at>statement_timestamp())
    AND (g.user_id=r.id OR EXISTS(SELECT FROM oxi_go.members m WHERE m.user_id=r.id AND m.group_id=g.group_id))
    AND oxi_go.permission(n.id,r.id,n.drive_id,false)>=1
    AND oxi_go.permission(n.id,a.id,n.drive_id,false)>=3
   FOR SHARE OF r
  `, d.grant, d.recipient, d.granter).Scan(&recipient)
		eligible := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		receipt, err := tx.Exec(ctx, `INSERT INTO oxi_go.notification_receipts(event_key,user_id,outcome) VALUES($1,$2,
    CASE WHEN $3 THEN 'delivered' ELSE 'ineligible' END)
   ON CONFLICT DO NOTHING`, d.key, d.recipient, eligible)
		if err != nil || receipt.RowsAffected() == 0 || !eligible {
			return err
		}
		// The inbox clock serializes visible timestamps in recipient commit order.
		// The stock Web client uses a strict timestamp cursor in both directions.
		_, err = tx.Exec(ctx, `WITH next AS (
   INSERT INTO oxi_go.notification_clocks(user_id,created_at) VALUES($2,clock_timestamp())
   ON CONFLICT(user_id) DO UPDATE SET created_at=greatest(clock_timestamp(),oxi_go.notification_clocks.created_at+interval '1 microsecond')
   RETURNING created_at
  )
  INSERT INTO oxi_go.notifications(id,user_id,kind,payload,created_at)
  SELECT gen_random_uuid(),$2,'share_granted',jsonb_build_object(
     'granter_id',g.granted_by,
     'resource_type',CASE WHEN d.root_id=n.id THEN 'drive' ELSE n.kind END,
     'resource_id',CASE WHEN d.root_id=n.id THEN d.id ELSE n.id END,
     'resource_name',CASE WHEN d.root_id=n.id THEN d.name ELSE n.name END,
     'navigate_folder_id',CASE WHEN d.root_id=n.id THEN n.id END,
     'resource_path',NULL,'expires_at',g.expires_at,
     'role',(ARRAY['viewer','editor','owner'])[g.level]),
     next.created_at
  FROM next,oxi_go.grants g JOIN oxi_go.nodes n ON n.id=g.node_id JOIN oxi_go.drives d ON d.id=n.drive_id
  WHERE g.id=$1`, d.grant, d.recipient)
		if err != nil {
			return err
		}
		topic = "user:" + *d.recipient + ":notifications"
	}
	// PostgreSQL releases the wake-up to every listener only at commit.
	_, err := tx.Exec(ctx, `SELECT pg_notify($1,$2)`, channel, topic)
	return err
}

// Work must run under the application's lifetime context.
func (s Outbox) Work(ctx context.Context) error {
	timer := time.NewTicker(250 * time.Millisecond)
	defer timer.Stop()
	for ctx.Err() == nil {
		if _, err := s.Drain(ctx, 32); err != nil && ctx.Err() == nil {
			slog.Error("notification outbox poll failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	return ctx.Err()
}

// Listen uses a dedicated PostgreSQL connection. Reconnect the listener after
// failure and close existing sockets so their clients refetch on reconnect.
func (s Outbox) Listen(ctx context.Context, ready func(), publish func(string)) error {
	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		return err
	}
	defer func() {
		closeContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = conn.Close(closeContext)
	}()
	if _, err := conn.Exec(ctx, "LISTEN "+channel); err != nil {
		return err
	}
	ready()
	for {
		notification, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		publish(notification.Payload)
	}
}
