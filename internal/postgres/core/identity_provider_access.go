package core

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/jackc/pgx/v5"
)

// BeginExternalOriginal is for a single explicitly exposed original download.
// The caller must continue through CaptureOriginal in this transaction.
func (s ProviderStore) BeginExternalOriginal(ctx context.Context, tx pgx.Tx, p contract.Principal, id contract.FileID) (err error) {
	defer func() { auditProvider("external.original", p.UserID, err) }()
	if p.Kind != contract.ExternalUser {
		return download.ErrForbidden
	}
	session, err := s.lockProviderActor(ctx, tx, p, true, false)
	if errors.Is(err, ErrSession) {
		return download.ErrUnauthenticated
	}
	if err != nil {
		return err
	}
	const scope = providers.ExternalReadScope
	if !identityScope(p.Scopes, scope) || !identityScope(session.scopes, scope) {
		return download.ErrForbidden
	}
	if err = s.RequireIdentityPasswordChanged(ctx, tx, p); errors.Is(err, identity.ErrPasswordPending) {
		return download.ErrPasswordPending
	}
	if err != nil {
		return err
	}
	var direct bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.grants WHERE node_id=$1 AND user_id=$2
  AND (expires_at IS NULL OR expires_at>clock_timestamp()))`, id, p.UserID).Scan(&direct)
	if err != nil {
		return err
	}
	if !direct {
		return download.ErrNotFound
	}
	return nil
}

type ProviderSelf struct {
	identity.SelfUser
	Issuer *string `json:"-"`
}

func (me ProviderSelf) MarshalJSON() ([]byte, error) {
	type user struct {
		identity.PublicUser
		Kind   *string `json:"federation_kind"`
		Issuer *string `json:"federation_issuer"`
	}
	type full struct {
		identity.FullUser
		User user `json:"user"`
	}
	var kind *string
	if me.Issuer != nil {
		name := "oidc"
		kind = &name
	}
	return json.Marshal(struct {
		identity.SelfUser
		Full full `json:"full"`
	}{me.SelfUser, full{me.Full, user{me.Full.User, kind, me.Issuer}}})
}

func (s ProviderStore) ProviderSelf(ctx context.Context, p contract.Principal) (me ProviderSelf, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		session, err := s.lockProviderActor(ctx, tx, p, true, false)
		if err != nil {
			return err
		}
		full := &me.Full
		u := &full.User
		err = tx.QueryRow(ctx, `SELECT u.id,u.username,u.email,u.role,u.external,u.given_name,u.family_name,u.image,
    u.active,q.used,coalesce(nullif(q.quota,$2),0),u.preferred_locale,u.created_at,u.updated_at,u.force_password_change,
    u.ui_preferences,u.notify_on_share,NOT u.external AND u.password IS NOT NULL,l.issuer
   FROM oxi_go.users u JOIN oxi_go.user_quota q ON q.id=u.id
   LEFT JOIN oxi_go.identity_oidc_links l ON l.user_id=u.id WHERE u.id=$1`, p.UserID, teamUnlimited).
			Scan(&u.ID, &u.Username, &u.Email, &u.Role, &u.External, &u.Given, &u.Family, &u.Image, &full.Active, &full.Used, &full.Quota,
				&full.Locale, &full.Created, &full.Updated, &me.PasswordPending, &me.Preferences, &me.Notify, &full.HasPassword, &me.Issuer)
		if err != nil {
			return err
		}
		me.BrowserScopes = session.scopes
		me.CanEditImage = !u.External
		full.Created, full.Updated = full.Created.UTC(), full.Updated.UTC()
		if u.External && !me.PasswordPending && s.Lifecycle != nil {
			lifecycle := s.Lifecycle
			err = lifecycle.requireRegistration(ctx, tx, u.Email)
			me.Upgradable = err == nil
			var rejection *identity.LifecycleError
			if err != nil && !errors.As(err, &rejection) {
				return err
			}
		}
		return nil
	})
	return
}

// UpgradeExternal uses the existing account transition under the explicit
// external upgrade scope and the configured deployment policy.
func (s ProviderStore) UpgradeExternal(ctx context.Context, p contract.Principal, password string) (me identity.LifecycleSelfUser, err error) {
	cmd := identity.LifecycleCommand{Action: identity.UpgradeAccount, Target: p.UserID, Password: password}
	defer func() { auditLifecycle(p, p.UserID, cmd.Action, err) }()
	if p.Kind != contract.ExternalUser {
		return me, identity.ErrDenied
	}
	lifecycle := s.Lifecycle
	if lifecycle == nil {
		return me, providers.ErrDisabled
	}
	withUpgrade := func(run func(pgx.Tx, lifecycleUser) error) error {
		return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			gate := identityGate{scope: providers.ExternalUpgradeScope, locks: lockPasswordSessions}
			session, err := lockIdentityRows(ctx, tx, p, gate, "")
			if err != nil {
				return err
			}
			if err = lifecycleFence(ctx, tx); err != nil {
				return err
			}
			if err = s.checkProviderActor(ctx, tx, p, session, true); err != nil {
				return err
			}
			if !identityScope(p.Scopes, gate.scope) || !identityScope(session.scopes, gate.scope) {
				return identity.ErrDenied
			}
			actor, err := lifecycleAccount(ctx, tx, p.UserID)
			if err != nil {
				return err
			}
			if actor.pending {
				return identity.ErrPasswordPending
			}
			if err = lifecycle.canSelfUpgrade(ctx, tx, actor, password); err != nil {
				return err
			}
			return run(tx, actor)
		})
	}
	if err = withUpgrade(func(pgx.Tx, lifecycleUser) error { return nil }); err != nil {
		return me, err
	}
	encoded, err := lifecycleHash(password)
	if err != nil {
		return me, err
	}
	err = withUpgrade(func(tx pgx.Tx, target lifecycleUser) error {
		var err error
		me, err = lifecycle.upgradeLocalAccount(ctx, tx, p.UserID, cmd, target, encoded)
		return err
	})
	if err != nil {
		return identity.LifecycleSelfUser{}, err
	}
	return me, nil
}

func (s ProviderStore) AdminSettingsAccess(ctx context.Context, p contract.Principal, write bool) error {
	scope := "admin:ro"
	if write {
		scope = "admin:rw"
	}
	return (IdentityStore{Store: s.Store}).withIdentity(ctx, p, "identity_provider.settings", identityGate{scope: scope, admin: true}, "", func(tx pgx.Tx) error {
		live, err := s.sourceEnabled(ctx, tx, p.SessionID, p.UserID, false)
		if err != nil {
			return err
		}
		if !live {
			return identity.ErrSession
		}
		return nil
	})
}

func (s ProviderStore) WriteAdminSettings(ctx context.Context, tx pgx.Tx, actor contract.Principal) error {
	_, err := s.teamGate(ctx, tx, actor, teamPolicy{admin: true, write: true})
	switch {
	case errors.Is(err, ErrSession):
		return identity.ErrSession
	case errors.Is(err, ErrScope):
		return identity.ErrDenied
	}
	return err
}
