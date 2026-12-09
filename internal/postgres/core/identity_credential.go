package core

import (
	"context"
	"crypto/subtle"
	"errors"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/jackc/pgx/v5"
)

// VerifyIdentityPassword keeps malformed credential data away from Argon2's
// salt slicing and runs the same work for an absent or malformed credential.
func VerifyIdentityPassword(password string, encoded []byte) bool {
	valid := len(encoded) == 48
	if !valid {
		encoded = make([]byte, 48)
	}
	matches := subtle.ConstantTimeCompare(HashPassword(password, encoded[:16]), encoded) == 1
	return valid && matches
}

func lockPasswordIssuance(ctx context.Context, tx pgx.Tx, user contract.UserID) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('oxi_go:password:' || $1::uuid::text, 0))`, user)
	return err
}

// bindIdentitySessionDPoP attaches the browser thumbprint inside the same
// issuance transaction that inserted the session. Empty leaves it unbound.
func bindIdentitySessionDPoP(ctx context.Context, tx pgx.Tx, sessionID contract.SessionID, jkt string) error {
	if jkt == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE oxi_go.sessions SET dpop_jkt=$2 WHERE id=$1`, sessionID, jkt)
	return err
}

// IssueIdentityPasswordSession persists a session only while its verified local
// credential is still current. Call it after Argon2 verification and replacing
// the V1 session INSERT, with no transaction locks already held.
func (s Store) IssueIdentityPasswordSession(ctx context.Context, session Session, verified []byte) (Session, error) {
	p := &session.Principal
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockPasswordIssuance(ctx, tx, p.UserID); err != nil {
			return err
		}
		if err := RequireOpaquePasswordFallback(ctx, tx, p.UserID, s.OpaqueMode); err != nil {
			return err
		}
		if len(verified) != 48 || p.Kind != contract.InternalUser {
			return ErrCredentials
		}
		var role string
		if err := tx.QueryRow(ctx, `SELECT role FROM oxi_go.users WHERE id=$1 AND password=$2 AND active AND NOT external FOR SHARE`, p.UserID, verified).Scan(&role); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrCredentials
			}
			return err
		}
		p.Scopes = []string{"files:rw", "account:rw", "security:rw"}
		if s.BrowserIdentity {
			p.Scopes = append(p.Scopes, "sharing:rw")
		}
		if role == "owner" || role == "admin" {
			p.Scopes = append(p.Scopes, "admin:rw")
		}
		access, refresh, csrf := DigestToken(session.Token), DigestToken(session.Refresh), DigestToken(session.CSRF)
		if err := tx.QueryRow(ctx, `INSERT INTO oxi_go.sessions(id,user_id,token,refresh,csrf,scopes,expires_at,access_expires_at)
    VALUES ($1,$2,$3,$4,$5,$6,clock_timestamp()+make_interval(secs=>$7::int),clock_timestamp()+make_interval(secs=>$8::int))
    RETURNING expires_at`, p.SessionID, p.UserID, access[:], refresh[:], csrf[:], p.Scopes, sessionSeconds, AccessSeconds).Scan(&session.Expires); err != nil {
			return err
		}
		// Bind inside the issuance transaction. The column is part of the
		// identity-auth schema version, so this path only runs when DPoP is on.
		return bindIdentitySessionDPoP(ctx, tx, p.SessionID, session.DPoPJKT)
	})
	if err != nil {
		return Session{}, err
	}
	return session, nil
}

var identityPasswordWorkers = make(chan struct{}, 2)

func (s IdentityStore) ChangePassword(ctx context.Context, p contract.Principal, current, next string) error {
	const operation = "password.change"
	if len(current) == 0 || len(current) > 1024 || len(next) < 8 || len(next) > 1024 {
		return identity.ErrInvalid
	}
	var verified []byte
	gate := identityGate{scope: "security:rw", allowPending: true}
	// Argon2 runs outside the transaction. The write checks the exact hash read
	// here together with the acting session before publishing the new credential.
	err := s.withIdentity(ctx, p, operation, gate, "", func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT password FROM oxi_go.users WHERE id=$1`, p.UserID).Scan(&verified)
	})
	if err != nil {
		return err
	}
	select {
	case identityPasswordWorkers <- struct{}{}:
		defer func() { <-identityPasswordWorkers }()
	default:
		return identity.ErrBusy
	}
	if !VerifyIdentityPassword(current, verified) {
		identityAudit(p, operation, "", "wrong_current_password")
		return identity.ErrCurrentPassword
	}
	if subtle.ConstantTimeCompare([]byte(current), []byte(next)) == 1 {
		identityAudit(p, operation, "", "password_unchanged")
		return identity.ErrPasswordUnchanged
	}
	encoded := HashPassword(next, nil)
	gate.locks = lockPasswordSessions
	return s.withIdentity(ctx, p, operation, gate, "", func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE oxi_go.users SET password=$2,force_password_change=false,updated_at=clock_timestamp()
    WHERE id=$1 AND password=$3`, p.UserID, encoded, verified)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return identity.ErrCurrentPassword
		}
		_, err = tx.Exec(ctx, `UPDATE oxi_go.sessions SET revoked=true WHERE user_id=$1 AND id<>$2 AND NOT revoked`, p.UserID, p.SessionID)
		return err
	})
}
