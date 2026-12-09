package pgupload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

type sessionRow struct {
	upload.Session
	token       string
	fingerprint []byte
	released    bool
}

const sessionColumns = `id::text, state, expires_at, folder_id::text, name, size_bytes, sha256, part_size,
	conflict, COALESCE(file_id::text, ''), COALESCE(base_version::text, ''),
	COALESCE(attempt_token::text, ''), fingerprint, staging_released`

func readSession(row pgx.Row) (sessionRow, error) {
	var s sessionRow
	var digest []byte
	err := row.Scan(&s.ID, &s.State, &s.Expires, &s.FolderID, &s.Name, &s.SizeBytes, &digest, &s.PartSize,
		&s.Conflict, &s.FileID, &s.BaseVersion, &s.token, &s.fingerprint, &s.released)
	if err != nil {
		return s, err
	}
	if len(digest) != len(s.SHA256) {
		return s, errors.New("invalid stored upload digest")
	}
	s.SHA256 = contract.SHA256(digest)
	return s, nil
}

func lockOwned(ctx context.Context, tx pgx.Tx, owner contract.UserID, id string) (sessionRow, error) {
	row, err := readSession(tx.QueryRow(ctx, `SELECT `+sessionColumns+`
		FROM oxi_go.upload_sessions WHERE id = $1 AND owner_id = $2 FOR UPDATE`, id, owner))
	return row, ownedError(err)
}

func lockSession(ctx context.Context, tx pgx.Tx, id string) (sessionRow, error) {
	return readSession(tx.QueryRow(ctx, `SELECT `+sessionColumns+`
		FROM oxi_go.upload_sessions WHERE id = $1 FOR UPDATE`, id))
}

func readParts(ctx context.Context, tx pgx.Tx, id string) ([]contract.Part, error) {
	rows, err := tx.Query(ctx, `SELECT part_index, size_bytes, sha256 FROM oxi_go.upload_parts
		WHERE upload_id = $1 ORDER BY part_index`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (contract.Part, error) {
		part, err := scanPart(row)
		if err != nil {
			return contract.Part{}, err
		}
		return *part, nil
	})
}

type scanner interface{ Scan(...any) error }

func scanPart(row scanner) (*contract.Part, error) {
	var p contract.Part
	var digest []byte
	if err := row.Scan(&p.Index, &p.SizeBytes, &digest); err != nil {
		return nil, err
	}
	if len(digest) != len(p.SHA256) {
		return nil, errors.New("invalid stored part digest")
	}
	p.SHA256 = contract.SHA256(digest)
	return &p, nil
}

func hydrate(ctx context.Context, tx pgx.Tx, row sessionRow) (upload.Session, error) {
	session := row.Session
	var err error
	session.Parts, err = readParts(ctx, tx, session.ID)
	if err != nil {
		return upload.Session{}, err
	}
	if session.State == contract.Committed {
		var receipt contract.UploadReceipt
		if err := tx.QueryRow(ctx, `SELECT snapshot FROM oxi_go.upload_receipts WHERE upload_id = $1`, session.ID).Scan(&receipt); err != nil {
			return upload.Session{}, err
		}
		session.Receipt = &receipt
	}
	return session, nil
}

func expired(row sessionRow, now time.Time) bool {
	return row.State == contract.UploadExpired ||
		((row.State == contract.Uploading || row.State == contract.Committing) && !now.Before(row.Expires))
}

func fingerprint(input contract.CreateUpload) ([32]byte, error) {
	var fileID *contract.FileID
	var baseVersion *contract.VersionID
	if input.Conflict == contract.Replace {
		fileID, baseVersion = &input.FileID, &input.BaseVersion
	}
	encoded, err := json.Marshal(struct {
		FolderID    contract.FolderID
		Name        string
		Size        int64
		SHA256      contract.SHA256
		Conflict    contract.ConflictPolicy
		FileID      *contract.FileID
		BaseVersion *contract.VersionID
	}{input.FolderID, input.Name, input.SizeBytes, input.SHA256, input.Conflict, fileID, baseVersion})
	return sha256.Sum256(encoded), err
}

func (s *Store) Create(ctx context.Context, principal contract.Principal, request upload.CreateRequest) (upload.Session, bool, error) {
	type result struct {
		session upload.Session
		created bool
	}
	requestFingerprint, err := fingerprint(request.CreateUpload)
	if err != nil {
		return upload.Session{}, false, err
	}
	value, err := transact(ctx, s.pool, false, func(tx pgx.Tx) (result, error) {
		sessionExpiry, err := s.authority.LockLiveSession(ctx, tx, principal)
		if err != nil {
			return result{}, err
		}
		var reserved Limits
		err = tx.QueryRow(ctx, `SELECT bytes, part_slots, sessions
			FROM oxi_go.upload_budget WHERE singleton FOR UPDATE`).Scan(&reserved.StagingBytes, &reserved.PartSlots, &reserved.Sessions)
		if err != nil {
			return result{}, err
		}
		row, err := readSession(tx.QueryRow(ctx, `SELECT `+sessionColumns+`
			FROM oxi_go.upload_sessions WHERE owner_id = $1 AND operation_key = $2 FOR UPDATE`, principal.UserID, request.Key))
		switch {
		case err == nil:
			if err := s.authorizeContinuation(ctx, tx, principal, row.Declaration); err != nil {
				return result{}, err
			}
			now, err := currentTime(ctx, tx, sessionExpiry)
			if err != nil {
				return result{}, err
			}
			if !bytes.Equal(row.fingerprint, requestFingerprint[:]) {
				return result{}, upload.ErrKeyConflict
			}
			if expired(row, now) {
				return result{}, upload.ErrExpired
			}
			session, err := hydrate(ctx, tx, row)
			return result{session: session}, err
		case !errors.Is(err, pgx.ErrNoRows):
			return result{}, err
		}
		if !request.WithinLimits {
			return result{}, upload.ErrSize
		}
		if err := s.authority.AuthorizeUpload(ctx, tx, principal, request.Declaration); err != nil {
			return result{}, err
		}
		now, err := currentTime(ctx, tx, sessionExpiry)
		if err != nil {
			return result{}, err
		}
		count := request.PartCount()
		if request.SizeBytes > s.limits.StagingBytes-reserved.StagingBytes ||
			count > s.limits.PartSlots-reserved.PartSlots || reserved.Sessions >= s.limits.Sessions {
			return result{}, upload.ErrStagingFull
		}
		row, err = readSession(tx.QueryRow(ctx, `INSERT INTO oxi_go.upload_sessions
			(id, owner_id, operation_key, fingerprint, folder_id, name, size_bytes, sha256, part_size, conflict, file_id, base_version, expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,NULLIF($11,'')::uuid,NULLIF($12,'')::uuid,$13)
			RETURNING `+sessionColumns, request.ID, principal.UserID, request.Key, requestFingerprint[:],
			request.FolderID, request.Name, request.SizeBytes, request.SHA256[:], request.PartSize, request.Conflict,
			string(request.FileID), string(request.BaseVersion), now.Add(request.TTL)))
		if err != nil {
			return result{}, err
		}
		_, err = tx.Exec(ctx, `UPDATE oxi_go.upload_budget SET bytes = bytes + $1,
			part_slots = part_slots + $2, sessions = sessions + 1 WHERE singleton`, request.SizeBytes, count)
		return result{session: row.Session, created: true}, err
	})
	return value.session, value.created, err
}

func (s *Store) Status(ctx context.Context, principal contract.Principal, id string) (upload.Session, error) {
	return s.sessionStatus(ctx, principal, id, false)
}

func (s *Store) Cancel(ctx context.Context, principal contract.Principal, id string) (upload.Session, error) {
	return s.sessionStatus(ctx, principal, id, true)
}

func (s *Store) sessionStatus(ctx context.Context, principal contract.Principal, id string, cancel bool) (upload.Session, error) {
	return transact(ctx, s.pool, false, func(tx pgx.Tx) (upload.Session, error) {
		sessionExpiry, err := s.authority.LockLiveSession(ctx, tx, principal)
		if err != nil {
			return upload.Session{}, err
		}
		row, err := lockOwned(ctx, tx, principal.UserID, id)
		if err != nil {
			return upload.Session{}, err
		}
		if err := s.authorizeContinuation(ctx, tx, principal, row.Declaration); err != nil {
			return upload.Session{}, err
		}
		now, err := currentTime(ctx, tx, sessionExpiry)
		if err != nil {
			return upload.Session{}, err
		}
		if expired(row, now) {
			return upload.Session{}, upload.ErrExpired
		}
		if cancel && (row.State == contract.Uploading || row.State == contract.Committing) {
			_, err := tx.Exec(ctx, `UPDATE oxi_go.upload_sessions
				SET state = 'cancelled', attempt_token = NULL WHERE id = $1`, id)
			if err != nil {
				return upload.Session{}, err
			}
			row.State = contract.UploadCancelled
		}
		return hydrate(ctx, tx, row)
	})
}
