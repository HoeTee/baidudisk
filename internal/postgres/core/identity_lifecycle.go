package core

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/jackc/pgx/v5"
)

type LifecycleStore struct {
	Store
	// DisableRegistration is a deployment override of the persisted switch.
	DisableRegistration bool
	AllowedEmailDomains []string
	// Nil uses the Rust Web default (10 GiB). Zero is unlimited.
	DefaultUserQuota  *int64
	DefaultAdminQuota *int64
}

var _ identity.LifecycleBackend = LifecycleStore{}

type lifecycleUser struct {
	role                      identity.AccountRole
	active, external, pending bool
	username                  *string
	email                     string
}

func lifecycleError(status int, key, reason, message string) error {
	return &identity.LifecycleError{Status: status, Key: key, Reason: reason, Message: message}
}

func lifecycleDenied(reason string) error {
	return lifecycleError(http.StatusForbidden, "AccessDenied", reason, "Insufficient privileges for this account operation.")
}

func lifecycleInvalid(reason, message string) error {
	return lifecycleError(http.StatusBadRequest, "InvalidInput", reason, message)
}

func auditLifecycle(p contract.Principal, target contract.UserID, action identity.LifecycleAction, err error) {
	var rejected *identity.LifecycleError
	var reason string
	switch {
	case errors.As(err, &rejected):
		reason = rejected.Reason
	case errors.Is(err, identity.ErrSession):
		reason = "session_not_live"
	case errors.Is(err, identity.ErrPasswordPending):
		reason = "password_change_required"
	case errors.Is(err, identity.ErrInvalid):
		reason = "invalid_input"
	default:
		return
	}
	event := "user.lifecycle_rejected"
	switch action {
	case identity.TransferOwnership:
		event = "server_owner.transfer_rejected"
	case identity.RegisterAccount:
		event = "auth.register_rejected"
	case identity.UpgradeAccount:
		event = "user.upgrade_rejected"
	case identity.PromoteAccount:
		event = "user.promote_rejected"
	}
	slog.Info("account lifecycle request rejected", "target", "audit", "event", event,
		"reason", reason, "action", action, "caller_id", p.UserID, "session_id", p.SessionID, "target_id", target)
}

func (s LifecycleStore) RegistrationEnabled(ctx context.Context) (bool, error) {
	return s.registrationEnabled(ctx, s.Pool)
}

func (s LifecycleStore) registrationEnabled(ctx context.Context, reader identityReader) (bool, error) {
	if s.DisableRegistration {
		return false, nil
	}
	var enabled bool
	err := reader.QueryRow(ctx, `SELECT enabled AND EXISTS (SELECT FROM oxi_go.users WHERE role='owner')
	  FROM oxi_go.registration_policy WHERE singleton`).Scan(&enabled)
	return enabled, err
}

func (s LifecycleStore) requireRegistration(ctx context.Context, reader identityReader, email string) error {
	enabled, err := s.registrationEnabled(ctx, reader)
	if err != nil {
		return err
	}
	if !enabled {
		return lifecycleError(403, "RegistrationDisabled", "registration_disabled", "Public registration has been disabled by the administrator.")
	}
	if !identity.RegistrationDomainAllowed(s.AllowedEmailDomains, email) {
		return lifecycleError(403, "RegistrationDomainNotAllowed", "domain_not_allowed", "Registration is not open to this email domain.")
	}
	return nil
}

func lifecycleFence(ctx context.Context, tx pgx.Tx) error {
	var fence bool
	return tx.QueryRow(ctx, `SELECT singleton FROM oxi_go.policy_fence FOR UPDATE`).Scan(&fence)
}

// Take issuance locks in UUID order, then all affected session rows in
// session UUID order, then the exclusive policy fence. Read users after
// the fence, and never acquire another session or issuance lock below it.
func (s LifecycleStore) lifecycleTx(ctx context.Context, p contract.Principal, cmd identity.LifecycleCommand, run func(pgx.Tx, lifecycleUser, lifecycleUser) error) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		selfUpgrade := cmd.Action == identity.UpgradeAccount
		if p.UserID == "" || p.SessionID == "" || p.Kind != contract.InternalUser && !(selfUpgrade && p.Kind == contract.ExternalUser) {
			return lifecycleError(403, "Forbidden", "user_session_required", "This endpoint requires a user session")
		}
		ids := []contract.UserID{p.UserID}
		if cmd.Target != "" && cmd.Target != p.UserID {
			ids = append(ids, cmd.Target)
		}
		slices.Sort(ids)
		for _, id := range ids {
			if err := lockPasswordIssuance(ctx, tx, id); err != nil {
				return err
			}
		}
		session, err := scanIdentityRows(ctx, tx, p, `SELECT id,user_id,expires_at,access_expires_at,revoked,scopes
		  FROM oxi_go.sessions WHERE (id=$2 AND user_id=$1)
		  OR (NOT revoked AND (user_id=nullif($3,'')::uuid OR ($4 AND user_id=$1)))
		  ORDER BY id FOR UPDATE`, p.UserID, p.SessionID, cmd.Target, cmd.Action == identity.TransferOwnership)
		if err != nil {
			return err
		}
		if err = lifecycleFence(ctx, tx); err != nil {
			return err
		}
		actor, err := lifecycleAccount(ctx, tx, p.UserID)
		if err != nil {
			return err
		}
		var now time.Time
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return err
		}
		if !actor.active || actor.external != (p.Kind == contract.ExternalUser) ||
			session.revoked || !now.Before(session.expires) || !now.Before(session.access) {
			return identity.ErrSession
		}
		if err := s.requireLiveSource(ctx, tx, p); errors.Is(err, ErrSession) {
			return identity.ErrSession
		} else if err != nil {
			return err
		}
		scope := "admin:rw"
		if selfUpgrade {
			scope = "security:rw"
		}
		if !selfUpgrade && actor.role.Rank() < identity.RoleAdmin.Rank() {
			return lifecycleError(403, "Forbidden", "higher_role_required", "You do not have permission to access this endpoint")
		}
		if cmd.Action == identity.TransferOwnership && actor.role != identity.RoleOwner {
			return lifecycleError(403, "Forbidden", "caller_not_owner", "You do not have permission to access this endpoint")
		}
		if !identityScope(p.Scopes, scope) || !identityScope(session.scopes, scope) {
			return lifecycleError(403, "Forbidden", "scope_not_granted", "This credential was not issued for this area")
		}
		if actor.pending {
			return identity.ErrPasswordPending
		}
		target := actor
		if cmd.Target != "" && cmd.Target != p.UserID {
			target, err = lifecycleAccount(ctx, tx, cmd.Target)
			if err != nil {
				return err
			}
			if !selfUpgrade && cmd.Action != identity.TransferOwnership && actor.role.Rank() <= target.role.Rank() {
				return lifecycleDenied("does_not_outrank")
			}
		}
		return run(tx, actor, target)
	})
}

func lifecycleAccount(ctx context.Context, tx pgx.Tx, id contract.UserID) (lifecycleUser, error) {
	var user lifecycleUser
	err := tx.QueryRow(ctx, `SELECT role,active,external,force_password_change,username,email FROM oxi_go.users WHERE id=$1`, id).
		Scan(&user.role, &user.active, &user.external, &user.pending, &user.username, &user.email)
	if errors.Is(err, pgx.ErrNoRows) {
		err = lifecycleError(404, "NotFound", "target_not_found", "User not found.")
	}
	return user, err
}

func recordLifecycle(ctx context.Context, tx pgx.Tx, actor, target contract.UserID, action identity.LifecycleAction, value string) error {
	_, err := tx.Exec(ctx, `INSERT INTO oxi_go.account_actions(actor_id,target_id,action,new_value)
	  VALUES (nullif($1,'')::uuid,nullif($2,'')::uuid,$3,nullif($4,''))`, actor, target, action, value)
	return err
}

func lifecycleHash(password string) ([]byte, error) {
	if len(password) < 8 || len(password) > 1024 {
		return nil, lifecycleInvalid("password_length", "Password must be between 8 and 1024 bytes.")
	}
	select {
	case identityPasswordWorkers <- struct{}{}:
		defer func() { <-identityPasswordWorkers }()
		return HashPassword(password, nil), nil
	default:
		return nil, identity.ErrBusy
	}
}

func revokeLifecycleSessions(ctx context.Context, tx pgx.Tx, id contract.UserID) error {
	_, err := tx.Exec(ctx, `UPDATE oxi_go.sessions SET revoked=true WHERE user_id=$1 AND NOT revoked`, id)
	return err
}
