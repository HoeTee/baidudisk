package collab

import (
	"context"
	"errors"

	"github.com/AtalayaLabs/OxiCloud/internal/wopi"
	"github.com/jackc/pgx/v5"
)

type Locks struct{}

func (Locks) Get(ctx context.Context, tx pgx.Tx, file string) (wopi.Lock, error) {
	var lock wopi.Lock
	// Serialize even when the file has no WOPI lock row.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('wopi:' || $1::text,0))`, file); err != nil {
		return lock, err
	}
	err := tx.QueryRow(ctx, `SELECT l.lock_id,l.launch_id,l.version_id,l.session_id FROM oxi_go.wopi_locks l
JOIN oxi_go.sessions s ON s.id=l.session_id JOIN oxi_go.users u ON u.id=s.user_id
JOIN oxi_go.nodes n ON n.id=l.file_id
WHERE l.file_id=$1 AND least(l.expires_at,s.expires_at,s.access_expires_at)>clock_timestamp()
AND NOT s.revoked AND u.active AND NOT u.external AND NOT u.force_password_change
AND 'files:rw'=ANY(s.scopes) AND oxi_go.permission(n.id,u.id,n.drive_id,false)>=2`, file).
		Scan(&lock.Value, &lock.Launch, &lock.Version, &lock.Session)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return lock, err
}

func (Locks) Set(ctx context.Context, tx pgx.Tx, file string, lock wopi.Lock) error {
	_, err := tx.Exec(ctx, `INSERT INTO oxi_go.wopi_locks(file_id,lock_id,launch_id,version_id,session_id,expires_at)
VALUES($1,$2,$3,$4,$5,clock_timestamp()+interval '30 minutes')
ON CONFLICT(file_id) DO UPDATE SET lock_id=excluded.lock_id,launch_id=excluded.launch_id,
version_id=excluded.version_id,session_id=excluded.session_id,expires_at=excluded.expires_at`, file, lock.Value, lock.Launch, lock.Version, lock.Session)
	return err
}

func (Locks) Delete(ctx context.Context, tx pgx.Tx, file string) error {
	_, err := tx.Exec(ctx, `DELETE FROM oxi_go.wopi_locks WHERE file_id=$1`, file)
	return err
}
