package pgupload

import (
	"context"
	"errors"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

type partAccess struct {
	length   int64
	previous *contract.Part
}

func (s *Store) accessPart(ctx context.Context, tx pgx.Tx, principal contract.Principal, id string, index int64) (partAccess, error) {
	sessionExpiry, err := s.authority.LockLiveSession(ctx, tx, principal)
	if err != nil {
		return partAccess{}, err
	}
	row, err := lockOwned(ctx, tx, principal.UserID, id)
	if err != nil {
		return partAccess{}, err
	}
	now, err := currentTime(ctx, tx, sessionExpiry)
	if err != nil {
		return partAccess{}, err
	}
	if expired(row, now) {
		return partAccess{}, upload.ErrExpired
	}
	if row.State == contract.UploadCancelled {
		return partAccess{}, upload.ErrCancelled
	}
	if err := s.authority.AuthorizeUpload(ctx, tx, principal, row.Declaration); err != nil {
		return partAccess{}, err
	}
	length, err := row.PartLength(index)
	if err != nil {
		return partAccess{}, err
	}
	previous, err := scanPart(tx.QueryRow(ctx, `SELECT part_index, size_bytes, sha256 FROM oxi_go.upload_parts
		WHERE upload_id = $1 AND part_index = $2`, id, index))
	if errors.Is(err, pgx.ErrNoRows) {
		if row.State != contract.Uploading {
			return partAccess{}, errors.New("completing upload has an incomplete part manifest")
		}
		err = nil
	}
	return partAccess{length, previous}, err
}

func (s *Store) InspectPart(ctx context.Context, principal contract.Principal, id string, index int64) (int64, *contract.Part, error) {
	part, err := transact(ctx, s.pool, false, func(tx pgx.Tx) (partAccess, error) {
		return s.accessPart(ctx, tx, principal, id, index)
	})
	return part.length, part.previous, err
}

func (s *Store) AcknowledgePart(ctx context.Context, principal contract.Principal, id string, part contract.Part) error {
	_, err := transact(ctx, s.pool, false, func(tx pgx.Tx) (struct{}, error) {
		access, err := s.accessPart(ctx, tx, principal, id, part.Index)
		switch {
		case err != nil:
			return struct{}{}, err
		case access.previous != nil && *access.previous != part:
			return struct{}{}, upload.ErrPartConflict
		case access.previous != nil:
			return struct{}{}, nil
		case part.SizeBytes != access.length:
			return struct{}{}, upload.ErrDigest
		}
		_, err = tx.Exec(ctx, `INSERT INTO oxi_go.upload_parts (upload_id, part_index, size_bytes, sha256)
			VALUES ($1, $2, $3, $4)`, id, part.Index, part.SizeBytes, part.SHA256[:])
		return struct{}{}, err
	})
	return err
}
