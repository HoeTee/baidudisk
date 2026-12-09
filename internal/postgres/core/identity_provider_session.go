package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/jackc/pgx/v5"
)

const liveProviderSource = `(
 (ps.kind='oidc' AND ps.issuer=$3 AND (%s) AND EXISTS (
  SELECT FROM oxi_go.identity_oidc_links l WHERE l.issuer=ps.issuer AND l.subject=ps.subject AND l.user_id=u.id))
 OR (ps.kind='mail' AND $4 AND EXISTS (
  SELECT FROM oxi_go.identity_mail_eligibility m WHERE m.user_id=u.id AND m.mailbox=ps.mailbox AND m.mailbox=lower(u.email)))
 )`

func (s ProviderStore) oidcPolicySQL() string {
	if s.PersistedPolicy {
		return "EXISTS (SELECT FROM oxi_go.browser_oidc_settings WHERE singleton AND enabled AND issuer=$3)"
	}
	return "true"
}

func (s ProviderStore) sourceEnabled(ctx context.Context, db identityReader, session contract.SessionID, user contract.UserID, external bool) (allowed bool, err error) {
	err = db.QueryRow(ctx, `SELECT coalesce(`+fmt.Sprintf(liveProviderSource, s.oidcPolicySQL())+`,false) OR (ps.session_id IS NULL AND NOT $5)
   FROM oxi_go.users u LEFT JOIN oxi_go.identity_provider_sessions ps ON ps.session_id=$1 WHERE u.id=$2`,
		session, user, s.OIDCIssuer, s.MailEnabled, external).Scan(&allowed)
	return
}

func lockProviderIssuer(ctx context.Context, tx pgx.Tx, issuer string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('oxi_go:provider-issuer:' || $1,0))`, issuer)
	return err
}

// Redeem creates exactly one session and consumes its exchange or mail proof
// in the same transaction. A mismatched browser cannot consume the proof.
func (s ProviderStore) Redeem(ctx context.Context, kind providers.FlowKind, key, browser providers.Key, confirmed bool, current contract.UserID) (session Session, err error) {
	if kind != providers.MailFlow && kind != providers.ExchangeFlow {
		return Session{}, providers.ErrInvalid
	}
	if !s.flowEnabled(kind) {
		return Session{}, providers.ErrDisabled
	}
	hint, err := readFlow(ctx, s.Pool, kind, key)
	if err != nil {
		auditProvider(string(kind), "", err)
		return Session{}, err
	}
	defer func() { auditProvider(string(kind), hint.User, err) }()
	var refusal error
	deny := func(reason error) error { refusal = reason; return nil }
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if kind == providers.ExchangeFlow {
			if err := lockProviderIssuer(ctx, tx, s.OIDCIssuer); err != nil {
				return err
			}
		}
		if err := lockPasswordIssuance(ctx, tx, hint.User); err != nil {
			return err
		}
		if err := lifecycleFence(ctx, tx); err != nil {
			return err
		}
		if kind == providers.MailFlow && !confirmed {
			var matches bool
			err := tx.QueryRow(ctx, `SELECT browser=$2 FROM oxi_go.identity_browser_flows
     WHERE kind='mail' AND digest=$1 AND expires_at>clock_timestamp()`, key[:], browser[:]).Scan(&matches)
			if errors.Is(err, pgx.ErrNoRows) {
				return providers.ErrFlow
			}
			if err != nil {
				return err
			}
			if !matches {
				return providers.ErrConfirm
			}
		}
		flow, err := takeFlow(ctx, tx, kind, key, browser, confirmed)
		if err != nil {
			return err
		}
		if current != "" && current != flow.User {
			return deny(identity.ErrDenied)
		}
		var external, active, pending bool
		var role string
		err = tx.QueryRow(ctx, `SELECT external,active,force_password_change,role FROM oxi_go.users WHERE id=$1`, flow.User).
			Scan(&external, &active, &pending, &role)
		if errors.Is(err, pgx.ErrNoRows) {
			return deny(providers.ErrIneligible)
		}
		if err != nil {
			return err
		}
		if !active || external && role != "user" {
			return deny(providers.ErrIneligible)
		}
		// The local credential remains the only way to recover a pending reset.
		if pending {
			return deny(identity.ErrPasswordPending)
		}
		var eligible bool
		if kind == providers.ExchangeFlow {
			if s.PersistedPolicy {
				var live bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.browser_oidc_settings WHERE singleton AND enabled AND issuer=$1)`, s.OIDCIssuer).Scan(&live); err != nil {
					return err
				}
				if !live {
					return deny(providers.ErrIneligible)
				}
			}
			err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.identity_oidc_links WHERE issuer=$1 AND subject=$2 AND user_id=$3 AND generation=$6)
     AND NOT EXISTS(SELECT FROM oxi_go.identity_provider_logout WHERE issuer=$1 AND expires_at>clock_timestamp()
       AND issued_at >= $4 AND (subject='' OR subject=$2) AND (sid='' OR sid=$5))`,
				s.OIDCIssuer, flow.Subject.ID, flow.User, flow.Subject.IssuedAt, flow.Subject.SID, flow.BindingGeneration).Scan(&eligible)
			if flow.Subject.Issuer != s.OIDCIssuer {
				return deny(providers.ErrIneligible)
			}
		} else {
			eligible, err = mailEligible(ctx, tx, flow.User, flow.Mailbox)
		}
		if err != nil {
			return err
		}
		if !eligible {
			return deny(providers.ErrIneligible)
		}
		if kind == providers.MailFlow {
			if _, err = tx.Exec(ctx, `UPDATE oxi_go.users SET email_verified_at=clock_timestamp() WHERE id=$1 AND email_verified_at IS NULL`, flow.User); err != nil {
				return err
			}
		}
		session, err = issueProviderSession(ctx, tx, flow, external, role)
		return err
	})
	if err != nil {
		return Session{}, err
	}
	return session, refusal
}

func issueProviderSession(ctx context.Context, tx pgx.Tx, flow providers.Flow, external bool, role string) (Session, error) {
	p := contract.Principal{UserID: flow.User, SessionID: contract.SessionID(NewID()), Kind: contract.InternalUser,
		Scopes: []string{"files:rw", "account:rw", "security:rw", "sharing:rw"}}
	if external {
		p.Kind = contract.ExternalUser
		p.Scopes = []string{providers.ExternalReadScope, providers.ExternalUpgradeScope}
	} else if role == "owner" || role == "admin" {
		// Authority for internal users comes only from the live local role.
		p.Scopes = append(p.Scopes, "admin:rw")
	}
	session := Session{Principal: p, Refresh: token(), CSRF: token()}
	session.Token = AccessToken(session.Refresh)
	hashed, refresh, csrf := DigestToken(session.Token), DigestToken(session.Refresh), DigestToken(session.CSRF)
	err := tx.QueryRow(ctx, `INSERT INTO oxi_go.sessions(id,user_id,token,refresh,csrf,scopes,expires_at,access_expires_at)
   VALUES ($1,$2,$3,$4,$5,$6,clock_timestamp()+make_interval(secs=>$7),clock_timestamp()+make_interval(secs=>$8))
   RETURNING expires_at`, p.SessionID, p.UserID, hashed[:], refresh[:], csrf[:], p.Scopes, sessionSeconds, AccessSeconds).Scan(&session.Expires)
	if err != nil {
		return Session{}, err
	}
	source := "oidc"
	var issuedAt *time.Time
	if flow.Kind == providers.ExchangeFlow {
		issuedAt = &flow.Subject.IssuedAt
	}
	if flow.Kind == providers.MailFlow {
		source = "mail"
	}
	_, err = tx.Exec(ctx, `INSERT INTO oxi_go.identity_provider_sessions(session_id,kind,issuer,subject,sid,mailbox,issued_at)
   VALUES($1,$2,$3,$4,$5,$6,$7)`, p.SessionID, source, flow.Subject.Issuer, flow.Subject.ID, flow.Subject.SID, flow.Mailbox, issuedAt)
	return session, err
}

func (s ProviderStore) Resolve(ctx context.Context, raw string, refresh bool) (p contract.Principal, csrf []byte, err error) {
	digest, ok := providers.TokenKey(raw)
	if !ok {
		return p, nil, ErrSession
	}
	var external bool
	err = s.Pool.QueryRow(ctx, `SELECT s.user_id,s.id,s.scopes,s.csrf,u.external
  FROM oxi_go.sessions s JOIN oxi_go.users u ON u.id=s.user_id
  LEFT JOIN oxi_go.identity_provider_sessions ps ON ps.session_id=s.id
  WHERE (($2 AND s.refresh=$1) OR (NOT $2 AND s.token=$1 AND s.access_expires_at>clock_timestamp()))
   AND NOT s.revoked AND s.expires_at>clock_timestamp() AND u.active
   AND (NOT u.external OR u.role='user')
   AND ((ps.session_id IS NULL AND NOT u.external) OR `+fmt.Sprintf(liveProviderSource, s.oidcPolicySQL())+`)`,
		digest[:], refresh, s.OIDCIssuer, s.MailEnabled).Scan(&p.UserID, &p.SessionID, &p.Scopes, &csrf, &external)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrSession
	}
	if err != nil {
		return contract.Principal{}, nil, err
	}
	p.Kind = contract.InternalUser
	if external {
		p.Kind = contract.ExternalUser
	}
	return
}

func (s ProviderStore) Renew(ctx context.Context, p contract.Principal, logout bool) (expires time.Time, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockPasswordIssuance(ctx, tx, p.UserID); err != nil {
			return err
		}
		_, err := s.lockProviderActor(ctx, tx, p, false, true)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `UPDATE oxi_go.sessions SET revoked=$2,
   access_expires_at=CASE WHEN $2 THEN access_expires_at ELSE least(expires_at,clock_timestamp()+make_interval(secs=>$3)) END
   WHERE id=$1 RETURNING access_expires_at`, p.SessionID, logout, AccessSeconds).Scan(&expires)
	})
	return
}

func (s ProviderStore) lockProviderActor(ctx context.Context, tx pgx.Tx, p contract.Principal, requireAccess, write bool) (identityRow, error) {
	lock := " FOR SHARE"
	if write {
		lock = " FOR UPDATE"
	}
	row, err := scanIdentityRows(ctx, tx, p, `SELECT id,user_id,expires_at,access_expires_at,revoked,scopes
  FROM oxi_go.sessions WHERE id=$2 AND user_id=$1`+lock, p.UserID, p.SessionID)
	if errors.Is(err, identity.ErrSession) {
		return row, ErrSession
	}
	if err != nil {
		return row, err
	}
	var fence bool
	if err = tx.QueryRow(ctx, `SELECT singleton FROM oxi_go.policy_fence FOR SHARE`).Scan(&fence); err != nil {
		return row, err
	}
	if err = s.checkProviderActor(ctx, tx, p, row, requireAccess); err != nil {
		return row, err
	}
	return row, nil
}

func (s ProviderStore) checkProviderActor(ctx context.Context, tx pgx.Tx, p contract.Principal, row identityRow, requireAccess bool) error {
	var external, active bool
	var role string
	var now time.Time
	err := tx.QueryRow(ctx, `SELECT external,active,role,clock_timestamp() FROM oxi_go.users WHERE id=$1`, p.UserID).Scan(&external, &active, &role, &now)
	if err != nil {
		return err
	}
	expected := contract.InternalUser
	if external {
		expected = contract.ExternalUser
	}
	if !active || external && role != "user" || p.Kind != expected || row.revoked || !now.Before(row.expires) ||
		requireAccess && !now.Before(row.access) {
		return ErrSession
	}
	live, err := s.sourceEnabled(ctx, tx, p.SessionID, p.UserID, external)
	if err != nil {
		return err
	}
	if !live {
		return ErrSession
	}
	return nil
}
