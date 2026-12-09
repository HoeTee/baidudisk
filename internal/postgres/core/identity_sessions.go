package core

import (
	"context"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s IdentityStore) ListSessions(ctx context.Context, p contract.Principal, view identity.SessionView, q identity.SessionFilter) (identity.SessionsPage, error) {
	page := identity.SessionsPage{Sessions: []identity.SessionSummary{}, Limit: q.Limit, Offset: q.Offset}
	gate := identityGate{scope: "security:ro"}
	filter := q.User
	switch view {
	case identity.OwnSessions:
		filter = string(p.UserID)
	case identity.AdminSessions:
		gate = identityGate{scope: "admin:ro", admin: true}
	default:
		return page, identity.ErrDenied
	}
	err := s.withIdentity(ctx, p, "sessions.list", gate, "", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT s.id,s.user_id,s.created_at,s.expires_at,s.revoked,
   NOT s.revoked AND s.expires_at>statement_timestamp() AND u.active, s.id=$1
   FROM oxi_go.sessions s JOIN oxi_go.users u ON u.id=s.user_id
   WHERE NOT u.external AND (nullif($2,'') IS NULL OR s.user_id=nullif($2,'')::uuid)
    AND ($3 OR (NOT s.revoked AND s.expires_at>statement_timestamp() AND u.active))
   ORDER BY s.created_at DESC,s.id LIMIT $4 OFFSET $5`, p.SessionID, filter, q.IncludeRevoked, q.Limit, q.Offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row identity.SessionSummary
			if err := rows.Scan(&row.ID, &row.User, &row.Created, &row.Expires, &row.Revoked, &row.Active, &row.Current); err != nil {
				return err
			}
			row.Origin = "password"
			row.Created, row.Expires = row.Created.UTC(), row.Expires.UTC()
			// V1 sessions have no traffic telemetry. Issuance is the only known observation.
			row.LastSeen = row.Created
			page.Sessions = append(page.Sessions, row)
		}
		return rows.Err()
	})
	return page, err
}

func (s IdentityStore) RevokeSession(ctx context.Context, p contract.Principal, view identity.SessionView, target contract.SessionID) error {
	gate := identityGate{scope: "security:rw", locks: lockRevocation}
	switch view {
	case identity.OwnSessions:
	case identity.AdminSessions:
		gate.scope, gate.admin = "admin:rw", true
	default:
		return identity.ErrDenied
	}
	return s.withIdentity(ctx, p, "sessions.revoke", gate, target, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE oxi_go.sessions s SET revoked=true FROM oxi_go.users u
   WHERE s.id=$1 AND s.user_id=u.id AND NOT u.external AND ($3 OR s.user_id=$2) AND NOT s.revoked`,
			target, p.UserID, gate.admin)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var already bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM oxi_go.sessions s JOIN oxi_go.users u ON s.user_id=u.id
				WHERE s.id=$1 AND NOT u.external AND ($3 OR s.user_id=$2) AND s.revoked)`, target, p.UserID, gate.admin).Scan(&already)
			if err == nil && !already {
				return identity.ErrMissing
			}
			return err
		}
		return recordLifecycle(ctx, tx, p.UserID, contract.UserID(target), "session.revoked", "")
	})
}
