package dpop

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// SchemaSQL is applied by the release integrator with the existing Go schema migrations.
const SchemaSQL = `
ALTER TABLE oxi_go.sessions ADD COLUMN dpop_jkt text
  CHECK (dpop_jkt IS NULL OR dpop_jkt COLLATE "C" ~ '^[A-Za-z0-9_-]{43}$');

CREATE TABLE oxi_go.dpop_replay (
  id bytea PRIMARY KEY CHECK (octet_length(id) = 32),
  expires_at timestamptz NOT NULL
);
CREATE INDEX dpop_replay_expiry ON oxi_go.dpop_replay (expires_at, id);
`

func Consume(ctx context.Context, tx pgx.Tx, id [32]byte, expires time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.dpop_replay AS replay(id, expires_at) VALUES($1, $2)
    ON CONFLICT (id) DO UPDATE SET expires_at=EXCLUDED.expires_at
    WHERE replay.expires_at <= clock_timestamp()`, id[:], expires)
	return tag.RowsAffected() == 1, err
}

type Execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// PruneExpired removes one bounded batch. A background task can repeat when
// it gets a full batch. Independent workers can prune without waiting on peers.
func PruneExpired(ctx context.Context, db Execer) (int64, error) {
	tag, err := db.Exec(ctx, `WITH expired AS (
    SELECT id FROM oxi_go.dpop_replay WHERE expires_at <= statement_timestamp()
    ORDER BY expires_at, id LIMIT 1000 FOR UPDATE SKIP LOCKED
  ) DELETE FROM oxi_go.dpop_replay USING expired WHERE dpop_replay.id=expired.id`)
	return tag.RowsAffected(), err
}
