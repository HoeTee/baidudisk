package core

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/jackc/pgx/v5"
)

func auditProvider(operation string, id contract.UserID, err error) {
	if err == nil {
		return
	}
	var reason string
	switch {
	case errors.Is(err, providers.ErrIneligible):
		reason = "provider_account_ineligible"
	case errors.Is(err, providers.ErrLinked):
		reason = "already_linked"
	case errors.Is(err, providers.ErrLinkedElsewhere):
		reason = "already_linked_elsewhere"
	case errors.Is(err, providers.ErrEmail):
		reason = "email_mismatch"
	case errors.Is(err, providers.ErrNoEmail):
		reason = "email_not_provided"
	case errors.Is(err, providers.ErrNoAlternative):
		reason = "no_alternative_auth"
	case errors.Is(err, providers.ErrFlow):
		reason = "invalid_or_consumed_flow"
	case errors.Is(err, identity.ErrPasswordPending), errors.Is(err, download.ErrPasswordPending):
		reason = "password_change_required"
	case errors.Is(err, identity.ErrSession), errors.Is(err, ErrSession), errors.Is(err, download.ErrUnauthenticated):
		reason = "session_not_live"
	case errors.Is(err, identity.ErrDenied), errors.Is(err, download.ErrForbidden):
		reason = "principal_role_or_scope"
	case errors.Is(err, download.ErrNotFound):
		reason = "resource_not_visible"
	default:
		return
	}
	slog.Info("identity provider operation rejected", "target", "audit", "event", "identity.provider_rejected",
		"operation", operation, "reason", reason, "user_id", id)
}

func (s ProviderStore) OIDCAccount(ctx context.Context, subject providers.Subject) (binding providers.Binding, err error) {
	defer func() { auditProvider("oidc.login", binding.User, err) }()
	if s.OIDCIssuer == "" || subject.Issuer != s.OIDCIssuer {
		return binding, providers.ErrDisabled
	}
	err = s.Pool.QueryRow(ctx, `SELECT l.user_id,l.generation FROM oxi_go.identity_oidc_links l JOIN oxi_go.users u ON u.id=l.user_id
    WHERE l.issuer=$1 AND l.subject=$2 AND u.active AND (NOT u.external OR u.role='user')`, subject.Issuer, subject.ID).Scan(&binding.User, &binding.Generation)
	if errors.Is(err, pgx.ErrNoRows) {
		err = providers.ErrIneligible
	}
	return
}

func (s ProviderStore) StartLink(ctx context.Context, actor contract.Principal) (err error) {
	defer func() { auditProvider("oidc.link_start", actor.UserID, err) }()
	return s.withLinkActor(ctx, actor, func(tx pgx.Tx) error {
		var linked bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.identity_oidc_links WHERE user_id=$1)`, actor.UserID).Scan(&linked); err != nil {
			return err
		}
		if linked {
			return providers.ErrLinked
		}
		return nil
	})
}

func emailForLink(email string) string {
	local, domain, ok := strings.Cut(providers.Mailbox(email), "@")
	if !ok {
		return ""
	}
	local, _, _ = strings.Cut(local, "+")
	return local + "@" + domain
}

func (s ProviderStore) Link(ctx context.Context, actor contract.Principal, subject providers.Subject) (err error) {
	defer func() { auditProvider("oidc.link", actor.UserID, err) }()
	if subject.Issuer != s.OIDCIssuer || subject.ID == "" {
		return providers.ErrInvalid
	}
	return s.withLinkActor(ctx, actor, func(tx pgx.Tx) error {
		var mailbox string
		if err := tx.QueryRow(ctx, `SELECT email FROM oxi_go.users WHERE id=$1`, actor.UserID).Scan(&mailbox); err != nil {
			return err
		}
		if emailForLink(subject.Email) == "" {
			return providers.ErrNoEmail
		}
		if emailForLink(subject.Email) != emailForLink(mailbox) {
			return providers.ErrEmail
		}
		tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.identity_oidc_links(issuer,subject,user_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, subject.Issuer, subject.ID, actor.UserID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			return nil
		}
		var owner contract.UserID
		err = tx.QueryRow(ctx, `SELECT user_id FROM oxi_go.identity_oidc_links WHERE issuer=$1 AND subject=$2`, subject.Issuer, subject.ID).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return providers.ErrLinked
		}
		if err != nil {
			return err
		}
		if owner != actor.UserID {
			return providers.ErrLinkedElsewhere
		}
		return nil
	})
}

func (s ProviderStore) Unlink(ctx context.Context, actor contract.Principal) (err error) {
	defer func() { auditProvider("oidc.unlink", actor.UserID, err) }()
	return s.withLinkActor(ctx, actor, func(tx pgx.Tx) error {
		var linked, alternative bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.identity_oidc_links WHERE user_id=u.id),
   coalesce(octet_length(u.password)=48,false) FROM oxi_go.users u WHERE u.id=$1`, actor.UserID).Scan(&linked, &alternative); err != nil {
			return err
		}
		if !linked {
			return nil
		}
		if !alternative {
			return providers.ErrNoAlternative
		}
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.sessions s SET revoked=true FROM oxi_go.identity_provider_sessions ps
   WHERE ps.session_id=s.id AND ps.kind='oidc' AND s.user_id=$1 AND NOT s.revoked`, actor.UserID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM oxi_go.identity_oidc_links WHERE user_id=$1`, actor.UserID)
		return err
	})
}

func (s ProviderStore) withLinkActor(ctx context.Context, actor contract.Principal, run func(pgx.Tx) error) error {
	if s.OIDCIssuer == "" {
		return providers.ErrDisabled
	}
	if actor.Kind != contract.InternalUser || actor.UserID == "" || actor.SessionID == "" {
		return identity.ErrDenied
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		gate := identityGate{scope: "security:rw", locks: lockPasswordSessions}
		session, err := lockIdentityRows(ctx, tx, actor, gate, "")
		if err != nil {
			return err
		}
		if err = lifecycleFence(ctx, tx); err != nil {
			return err
		}
		u, err := lifecycleAccount(ctx, tx, actor.UserID)
		if err != nil {
			return err
		}
		var now time.Time
		if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		if !u.active || u.external || session.revoked || !now.Before(session.expires) || !now.Before(session.access) {
			return identity.ErrSession
		}
		if !identityScope(session.scopes, gate.scope) || !identityScope(actor.Scopes, gate.scope) {
			return identity.ErrDenied
		}
		if u.pending {
			return identity.ErrPasswordPending
		}
		live, err := s.sourceEnabled(ctx, tx, actor.SessionID, actor.UserID, false)
		if err != nil {
			return err
		}
		if !live {
			return identity.ErrSession
		}
		return run(tx)
	})
}
