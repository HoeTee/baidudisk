package core

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/jackc/pgx/v5"
)

type IdentityStore struct{ Store Store }

var _ identity.Backend = IdentityStore{}

type identityLocks uint8

const (
	lockCaller identityLocks = iota
	lockRevocation
	lockPasswordSessions
)

type identityGate struct {
	scope               string
	admin, allowPending bool
	locks               identityLocks
}

type identityRow struct {
	user            contract.UserID
	expires, access time.Time
	revoked         bool
	scopes          []string
}

func identityAudit(p contract.Principal, operation string, target contract.SessionID, reason string) {
	if p.Kind != contract.InternalUser {
		p.UserID, p.SessionID = "", ""
	}
	slog.Info("identity operation rejected", "target", "audit", "event", "identity.access_rejected",
		"operation", operation, "reason", reason, "caller_id", p.UserID, "session_id", p.SessionID, "target_session_id", target)
}

func (s IdentityStore) withIdentity(ctx context.Context, p contract.Principal, operation string, gate identityGate, target contract.SessionID, run func(pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, s.Store.Pool, func(tx pgx.Tx) error {
		if p.Kind != contract.InternalUser || p.UserID == "" || p.SessionID == "" {
			return identity.ErrDenied
		}
		actor, err := lockIdentityRows(ctx, tx, p, gate, target)
		if err != nil {
			return err
		}
		var fence bool
		if err := tx.QueryRow(ctx, `SELECT singleton FROM oxi_go.policy_fence FOR SHARE`).Scan(&fence); err != nil {
			return err
		}
		var role string
		var active, external, pending bool
		var now time.Time
		err = tx.QueryRow(ctx, `SELECT role,active,external,force_password_change,clock_timestamp() FROM oxi_go.users WHERE id=$1`, p.UserID).
			Scan(&role, &active, &external, &pending, &now)
		if err != nil {
			return err
		}
		if !active || external || actor.revoked || !now.Before(actor.expires) || !now.Before(actor.access) {
			return identity.ErrSession
		}
		if err := s.Store.requireLiveSource(ctx, tx, p); errors.Is(err, ErrSession) {
			return identity.ErrSession
		} else if err != nil {
			return err
		}
		if (gate.admin && role != "owner" && role != "admin") ||
			!identityScope(actor.scopes, gate.scope) || !identityScope(p.Scopes, gate.scope) {
			return identity.ErrDenied
		}
		if pending && !gate.allowPending {
			return identity.ErrPasswordPending
		}
		return run(tx)
	})
	switch {
	case errors.Is(err, identity.ErrSession):
		identityAudit(p, operation, target, "session_not_live")
	case errors.Is(err, identity.ErrDenied):
		identityAudit(p, operation, target, "principal_role_or_scope")
	case errors.Is(err, identity.ErrPasswordPending):
		identityAudit(p, operation, target, "password_change_required")
	case errors.Is(err, identity.ErrMissing):
		identityAudit(p, operation, target, "session_not_visible")
	case errors.Is(err, identity.ErrUsernameTaken):
		identityAudit(p, operation, target, "username_taken")
	case errors.Is(err, identity.ErrUsernameClaimed):
		identityAudit(p, operation, target, "username_immutable")
	case errors.Is(err, identity.ErrCurrentPassword):
		identityAudit(p, operation, target, "credential_changed")
	}
	return err
}

func identityScope(scopes []string, required string) bool {
	for _, current := range scopes {
		if current == required || strings.HasSuffix(required, ":ro") && current == strings.TrimSuffix(required, ":ro")+":rw" {
			return true
		}
	}
	return false
}

func lockIdentityRows(ctx context.Context, tx pgx.Tx, p contract.Principal, gate identityGate, target contract.SessionID) (identityRow, error) {
	const columns = `SELECT id,user_id,expires_at,access_expires_at,revoked,scopes FROM oxi_go.sessions`
	switch gate.locks {
	case lockPasswordSessions:
		if err := lockPasswordIssuance(ctx, tx, p.UserID); err != nil {
			return identityRow{}, err
		}
		return scanIdentityRows(ctx, tx, p, columns+` WHERE user_id=$1 AND (id=$2 OR NOT revoked) ORDER BY id FOR UPDATE`, p.UserID, p.SessionID)
	case lockRevocation:
		return scanIdentityRows(ctx, tx, p, columns+` WHERE (id=$2 AND user_id=$1)
    OR (id=$3 AND ($4 OR user_id=$1)) ORDER BY id FOR UPDATE`, p.UserID, p.SessionID, target, gate.admin)
	default:
		return scanIdentityRows(ctx, tx, p, columns+` WHERE id=$2 AND user_id=$1 FOR SHARE`, p.UserID, p.SessionID)
	}
}

func scanIdentityRows(ctx context.Context, tx pgx.Tx, p contract.Principal, query string, args ...any) (identityRow, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return identityRow{}, err
	}
	defer rows.Close()
	var actor identityRow
	for rows.Next() {
		var id contract.SessionID
		var row identityRow
		if err := rows.Scan(&id, &row.user, &row.expires, &row.access, &row.revoked, &row.scopes); err != nil {
			return identityRow{}, err
		}
		if id == p.SessionID && row.user == p.UserID {
			actor = row
		}
	}
	if err := rows.Err(); err != nil {
		return identityRow{}, err
	}
	if actor.user == "" {
		return identityRow{}, identity.ErrSession
	}
	return actor, nil
}

// RequireIdentityPasswordChanged is for ordinary protected operations after
// they have locked the session and policy fence. Authentication recovery
// endpoints (me, change-password, refresh, logout) must remain reachable.
func (s Store) RequireIdentityPasswordChanged(ctx context.Context, tx identityReader, p contract.Principal) error {
	var pending bool
	if err := tx.QueryRow(ctx, `SELECT force_password_change FROM oxi_go.users WHERE id=$1`, p.UserID).Scan(&pending); err != nil {
		return err
	}
	if pending {
		identityAudit(p, "ordinary_access", "", "password_change_required")
		return identity.ErrPasswordPending
	}
	return nil
}
