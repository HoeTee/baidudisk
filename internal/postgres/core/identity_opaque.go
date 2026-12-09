package core

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/dpop"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/opaque"
	"github.com/jackc/pgx/v5"
)

type OpaqueIdentityStore struct{ Store Store }

var _ opaque.Store = OpaqueIdentityStore{}

func (s OpaqueIdentityStore) Lookup(ctx context.Context, identifier string) (opaque.Envelope, error) {
	lookup := "lower(u.username)=lower($1)"
	if strings.Contains(identifier, "@") {
		lookup = "lower(u.email)=lower($1)"
	}
	var envelope opaque.Envelope
	var memory, iterations, parallelism *uint32
	err := s.Store.Pool.QueryRow(ctx, `SELECT u.id,e.revision,e.record,e.ksf_memory,e.ksf_iterations,e.ksf_parallelism
		FROM oxi_go.users u JOIN oxi_go.opaque_envelopes e ON u.id=e.user_id
		WHERE u.active AND NOT u.external AND NOT u.force_password_change AND `+lookup, identifier).
		Scan(&envelope.User, &envelope.Revision, &envelope.Record, &memory, &iterations, &parallelism)
	if errors.Is(err, pgx.ErrNoRows) {
		return opaque.Envelope{}, nil
	}
	if err != nil {
		return opaque.Envelope{}, err
	}
	if memory != nil && iterations != nil && parallelism != nil {
		envelope.KSF = &opaque.KSF{Memory: *memory, Iterations: *iterations, Parallelism: *parallelism}
	}
	return envelope, nil
}

func (s OpaqueIdentityStore) BeginRegistration(ctx context.Context, p contract.Principal) error {
	const op = "opaque.register_start"
	return (IdentityStore{Store: s.Store}).withIdentity(ctx, p, op, identityGate{scope: "security:rw", locks: lockPasswordSessions}, "", func(tx pgx.Tx) error {
		if err := requireOpaqueLocalPassword(ctx, tx, p); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.opaque_registrations(session_id,user_id,expires_at)
			VALUES ($1,$2,clock_timestamp()+interval '60 seconds')
			ON CONFLICT(session_id) DO UPDATE SET expires_at=excluded.expires_at
			WHERE oxi_go.opaque_registrations.expires_at <= clock_timestamp()`, p.SessionID, p.UserID)
		if err == nil && tag.RowsAffected() == 0 {
			identityAudit(p, op, "", "registration_in_progress")
			return opaque.ErrState
		}
		return err
	})
}

func (s OpaqueIdentityStore) FinishRegistration(ctx context.Context, p contract.Principal, record []byte, ksf opaque.KSF) error {
	const op = "opaque.register_finish"
	var rejected error
	err := (IdentityStore{Store: s.Store}).withIdentity(ctx, p, op, identityGate{scope: "security:rw", locks: lockPasswordSessions}, "", func(tx pgx.Tx) error {
		if err := requireOpaqueLocalPassword(ctx, tx, p); err != nil {
			return err
		}
		var live bool
		err := tx.QueryRow(ctx, `DELETE FROM oxi_go.opaque_registrations
			WHERE session_id=$1 AND user_id=$2 RETURNING expires_at>clock_timestamp()`, p.SessionID, p.UserID).Scan(&live)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !live {
			identityAudit(p, op, "", "registration_unavailable")
			rejected = opaque.ErrState
			return nil
		}
		if err != nil {
			return err
		}
		if record == nil {
			identityAudit(p, op, "", "invalid_registration_record")
			rejected = opaque.ErrInvalid
			return nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO oxi_go.opaque_envelopes(user_id,revision,record,ksf_memory,ksf_iterations,ksf_parallelism)
			VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(user_id) DO UPDATE SET
			revision=excluded.revision,record=excluded.record,
			ksf_memory=excluded.ksf_memory,ksf_iterations=excluded.ksf_iterations,ksf_parallelism=excluded.ksf_parallelism`,
			p.UserID, NewID(), record, ksf.Memory, ksf.Iterations, ksf.Parallelism)
		return err
	})
	if err != nil {
		return err
	}
	return rejected
}

func requireOpaqueLocalPassword(ctx context.Context, tx pgx.Tx, p contract.Principal) error {
	var valid bool
	err := tx.QueryRow(ctx, `SELECT coalesce(octet_length(password)=48,false) FROM oxi_go.users WHERE id=$1`, p.UserID).Scan(&valid)
	if err == nil && !valid {
		return identity.ErrDenied
	}
	return err
}

func (s OpaqueIdentityStore) IssueSession(ctx context.Context, envelope opaque.Envelope, binding *dpop.Thumbprint) (opaque.Session, error) {
	session := Session{Principal: contract.Principal{UserID: envelope.User, SessionID: contract.SessionID(NewID()), Kind: contract.InternalUser}, Refresh: token(), CSRF: token()}
	session.Token = AccessToken(session.Refresh)
	if binding != nil {
		session.DPoPJKT = binding.String()
	}
	err := pgx.BeginFunc(ctx, s.Store.Pool, func(tx pgx.Tx) error {
		if err := lockPasswordIssuance(ctx, tx, envelope.User); err != nil {
			return err
		}
		var role string
		if err := tx.QueryRow(ctx, `SELECT role FROM oxi_go.users WHERE id=$1 AND active AND NOT external AND NOT force_password_change FOR SHARE`, envelope.User).Scan(&role); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return opaque.ErrCredentials
			}
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE oxi_go.opaque_envelopes SET migrated=true WHERE user_id=$1 AND revision=$2 AND record=$3`,
			envelope.User, envelope.Revision, envelope.Record)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return opaque.ErrCredentials
		}
		if err := s.Store.IssueIdentityBrowserSession(ctx, tx, &session, role); err != nil {
			return err
		}
		return bindIdentitySessionDPoP(ctx, tx, session.Principal.SessionID, session.DPoPJKT)
	})
	if err != nil {
		return opaque.Session{}, err
	}
	return opaque.Session{
		Principal: session.Principal,
		Token:     session.Token,
		Refresh:   session.Refresh,
		CSRF:      session.CSRF,
		Expires:   session.Expires,
	}, nil
}

// RequireOpaquePasswordFallback must run inside the password issuance
// transaction after lockPasswordIssuance, just before inserting the session.
func RequireOpaquePasswordFallback(ctx context.Context, tx pgx.Tx, user contract.UserID, mode opaque.Mode) error {
	if mode != opaque.OpaqueOnly {
		return nil
	}
	var migrated bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.opaque_envelopes WHERE user_id=$1 AND migrated)`, user).Scan(&migrated)
	if err == nil && migrated {
		slog.Info("password login rejected", "target", "audit", "event", "auth.login_rejected", "reason", "opaque_only", "user_id", user)
		return ErrCredentials
	}
	return err
}

// IssueIdentityBrowserSession is shared by trusted credential issuers after
// validating the user under their credential lock.
func (s Store) IssueIdentityBrowserSession(ctx context.Context, tx pgx.Tx, session *Session, role string) error {
	p := &session.Principal
	p.Scopes = []string{"files:rw", "account:rw", "security:rw"}
	if s.BrowserIdentity {
		p.Scopes = append(p.Scopes, "sharing:rw")
	}
	if role == "owner" || role == "admin" {
		p.Scopes = append(p.Scopes, "admin:rw")
	}
	access, refresh, csrf := DigestToken(session.Token), DigestToken(session.Refresh), DigestToken(session.CSRF)
	return tx.QueryRow(ctx, `INSERT INTO oxi_go.sessions(id,user_id,token,refresh,csrf,scopes,expires_at,access_expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,clock_timestamp()+make_interval(secs=>$7::int),clock_timestamp()+make_interval(secs=>$8::int))
		RETURNING expires_at`, p.SessionID, p.UserID, access[:], refresh[:], csrf[:], p.Scopes, sessionSeconds, AccessSeconds).Scan(&session.Expires)
}
