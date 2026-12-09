package sharing

import (
	"context"
	"errors"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/jackc/pgx/v5"
)

type Binding struct {
	FileID, VersionID, ArchiveID *string
	ArchiveDigest                []byte
}

func (s Store) SaveIntent(ctx context.Context, tx pgx.Tx, p contract.Principal, link LinkRow, key string, b Binding) (intent sharing.Intent, err error) {
	err = tx.QueryRow(ctx, `INSERT INTO oxi_go.public_download_intents
 (id,session_id,client_key,file_id,version_id,archive_id,archive_digest,expires_at)
 SELECT $1,id,$3,$4,$5,$6,$7,least(expires_at,$8::timestamptz,
   clock_timestamp()+$9::bigint*interval '1 microsecond') FROM oxi_go.public_visits WHERE id=$2
 ON CONFLICT (session_id,client_key) DO NOTHING
 RETURNING id,expires_at`, download.NewID(), p.SessionID, key, b.FileID, b.VersionID, b.ArchiveID, b.ArchiveDigest,
		link.Expires, intentTTL.Microseconds()).Scan(&intent.ID, &intent.ExpiresAt)
	if !errors.Is(err, pgx.ErrNoRows) {
		return
	}
	var same, live bool
	err = tx.QueryRow(ctx, `SELECT id,expires_at,expires_at>clock_timestamp(),
 (file_id,version_id,archive_id,archive_digest) IS NOT DISTINCT FROM ($3::uuid,$4::uuid,$5::uuid,$6::bytea)
 FROM oxi_go.public_download_intents WHERE session_id=$1 AND client_key=$2`,
		p.SessionID, key, b.FileID, b.VersionID, b.ArchiveID, b.ArchiveDigest).Scan(&intent.ID, &intent.ExpiresAt, &live, &same)
	if err == nil && (!same || !live) {
		err = sharing.ErrConflict
	}
	return
}

// Charge is called after validation of the actual opened representation and
// HTTP preconditions, under the exclusive link row lock from Live.
func (s Store) Charge(ctx context.Context, tx pgx.Tx, p contract.Principal, link LinkRow, intentID string, b Binding) (operation string, err error) {
	operation = intentID
	if intentID != "" {
		admitted, err := s.CheckIntent(ctx, tx, p, intentID, b)
		if err != nil || admitted {
			return "", err
		}
	} else {
		operation = download.NewID()
	}
	tag, err := tx.Exec(ctx, `UPDATE oxi_go.public_links SET download_count=download_count+1
 WHERE id=$1 AND (max_downloads IS NULL OR download_count<max_downloads)`, link.ID)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() != 1 {
		return "", download.ErrForbidden
	}
	if intentID != "" {
		_, err = tx.Exec(ctx, `UPDATE oxi_go.public_download_intents SET admitted_at=clock_timestamp() WHERE id=$1`, intentID)
	} else {
		_, err = tx.Exec(ctx, `INSERT INTO oxi_go.public_download_intents
 (id,session_id,file_id,version_id,archive_id,archive_digest,expires_at,admitted_at)
 VALUES($1,$2,$3,$4,$5,$6,clock_timestamp(),clock_timestamp())`,
			operation, p.SessionID, b.FileID, b.VersionID, b.ArchiveID, b.ArchiveDigest)
	}
	return
}

func (s Store) CheckIntent(ctx context.Context, tx pgx.Tx, p contract.Principal, intentID string, b Binding) (admitted bool, err error) {
	err = tx.QueryRow(ctx, `SELECT admitted_at IS NOT NULL FROM oxi_go.public_download_intents
 WHERE id=$1 AND session_id=$2 AND expires_at>clock_timestamp()
 AND (file_id,version_id,archive_id,archive_digest) IS NOT DISTINCT FROM ($3::uuid,$4::uuid,$5::uuid,$6::bytea)
 FOR SHARE`,
		intentID, p.SessionID, b.FileID, b.VersionID, b.ArchiveID, b.ArchiveDigest).Scan(&admitted)
	if errors.Is(err, pgx.ErrNoRows) {
		err = download.ErrNotFound
	}
	return
}

// PruneExpired removes a bounded batch of retry state. Operation records and
// the cumulative download count remain durable after their retry window.
func (s Store) PruneExpired(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM oxi_go.public_download_intents WHERE id IN (
 SELECT id FROM oxi_go.public_download_intents WHERE expires_at<=clock_timestamp()
 ORDER BY expires_at,id LIMIT 256 FOR UPDATE SKIP LOCKED)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM oxi_go.public_visits WHERE id IN (
 SELECT v.id FROM oxi_go.public_visits v WHERE v.expires_at<=clock_timestamp()
 AND NOT EXISTS (SELECT FROM oxi_go.public_download_intents i WHERE i.session_id=v.id)
 ORDER BY v.expires_at,v.id LIMIT 256 FOR UPDATE SKIP LOCKED)`)
		return err
	})
}
