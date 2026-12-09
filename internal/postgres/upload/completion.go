package pgupload

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

type attemptRow struct {
	upload.Attempt
	leaseUntil time.Time
}

func readAttempt(scan scanner, session upload.Session) (attemptRow, error) {
	var attempt attemptRow
	attempt.Object.SizeBytes, attempt.Object.SHA256 = session.SizeBytes, session.SHA256
	err := scan.Scan(&attempt.Token, &attempt.Object.Ref.Backend, &attempt.Object.Ref.Key, &attempt.leaseUntil)
	return attempt, err
}

func activeAttempt(ctx context.Context, tx pgx.Tx, session sessionRow) (attemptRow, error) {
	return readAttempt(tx.QueryRow(ctx, `SELECT token::text, backend, object_key, lease_until FROM oxi_go.upload_attempts
		WHERE upload_id = $1 AND token = $2 AND NOT released FOR UPDATE`, session.ID, session.token), session.Session)
}

func verifyParts(session upload.Session) error {
	if int64(len(session.Parts)) != session.PartCount() {
		return upload.ErrMissingParts
	}
	for index, part := range session.Parts {
		length, err := session.PartLength(int64(index))
		if err != nil || part.Index != int64(index) || part.SizeBytes != length {
			return errors.New("invalid stored upload part geometry")
		}
	}
	return nil
}

func (s *Store) Claim(ctx context.Context, principal contract.Principal, id, token string, ttl time.Duration) (upload.Completion, error) {
	return transact(ctx, s.pool, false, func(tx pgx.Tx) (upload.Completion, error) {
		sessionExpiry, err := s.authority.LockLiveSession(ctx, tx, principal)
		if err != nil {
			return upload.Completion{}, err
		}
		row, err := lockOwned(ctx, tx, principal.UserID, id)
		if err != nil {
			return upload.Completion{}, err
		}
		now, err := currentTime(ctx, tx, sessionExpiry)
		if err != nil {
			return upload.Completion{}, err
		}
		if expired(row, now) {
			return upload.Completion{}, upload.ErrExpired
		}
		if row.State == contract.UploadCancelled {
			return upload.Completion{}, upload.ErrCancelled
		}
		if row.State != contract.Committed || s.reauthorizeContinuations {
			if err := s.authority.AuthorizeUpload(ctx, tx, principal, row.Declaration); err != nil {
				return upload.Completion{}, err
			}
		}
		session, err := hydrate(ctx, tx, row)
		if err != nil || session.Receipt != nil {
			return upload.Completion{Session: session}, err
		}
		if row.token != "" {
			pending, err := activeAttempt(ctx, tx, row)
			if err != nil {
				return upload.Completion{}, err
			}
			if now.Before(pending.leaseUntil) {
				return upload.Completion{Session: session}, nil
			}
		}
		if err := verifyParts(session); err != nil {
			return upload.Completion{}, err
		}
		attempt := upload.Attempt{Token: token, Object: contract.ObjectSpec{
			Ref: contract.ObjectRef{Backend: s.backend, Key: token}, SizeBytes: session.SizeBytes, SHA256: session.SHA256,
		}}
		if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.upload_attempts
			(upload_id, token, backend, object_key, lease_until) VALUES ($1,$2,$3,$4,$5)`,
			id, token, s.backend, attempt.Object.Ref.Key, now.Add(ttl)); err != nil {
			return upload.Completion{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.upload_sessions SET state = 'committing',
			attempt_token = $2 WHERE id = $1`, id, token); err != nil {
			return upload.Completion{}, err
		}
		if err := s.preparations.ReserveUploadObject(ctx, tx, attempt); err != nil {
			return upload.Completion{}, err
		}
		session.State = contract.Committing
		return upload.Completion{Session: session, Attempt: &attempt}, nil
	})
}

func (s *Store) Finalize(ctx context.Context, principal contract.Principal, candidate upload.Completion, mime string) (contract.UploadReceipt, error) {
	return transact(ctx, s.pool, true, func(tx pgx.Tx) (contract.UploadReceipt, error) {
		sessionExpiry, err := s.authority.LockLiveSession(ctx, tx, principal)
		if err != nil {
			return contract.UploadReceipt{}, err
		}
		var owns bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.upload_sessions WHERE id = $1 AND owner_id = $2)`,
			candidate.ID, principal.UserID).Scan(&owns)
		if err != nil {
			return contract.UploadReceipt{}, err
		}
		if !owns {
			return contract.UploadReceipt{}, upload.ErrNotFound
		}
		if err := s.catalog.LockPublication(ctx, tx, principal, candidate.Declaration); err != nil {
			return contract.UploadReceipt{}, err
		}
		row, err := lockOwned(ctx, tx, principal.UserID, candidate.ID)
		if err != nil {
			return contract.UploadReceipt{}, err
		}
		now, err := currentTime(ctx, tx, sessionExpiry)
		if err != nil {
			return contract.UploadReceipt{}, err
		}
		switch {
		case expired(row, now):
			return contract.UploadReceipt{}, upload.ErrExpired
		case row.State == contract.Committed:
			if err := s.authorizeContinuation(ctx, tx, principal, row.Declaration); err != nil {
				return contract.UploadReceipt{}, err
			}
			session, err := hydrate(ctx, tx, row)
			if err != nil {
				return contract.UploadReceipt{}, err
			}
			return *session.Receipt, nil
		case row.State == contract.UploadCancelled:
			return contract.UploadReceipt{}, upload.ErrCancelled
		case row.token != candidate.Attempt.Token || row.Declaration != candidate.Declaration:
			return contract.UploadReceipt{}, upload.ErrBusy
		}
		attempt, err := activeAttempt(ctx, tx, row)
		if err != nil {
			return contract.UploadReceipt{}, err
		}
		parts, err := readParts(ctx, tx, row.ID)
		if err != nil {
			return contract.UploadReceipt{}, err
		}
		if !slices.Equal(parts, candidate.Parts) || attempt.Attempt != *candidate.Attempt {
			return contract.UploadReceipt{}, errors.New("upload preparation does not match persisted manifest")
		}
		if err := s.authority.AuthorizeUpload(ctx, tx, principal, row.Declaration); err != nil {
			return contract.UploadReceipt{}, err
		}
		now, err = currentTime(ctx, tx, sessionExpiry)
		if err != nil {
			return contract.UploadReceipt{}, err
		}
		if expired(row, now) {
			return contract.UploadReceipt{}, upload.ErrExpired
		}
		if !now.Before(attempt.leaseUntil) {
			return contract.UploadReceipt{}, upload.ErrBusy
		}
		file, version, err := s.catalog.PublishUpload(ctx, tx, Publication{
			Principal: principal, UploadID: row.ID, Declaration: row.Declaration, Attempt: attempt.Attempt, MIMEType: mime,
		})
		if err != nil {
			return contract.UploadReceipt{}, err
		}
		if !upload.IsUUID(string(file.ID)) || !upload.IsUUID(string(version)) || file.FolderID != row.FolderID ||
			file.Size != row.SizeBytes || file.Name == "" || file.MIMEType != mime ||
			file.CreatedAt.IsZero() || file.ModifiedAt.IsZero() {
			return contract.UploadReceipt{}, errors.New("catalog returned an inconsistent upload receipt")
		}
		file.CreatedAt, file.ModifiedAt = file.CreatedAt.UTC(), file.ModifiedAt.UTC()
		receipt := contract.UploadReceipt{File: file, VersionID: version, SizeBytes: row.SizeBytes, SHA256: row.SHA256}
		if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.upload_receipts (upload_id, snapshot) VALUES ($1,$2)`, row.ID, receipt); err != nil {
			return contract.UploadReceipt{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.upload_attempts SET released = true WHERE upload_id = $1 AND token = $2`,
			row.ID, row.token); err != nil {
			return contract.UploadReceipt{}, err
		}
		_, err = tx.Exec(ctx, `UPDATE oxi_go.upload_sessions SET state = 'committed', attempt_token = NULL WHERE id = $1`, row.ID)
		return receipt, err
	})
}
