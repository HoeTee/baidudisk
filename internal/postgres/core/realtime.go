package core

import (
	"context"
	"errors"
	"slices"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/realtime"
	"github.com/jackc/pgx/v5"
)

type RealtimeStore struct {
	Store           Store
	OperationsAdmin bool
}

var _ realtime.Backend = RealtimeStore{}

func (s RealtimeStore) withLive(ctx context.Context, p contract.Principal, fn func(pgx.Tx) error) error {
	err := (IdentityStore{Store: s.Store}).withIdentity(ctx, p, "realtime", identityGate{scope: liveScope(p.Scopes)}, "", func(tx pgx.Tx) error {
		var scopes []string
		if err := tx.QueryRow(ctx, `SELECT scopes FROM oxi_go.sessions WHERE id=$1`, p.SessionID).Scan(&scopes); err != nil {
			return err
		}
		if !slices.Equal(scopes, p.Scopes) {
			return realtime.ErrSession
		}
		return fn(tx)
	})
	if errors.Is(err, identity.ErrSession) || errors.Is(err, identity.ErrPasswordPending) || errors.Is(err, identity.ErrDenied) {
		return realtime.ErrSession
	}
	return err
}

func (s RealtimeStore) Issue(ctx context.Context, p contract.Principal) (string, error) {
	raw := NewID()
	digest := DigestToken(raw)
	err := s.withLive(ctx, p, func(tx pgx.Tx) error {
		// Keep cleanup bounded even after a previously busy server was offline.
		if _, err := tx.Exec(ctx, `DELETE FROM oxi_go.realtime_tickets WHERE digest IN (
   SELECT digest FROM oxi_go.realtime_tickets WHERE expires_at<=clock_timestamp()
   ORDER BY expires_at LIMIT 64 FOR UPDATE SKIP LOCKED)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('realtime_ticket:' || $1::text,0))`, p.SessionID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.realtime_tickets(digest,session_id,scopes,expires_at)
   SELECT $1,$2,$3,clock_timestamp()+make_interval(secs=>$4)
WHERE (SELECT count(*) FROM oxi_go.realtime_tickets WHERE session_id=$2 AND expires_at>clock_timestamp())<32`, digest[:], p.SessionID, p.Scopes, realtime.TicketTTL.Seconds())
		if err == nil && tag.RowsAffected() == 0 {
			return realtime.ErrTicketLimit
		}
		return err
	})
	return raw, err
}

func (s RealtimeStore) Redeem(ctx context.Context, p contract.Principal, raw string) error {
	digest := DigestToken(raw)
	return s.withLive(ctx, p, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM oxi_go.realtime_tickets
   WHERE digest=$1 AND session_id=$2 AND scopes=$3 AND expires_at>clock_timestamp()`, digest[:], p.SessionID, p.Scopes)
		if err == nil && tag.RowsAffected() != 1 {
			return realtime.ErrTicket
		}
		return err
	})
}

func (s RealtimeStore) Check(ctx context.Context, p contract.Principal, topics []realtime.Topic, send func([]bool) error) error {
	return s.withLive(ctx, p, func(tx pgx.Tx) error {
		allowed := make([]bool, len(topics))
		folders := []string{}
		var jobAllowed *bool
		for i, t := range topics {
			switch t.Kind {
			case realtime.Notifications:
				allowed[i] = t.ID == string(p.UserID) && identityScope(p.Scopes, "account:ro")
			case realtime.UserAuthz:
				allowed[i] = t.ID == string(p.UserID)
			case realtime.ServerStatus:
				allowed[i] = identityScope(p.Scopes, "files:ro")
			case realtime.Job:
				if s.OperationsAdmin && jobAllowed == nil {
					err := s.Store.RequireOperationsAdmin(ctx, tx, p, false)
					if err != nil && !errors.Is(err, ErrScope) && !errors.Is(err, ErrDenied) {
						return err
					}
					value := err == nil
					jobAllowed = &value
				}
				allowed[i] = jobAllowed != nil && *jobAllowed
			case realtime.Folder:
				if operations.ValidID(t.ID) && identityScope(p.Scopes, "files:ro") {
					folders = append(folders, t.ID)
				}
			}
		}
		if len(folders) != 0 {
			rows, err := tx.Query(ctx, `SELECT id FROM oxi_go.nodes
    WHERE id=ANY($1::uuid[]) AND kind='folder' AND NOT trashed AND oxi_go.permission(id,$2,drive_id,false)>=1`, folders, p.UserID)
			if err != nil {
				return err
			}
			visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for i, t := range topics {
				if t.Kind == realtime.Folder {
					allowed[i] = slices.Contains(visible, t.ID)
				}
			}
		}
		return send(allowed)
	})
}

// WithCollabFile is the R3C authorization boundary for every operation,
// including replay. R3C must call it for each frame before using its
// transaction to read/publish data or send it to this exact session.
func (s RealtimeStore) WithCollabFile(ctx context.Context, p contract.Principal, fileID string, write bool, run func(pgx.Tx) error) error {
	if !operations.ValidID(fileID) {
		return ErrMissing
	}
	scope, level := "files:ro", readLevel
	if write {
		scope, level = "files:rw", writeLevel
	}
	return s.withLive(ctx, p, func(tx pgx.Tx) error {
		if !identityScope(p.Scopes, scope) {
			return ErrDenied
		}
		if _, err := require(ctx, tx, p, fileID, "file", level, false); err != nil {
			return err
		}
		return run(tx)
	})
}

func liveScope(scopes []string) string {
	for _, scope := range []string{"account:ro", "files:ro", "admin:ro", "sharing:ro"} {
		if identityScope(scopes, scope) {
			return scope
		}
	}
	return "realtime:disabled"
}
