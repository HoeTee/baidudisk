package core

import (
	"context"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/jackc/pgx/v5"
)

// ProvisionMailInvite creates an explicitly invited external account and
// its mailbox eligibility together. A pre-existing address is a conflict.
func (s ProviderStore) ProvisionMailInvite(ctx context.Context, actor contract.Principal, email string) (result identity.LifecycleFullUser, err error) {
	if !s.MailEnabled || s.Lifecycle == nil {
		return result, providers.ErrDisabled
	}
	cmd := identity.LifecycleCommand{Action: identity.CreateAccount}
	defer func() { auditLifecycle(actor, "", cmd.Action, err) }()
	input := identity.CreateAccountInput{Email: providers.Mailbox(email), Role: identity.RoleUser, External: true}
	if err = normalizeAccount(&input, false); err != nil {
		return result, err
	}
	err = s.Lifecycle.lifecycleTx(ctx, actor, cmd, func(tx pgx.Tx, _, _ lifecycleUser) error {
		live, err := s.sourceEnabled(ctx, tx, actor.SessionID, actor.UserID, false)
		if err != nil {
			return err
		}
		if !live {
			return identity.ErrSession
		}
		result, err = provisionAccount(ctx, tx, actor.UserID, cmd.Action, input, nil, 0)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE oxi_go.users SET email_verified_at=NULL WHERE id=$1`, result.User.ID); err != nil {
			return err
		}
		result.EmailVerifiedAt = nil
		_, err = tx.Exec(ctx, `INSERT INTO oxi_go.identity_mail_eligibility(user_id,mailbox) VALUES($1,$2)`, result.User.ID, input.Email)
		return err
	})
	if err != nil {
		return identity.LifecycleFullUser{}, err
	}
	return
}

// SetMailEligibility records an operator's decision on an existing account.
// Disabling remains available while the mail transport is off.
func (s ProviderStore) SetMailEligibility(ctx context.Context, actor contract.Principal, user contract.UserID, enabled bool) (err error) {
	if s.Lifecycle == nil || enabled && !s.MailEnabled {
		return providers.ErrDisabled
	}
	if user == "" {
		return identity.ErrInvalid
	}
	action := identity.LifecycleAction("account.mail_eligibility")
	// The lifecycle transaction uses this existing shape to lock target
	// credentials and all live sessions and to enforce the actor's rank.
	cmd := identity.LifecycleCommand{Action: identity.SetAccountActive, Target: user}
	defer func() { auditLifecycle(actor, user, action, err) }()
	return s.Lifecycle.lifecycleTx(ctx, actor, cmd, func(tx pgx.Tx, _, target lifecycleUser) error {
		live, err := s.sourceEnabled(ctx, tx, actor.SessionID, actor.UserID, false)
		if err != nil {
			return err
		}
		if !live {
			return identity.ErrSession
		}
		if enabled {
			mailbox := providers.Mailbox(target.email)
			if mailbox == "" || !target.active || target.external && target.role != identity.RoleUser {
				return providers.ErrIneligible
			}
			tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.identity_mail_eligibility(user_id,mailbox) VALUES($1,$2)
    ON CONFLICT(user_id) DO UPDATE SET mailbox=excluded.mailbox WHERE identity_mail_eligibility.mailbox<>excluded.mailbox`, user, mailbox)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			if err = clearMailboxSessions(ctx, tx, user); err != nil {
				return err
			}
			return recordLifecycle(ctx, tx, actor.UserID, user, action, "enabled")
		}
		tag, err := tx.Exec(ctx, `DELETE FROM oxi_go.identity_mail_eligibility WHERE user_id=$1`, user)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if err = clearMailboxSessions(ctx, tx, user); err != nil {
			return err
		}
		return recordLifecycle(ctx, tx, actor.UserID, user, action, "disabled")
	})
}

func clearMailboxSessions(ctx context.Context, tx pgx.Tx, user contract.UserID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM oxi_go.identity_browser_flows WHERE kind='mail' AND payload->>'User'=$1::uuid::text`, user); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE oxi_go.sessions s SET revoked=true FROM oxi_go.identity_provider_sessions ps
   WHERE ps.session_id=s.id AND ps.kind='mail' AND s.user_id=$1 AND NOT s.revoked`, user)
	return err
}
