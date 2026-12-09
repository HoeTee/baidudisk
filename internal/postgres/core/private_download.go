package core

import (
	"context"
	"errors"
	"net/url"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	pgsharing "github.com/AtalayaLabs/OxiCloud/internal/postgres/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/jackc/pgx/v5"
)

func (s ShareDelivery) privateBinding(ctx context.Context, tx pgx.Tx, p contract.Principal, target sharing.IntentTarget) (pgsharing.Binding, error) {
	var binding pgsharing.Binding
	if p.Kind != contract.InternalUser || !target.Valid() {
		return binding, download.ErrNotFound
	}
	if err := s.Catalog.Store.BeginRead(ctx, tx, p); err != nil {
		return binding, err
	}
	if target.ArchiveID != "" {
		job, err := s.Jobs.AuthorizeDelivery(ctx, tx, p, target.ArchiveID)
		if err != nil {
			return binding, err
		}
		if job.State != contract.ArchiveReady || job.Artifact == nil {
			return binding, download.ErrNotReady
		}
		binding.ArchiveID, binding.ArchiveDigest = &job.ID, job.Artifact.Digest[:]
		return binding, nil
	}
	id := string(target.FileID)
	if err := lockedFiles(ctx, tx, []string{id}); err != nil {
		return binding, err
	}
	n, err := require(ctx, tx, p, id, "file", readLevel, true)
	if err != nil {
		return binding, downloadError(err)
	}
	if n.version == "" {
		return binding, download.ErrNotFound
	}
	binding.FileID, binding.VersionID = &id, &n.version
	return binding, nil
}

func (s ShareDelivery) MintPrivate(ctx context.Context, p contract.Principal, key string, target sharing.IntentTarget) (result sharing.Intent, err error) {
	if !operations.ValidID(key) || !target.Valid() {
		return result, sharing.ErrInvalid
	}
	err = pgx.BeginFunc(ctx, s.Catalog.Pool, func(tx pgx.Tx) error {
		binding, err := s.privateBinding(ctx, tx, p, target)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO oxi_go.private_download_intents(id,user_id,session_id,replay_key,file_id,version_id,archive_id,archive_digest,expires_at)
  VALUES ($1,$2,$3,$4,$5,$6,$7,$8,clock_timestamp()+interval '10 minutes')
  ON CONFLICT(session_id,replay_key) DO UPDATE SET replay_key=excluded.replay_key
  WHERE private_download_intents.user_id=excluded.user_id
    AND (private_download_intents.file_id,private_download_intents.version_id,private_download_intents.archive_id,private_download_intents.archive_digest)
     IS NOT DISTINCT FROM (excluded.file_id,excluded.version_id,excluded.archive_id,excluded.archive_digest)
    AND private_download_intents.expires_at>clock_timestamp()
  RETURNING id,expires_at`, NewID(), p.UserID, p.SessionID, key,
			binding.FileID, binding.VersionID, binding.ArchiveID, binding.ArchiveDigest).Scan(&result.ID, &result.ExpiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return sharing.ErrConflict
		}
		if err != nil {
			return err
		}
		query := url.Values{"intent": {result.ID}}
		path := "/api/web/archives/" + target.ArchiveID + "/content"
		if target.FileID != "" {
			path = "/api/files/" + string(target.FileID)
			query.Set("original", "true")
		}
		result.URL = path + "?" + query.Encode()
		return nil
	})
	return
}

func checkPrivateBinding(ctx context.Context, tx pgx.Tx, p contract.Principal, id string, b pgsharing.Binding) error {
	var live bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.private_download_intents
  WHERE id=$1 AND user_id=$2 AND session_id=$3 AND expires_at>clock_timestamp()
   AND (file_id,version_id,archive_id,archive_digest) IS NOT DISTINCT FROM ($4::uuid,$5::uuid,$6::uuid,$7::bytea))`,
		id, p.UserID, p.SessionID, b.FileID, b.VersionID, b.ArchiveID, b.ArchiveDigest).Scan(&live)
	if err == nil && !live {
		return download.ErrNotFound
	}
	return err
}

func (s ShareDelivery) PrunePrivate(ctx context.Context) error {
	_, err := s.Catalog.Pool.Exec(ctx, `DELETE FROM oxi_go.private_download_intents
  WHERE id IN (SELECT id FROM oxi_go.private_download_intents WHERE expires_at<=clock_timestamp() ORDER BY expires_at LIMIT 100)`)
	return err
}

func deliveryBinding(d download.Delivery) pgsharing.Binding {
	if d.ArchiveID != "" {
		return pgsharing.Binding{ArchiveID: &d.ArchiveID, ArchiveDigest: d.ArchiveDigest[:]}
	}
	file, version := string(d.Version.FileID), string(d.Version.ID)
	return pgsharing.Binding{FileID: &file, VersionID: &version}
}

func verifyDeliveryIntent(ctx context.Context, tx pgx.Tx, p contract.Principal, d download.Delivery, event *operations.Event) error {
	id := sharing.RequestIntent(ctx)
	if id == "" {
		return nil
	}
	if err := checkPrivateBinding(ctx, tx, p, id, deliveryBinding(d)); err != nil {
		return err
	}
	event.OperationID = operations.OperationID(id)
	return nil
}
