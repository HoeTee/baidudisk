package core

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/dpop"
	pgdpop "github.com/AtalayaLabs/OxiCloud/internal/postgres/identity/dpop"
	"github.com/jackc/pgx/v5"
)

// CheckDPoP uses the current cookie-session row. The caller must resolve the
// cookie for the declared route and apply CSRF before calling this method.
// For lifecycle writes, pass the refresh or logout action in mutate so the
// proof decision and action share the same exclusive session lock.
func (s Store) CheckDPoP(r *http.Request, p contract.Principal, gate dpop.Gate, route dpop.Route, mutate func(pgx.Tx) error) (dpop.Decision, error) {
	if !gate.Enabled(route) {
		if mutate != nil {
			return dpop.Decision{}, pgx.BeginFunc(r.Context(), s.Pool, mutate)
		}
		return dpop.Decision{}, nil
	}
	ctx := r.Context()
	var decision dpop.Decision
	var mutationErr error
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		bound, now, err := lockDPoPSession(ctx, tx, p, route == dpop.BrowserRefresh, mutate != nil, nil)
		if err != nil {
			return err
		}
		decision, err = gate.Check(r, route, p, bound, func(ctx context.Context, id [32]byte, expires time.Time) (bool, error) {
			return pgdpop.Consume(ctx, tx, id, expires)
		}, now)
		if err != nil || decision.Reason != "" || mutate == nil {
			return err
		}
		// Preserve replay consumption even when the guarded operation rolls back.
		mutationErr = pgx.BeginFunc(ctx, tx, mutate)
		return nil
	})
	if errors.Is(err, ErrSession) {
		dpopSessionAudit(p, "dpop.verify_failed", "session_not_live")
	}
	return decision, errors.Join(err, mutationErr)
}

// BindDPoPSession binds once, after the browser cookie and CSRF checks. The
// access and refresh cookies must refer to the same current internal session.
func (s Store) BindDPoPSession(ctx context.Context, p contract.Principal, refresh string, thumbprint dpop.Thumbprint) error {
	if len(refresh) != 64 {
		dpopSessionAudit(p, "dpop.bind_rejected", "session_not_live")
		return ErrSession
	}
	hash := DigestToken(refresh)
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		bound, _, err := lockDPoPSession(ctx, tx, p, false, true, hash[:])
		if err != nil {
			return err
		}
		if bound != nil {
			return dpop.ErrAlreadyBound
		}
		_, err = tx.Exec(ctx, `UPDATE oxi_go.sessions SET dpop_jkt=$2 WHERE id=$1`, p.SessionID, thumbprint.String())
		return err
	})
	switch {
	case errors.Is(err, ErrSession):
		dpopSessionAudit(p, "dpop.bind_rejected", "session_not_live")
	case errors.Is(err, dpop.ErrAlreadyBound):
		dpopSessionAudit(p, "dpop.bind_rejected", "already_bound")
	case err == nil:
		dpopSessionAudit(p, "dpop.bound_at_login", "session_bound")
	}
	return err
}

func lockDPoPSession(ctx context.Context, tx pgx.Tx, p contract.Principal, allowExpiredAccess, write bool, refreshDigest []byte) (*dpop.Thumbprint, time.Time, error) {
	if p.Kind != contract.InternalUser || p.SessionID == "" || p.UserID == "" {
		return nil, time.Time{}, ErrSession
	}
	lock := " FOR SHARE"
	if write {
		lock = " FOR UPDATE"
	}
	var stored *string
	var expires, access time.Time
	var revoked bool
	err := tx.QueryRow(ctx, `SELECT dpop_jkt, expires_at, access_expires_at, revoked FROM oxi_go.sessions
    WHERE id=$1 AND user_id=$2 AND ($3::bytea IS NULL OR refresh=$3)`+lock,
		p.SessionID, p.UserID, refreshDigest).Scan(&stored, &expires, &access, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, time.Time{}, ErrSession
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	var fence bool
	if err := tx.QueryRow(ctx, `SELECT singleton FROM oxi_go.policy_fence FOR SHARE`).Scan(&fence); err != nil {
		return nil, time.Time{}, err
	}
	var eligible bool
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT active AND NOT external, clock_timestamp() FROM oxi_go.users WHERE id=$1`, p.UserID).Scan(&eligible, &now); err != nil {
		return nil, time.Time{}, err
	}
	if !eligible || revoked || !now.Before(expires) || !allowExpiredAccess && !now.Before(access) {
		return nil, now, ErrSession
	}
	if stored == nil {
		return nil, now, nil
	}
	thumbprint, err := dpop.ParseThumbprint(*stored)
	return &thumbprint, now, err
}

func dpopSessionAudit(p contract.Principal, event, reason string) {
	slog.Info("browser DPoP session", "target", "audit", "event", event, "reason", reason,
		"caller_id", p.UserID, "session_id", p.SessionID)
}
