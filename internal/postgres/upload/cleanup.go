package pgupload

import (
	"context"
	"errors"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/jackc/pgx/v5"
)

func (s *Store) Abandon(ctx context.Context, id, token string) error {
	_, err := transact(ctx, s.pool, false, func(tx pgx.Tx) (struct{}, error) {
		session, err := lockSession(ctx, tx, id)
		if err != nil {
			return struct{}{}, err
		}
		attempt, err := readAttempt(tx.QueryRow(ctx, `SELECT token::text, backend, object_key, lease_until
			FROM oxi_go.upload_attempts WHERE upload_id = $1 AND token = $2 AND NOT released FOR UPDATE`, id, token), session.Session)
		if errors.Is(err, pgx.ErrNoRows) {
			return struct{}{}, nil
		}
		if err != nil {
			return struct{}{}, err
		}
		if session.token == token {
			if _, err := tx.Exec(ctx, `UPDATE oxi_go.upload_sessions SET state = 'uploading', attempt_token = NULL WHERE id = $1`, id); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, s.releasePreparation(ctx, tx, id, attempt)
	})
	return err
}

func (s *Store) releasePreparation(ctx context.Context, tx pgx.Tx, id string, attempt attemptRow) error {
	if err := s.preparations.ReleaseUploadObject(ctx, tx, attempt.Attempt); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE oxi_go.upload_attempts SET released = true WHERE upload_id = $1 AND token = $2`, id, attempt.Token)
	return err
}

func (s *Store) CleanupCandidates(ctx context.Context, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `WITH candidates AS (
		(SELECT id FROM oxi_go.upload_sessions WHERE NOT staging_released
			AND state IN ('committed', 'cancelled', 'expired') ORDER BY id LIMIT $1)
		UNION
		(SELECT id FROM oxi_go.upload_sessions WHERE NOT staging_released
			AND expires_at <= statement_timestamp() ORDER BY expires_at, id LIMIT $1)
		UNION
		(SELECT upload_id AS id FROM oxi_go.upload_attempts WHERE NOT released
			AND lease_until <= statement_timestamp() ORDER BY lease_until, upload_id LIMIT $1)
	) SELECT id::text FROM candidates ORDER BY id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func isTerminal(state contract.UploadState) bool {
	return state == contract.Committed || state == contract.UploadCancelled || state == contract.UploadExpired
}

func (s *Store) PrepareCleanup(ctx context.Context, id string) (bool, error) {
	return transact(ctx, s.pool, false, func(tx pgx.Tx) (bool, error) {
		session, err := lockSession(ctx, tx, id)
		if err != nil {
			return false, err
		}
		now, err := dbTime(ctx, tx)
		if err != nil {
			return false, err
		}
		if !isTerminal(session.State) && expired(session, now) {
			_, err := tx.Exec(ctx, `UPDATE oxi_go.upload_sessions SET state = 'expired', attempt_token = NULL WHERE id = $1`, id)
			if err != nil {
				return false, err
			}
			session.State, session.token = contract.UploadExpired, ""
		}
		terminal := isTerminal(session.State)
		rows, err := tx.Query(ctx, `SELECT token::text, backend, object_key, lease_until FROM oxi_go.upload_attempts
			WHERE upload_id = $1 AND NOT released AND ($2 OR lease_until <= $3)
			ORDER BY backend, object_key FOR UPDATE`, id, terminal, now)
		if err != nil {
			return false, err
		}
		attempts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (attemptRow, error) {
			return readAttempt(row, session.Session)
		})
		if err != nil {
			return false, err
		}
		for _, attempt := range attempts {
			if session.token == attempt.Token {
				_, err := tx.Exec(ctx, `UPDATE oxi_go.upload_sessions SET state = 'uploading', attempt_token = NULL WHERE id = $1`, id)
				if err != nil {
					return false, err
				}
				break
			}
		}
		for _, attempt := range attempts {
			if err := s.releasePreparation(ctx, tx, id, attempt); err != nil {
				return false, err
			}
		}
		return terminal && !session.released, nil
	})
}

func (s *Store) ReleaseStaging(ctx context.Context, id string) error {
	_, err := transact(ctx, s.pool, false, func(tx pgx.Tx) (struct{}, error) {
		var singleton bool
		if err := tx.QueryRow(ctx, `SELECT singleton FROM oxi_go.upload_budget WHERE singleton FOR UPDATE`).Scan(&singleton); err != nil {
			return struct{}{}, err
		}
		session, err := lockSession(ctx, tx, id)
		if err != nil || session.released {
			return struct{}{}, err
		}
		if !isTerminal(session.State) {
			return struct{}{}, errors.New("cannot release live upload staging")
		}
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.upload_sessions SET staging_released = true WHERE id = $1`, id); err != nil {
			return struct{}{}, err
		}
		_, err = tx.Exec(ctx, `UPDATE oxi_go.upload_budget SET bytes = bytes - $1,
			part_slots = part_slots - $2, sessions = sessions - 1 WHERE singleton`, session.SizeBytes, session.PartCount())
		return struct{}{}, err
	})
	return err
}
