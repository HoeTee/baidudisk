package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/opaque"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/argon2"
)

type Store struct {
	Pool                *pgxpool.Pool
	BrowserIdentity     bool
	FolderInvalidations bool
	LibraryMarks        bool
	PublicSharing       bool
	Providers           func() ProviderStore
	// OpaqueMode gates the legacy password fallback for opaque_only deployments.
	OpaqueMode opaque.Mode
	// DPoPEnabled projects the session binding from oxi_go.sessions.dpop_jkt.
	DPoPEnabled bool
}

var (
	ErrCredentials = errors.New("invalid credentials")
	ErrInitialized = errors.New("already initialized")
	ErrSession     = errors.New("live session required")
	ErrScope       = errors.New("internal file scope required")
)

const sessionSeconds = 86400
const AccessSeconds = 900
const quotaBytes int64 = 1 << 40

var browserScopes = []string{"files:rw"}

type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	External bool   `json:"is_external"`
}

type Session struct {
	Principal            contract.Principal
	Token, Refresh, CSRF string
	Expires              time.Time
	// DPoPJKT binds the issued session to one browser key, inside the same
	// transaction that inserts the row. Empty leaves the session unbound.
	DPoPJKT string
}

func NewID() string { return download.NewID() }

func HashPassword(password string, salt []byte) []byte {
	if salt == nil {
		salt = make([]byte, 16)
		rand.Read(salt)
	}
	return append(append([]byte(nil), salt...), argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, 32)...)
}

func (s Store) Initialized(ctx context.Context) (bool, error) {
	var initialized bool
	err := s.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT FROM oxi_go.users WHERE role='owner')").Scan(&initialized)
	return initialized, err
}

func (s Store) Setup(ctx context.Context, username, email string, password []byte) (User, error) {
	user := User{ID: NewID(), Username: username, Email: email, Role: "owner"}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var fence, initialized bool
		if err := tx.QueryRow(ctx, "SELECT singleton FROM oxi_go.policy_fence FOR UPDATE").Scan(&fence); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM oxi_go.users)").Scan(&initialized); err != nil {
			return err
		}
		if initialized {
			return ErrInitialized
		}
		drive, root := NewID(), NewID()
		for _, operation := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO oxi_go.users(id,username,email,password,role) VALUES ($1,$2,$3,$4,'owner')`, []any{user.ID, username, email, password}},
			{`INSERT INTO oxi_go.drives(id,root_id,name,kind,default_for) VALUES ($1,$2,'Personal','personal',$3)`, []any{drive, root, user.ID}},
			{`INSERT INTO oxi_go.nodes(id,drive_id,kind,name,owner_id) VALUES ($1,$2,'folder','Personal',$3)`, []any{root, drive, user.ID}},
			{`INSERT INTO oxi_go.grants(id,node_id,user_id,level) VALUES ($1,$2,$3,3)`, []any{NewID(), root, user.ID}},
			{`INSERT INTO oxi_go.user_quota(id) VALUES ($1)`, []any{user.ID}},
			{`INSERT INTO oxi_go.drive_quota(id) VALUES ($1)`, []any{drive}},
		} {
			if _, err := tx.Exec(ctx, operation.sql, operation.args...); err != nil {
				return err
			}
		}
		return nil
	})
	return user, err
}

func token() string                   { b := make([]byte, 32); rand.Read(b); return hex.EncodeToString(b) }
func DigestToken(raw string) [32]byte { return sha256.Sum256([]byte(raw)) }
func AccessToken(refresh string) string {
	digest := DigestToken("oxicloud-access-v1:" + refresh)
	return hex.EncodeToString(digest[:])
}

func (s Store) Login(ctx context.Context, identifier, password string) (Session, error) {
	return s.LoginWithThumbprint(ctx, identifier, password, "")
}

// LoginWithThumbprint verifies the password and, when jkt is non-empty, binds
// the new browser session to that key in the same issuance transaction.
func (s Store) LoginWithThumbprint(ctx context.Context, identifier, password, jkt string) (Session, error) {
	var user string
	var encoded []byte
	var external, active bool
	lookup := "lower(username)=lower($1)"
	if strings.Contains(identifier, "@") {
		lookup = "lower(email)=lower($1)"
	}
	err := s.Pool.QueryRow(ctx, `SELECT id,password,external,active FROM oxi_go.users WHERE `+lookup, identifier).Scan(&user, &encoded, &external, &active)
	missing := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !missing {
		return Session{}, err
	}
	if missing {
		encoded = make([]byte, 48)
	}
	if !VerifyIdentityPassword(password, encoded) || missing || external || !active {
		return Session{}, ErrCredentials
	}
	session := Session{Principal: contract.Principal{UserID: contract.UserID(user), SessionID: contract.SessionID(NewID()), Kind: contract.InternalUser, Scopes: browserScopes}, Refresh: token(), CSRF: token(), DPoPJKT: jkt}
	session.Token = AccessToken(session.Refresh)
	if s.BrowserIdentity {
		return s.IssueIdentityPasswordSession(ctx, session, encoded)
	}
	hashed, refresh, csrf := DigestToken(session.Token), DigestToken(session.Refresh), DigestToken(session.CSRF)
	err = s.Pool.QueryRow(ctx, `INSERT INTO oxi_go.sessions(id,user_id,token,refresh,csrf,scopes,expires_at,access_expires_at)
  VALUES ($1,$2,$3,$4,$5,$6,clock_timestamp()+make_interval(secs=>$7::int),clock_timestamp()+make_interval(secs=>$8::int))
  RETURNING expires_at`, session.Principal.SessionID, user, hashed[:], refresh[:], csrf[:], browserScopes, sessionSeconds, AccessSeconds).Scan(&session.Expires)
	return session, err
}

func (s Store) Resolve(ctx context.Context, raw string, refresh bool) (contract.Principal, []byte, error) {
	if s.Providers != nil {
		return s.Providers().Resolve(ctx, raw, refresh)
	}
	var p contract.Principal
	var csrf []byte
	digest := DigestToken(raw)
	err := s.Pool.QueryRow(ctx, `SELECT s.user_id,s.id,s.scopes,s.csrf
  FROM oxi_go.sessions s JOIN oxi_go.users u ON u.id=s.user_id
  WHERE (($2 AND s.refresh=$1) OR (NOT $2 AND s.token=$1 AND s.access_expires_at>clock_timestamp()))
    AND NOT s.revoked AND s.expires_at>clock_timestamp() AND u.active AND NOT u.external`, digest[:], refresh).Scan(&p.UserID, &p.SessionID, &p.Scopes, &csrf)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil, ErrSession
	}
	p.Kind = contract.InternalUser
	return p, csrf, err
}

func (s Store) Renew(ctx context.Context, p contract.Principal, logout bool) (time.Time, error) {
	if s.Providers != nil {
		return s.Providers().Renew(ctx, p, logout)
	}
	var expires time.Time
	err := s.Pool.QueryRow(ctx, `UPDATE oxi_go.sessions SET revoked=$3,
   access_expires_at=CASE WHEN $3 THEN access_expires_at ELSE least(expires_at,clock_timestamp()+make_interval(secs=>$4::int)) END
   WHERE id=$1 AND user_id=$2 AND NOT revoked AND expires_at>clock_timestamp()
     AND EXISTS(SELECT FROM oxi_go.users WHERE id=$2 AND active AND NOT external)
   RETURNING access_expires_at`, p.SessionID, p.UserID, logout, AccessSeconds).Scan(&expires)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrSession
	}
	return expires, err
}

func (s Store) lockIdentity(ctx context.Context, tx pgx.Tx, p contract.Principal, write bool) (time.Time, error) {
	var expires time.Time
	var scopes []string
	err := tx.QueryRow(ctx, `SELECT CASE WHEN $3 THEN least(expires_at,access_expires_at) ELSE expires_at END,scopes
	  FROM oxi_go.sessions WHERE id=$1 AND user_id=$2 AND NOT revoked AND expires_at>clock_timestamp() FOR SHARE`,
		p.SessionID, p.UserID, s.BrowserIdentity).Scan(&expires, &scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return expires, ErrSession
	}
	if err != nil {
		return expires, err
	}
	var fence, internal bool
	if err = tx.QueryRow(ctx, `SELECT singleton FROM oxi_go.policy_fence FOR SHARE`).Scan(&fence); err != nil {
		return expires, err
	}
	if err = tx.QueryRow(ctx, `SELECT active AND NOT external FROM oxi_go.users WHERE id=$1`, p.UserID).Scan(&internal); err != nil {
		return expires, err
	}
	if !internal || p.Kind != contract.InternalUser {
		return expires, ErrScope
	}
	if s.BrowserIdentity {
		if err := s.requireLiveSource(ctx, tx, p); err != nil {
			return expires, err
		}
		if err := s.RequireIdentityPasswordChanged(ctx, tx, p); err != nil {
			return expires, err
		}
	}
	for _, scope := range scopes {
		if scope == "files:rw" || !write && scope == "files:ro" {
			return expires, nil
		}
	}
	return expires, ErrScope
}

func (s Store) LockLiveSession(ctx context.Context, tx pgx.Tx, p contract.Principal) (time.Time, error) {
	expires, err := s.lockIdentity(ctx, tx, p, true)
	switch err {
	case ErrSession:
		return expires, upload.ErrUnauthenticated
	case ErrScope:
		return expires, upload.ErrForbidden
	case identity.ErrPasswordPending:
		return expires, upload.ErrPasswordPending
	}
	return expires, err
}

func (s Store) BeginRead(ctx context.Context, tx pgx.Tx, p contract.Principal) error {
	expires, err := s.lockIdentity(ctx, tx, p, false)
	switch err {
	case ErrSession:
		return download.ErrUnauthenticated
	case ErrScope:
		return download.ErrForbidden
	case identity.ErrPasswordPending:
		return download.ErrPasswordPending
	}
	if err != nil {
		return err
	}
	var live bool
	if err = tx.QueryRow(ctx, `SELECT $1::timestamptz>clock_timestamp()`, expires).Scan(&live); err == nil && !live {
		return download.ErrUnauthenticated
	}
	return err
}

func (s Store) Self(ctx context.Context, p contract.Principal) (map[string]any, error) {
	var user identity.PublicUser
	var used, quota int64
	err := s.Pool.QueryRow(ctx, `SELECT u.id,u.username,u.email,u.role,u.external,q.used,q.quota
   FROM oxi_go.users u JOIN oxi_go.user_quota q ON q.id=u.id WHERE u.id=$1`, p.UserID).Scan(&user.ID, &user.Username, &user.Email, &user.Role, &user.External, &used, &quota)
	return map[string]any{
		"full":          map[string]any{"user": user, "active": true, "has_password": true, "storage_used_bytes": used, "storage_quota_bytes": quota},
		"is_dpop_bound": false, "is_upgradable": false, "force_password_change": false, "ui_preferences": map[string]any{},
		"can_edit_image": false, "notify_on_share": false,
	}, err
}

func (s Store) requireLiveSource(ctx context.Context, db identityReader, p contract.Principal) error {
	if s.Providers == nil {
		return nil
	}
	live, err := s.Providers().sourceEnabled(ctx, db, p.SessionID, p.UserID, p.Kind == contract.ExternalUser)
	if err == nil && !live {
		return ErrSession
	}
	return err
}
