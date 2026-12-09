package core

import (
	"context"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func (s ProviderStore) LogoutOIDC(ctx context.Context, event providers.Logout) error {
	if s.OIDCIssuer == "" || event.Issuer != s.OIDCIssuer {
		return providers.ErrDisabled
	}
	// Serialize issuance and logout for the configured issuer, then take the
	// same account and session locks as credential reset.
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockProviderIssuer(ctx, tx, event.Issuer); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM oxi_go.identity_provider_logout WHERE expires_at<=clock_timestamp()`); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM oxi_go.identity_provider_logout WHERE issuer=$1`, event.Issuer).Scan(&count); err != nil {
			return err
		}
		if count >= providerFlowLimit {
			return providers.ErrBusy
		}
		tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.identity_provider_logout(issuer,jti,subject,sid,issued_at,expires_at)
    VALUES($1,$2,$3,$4,$5,clock_timestamp()+make_interval(secs=>$6)) ON CONFLICT DO NOTHING`,
			event.Issuer, event.ID, event.Subject, event.SID, event.IssuedAt, (providers.LogoutLifetime + providers.AuthorizeLifetime + providers.ExchangeLifetime).Seconds())
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		const match = `ps.kind='oidc' AND ps.issuer=$1 AND ($2='' OR ps.subject=$2) AND ($3='' OR ps.sid=$3) AND ps.issued_at<=$4 AND NOT s.revoked`
		rows, err := tx.Query(ctx, `SELECT DISTINCT s.user_id FROM oxi_go.sessions s JOIN oxi_go.identity_provider_sessions ps
   ON ps.session_id=s.id WHERE `+match+` ORDER BY s.user_id`, event.Issuer, event.Subject, event.SID, event.IssuedAt)
		if err != nil {
			return err
		}
		users, err := pgx.CollectRows(rows, pgx.RowTo[contract.UserID])
		if err != nil {
			return err
		}
		for _, user := range users {
			if err := lockPasswordIssuance(ctx, tx, user); err != nil {
				return err
			}
		}
		rows, err = tx.Query(ctx, `SELECT s.id FROM oxi_go.sessions s JOIN oxi_go.identity_provider_sessions ps
   ON ps.session_id=s.id WHERE `+match+` ORDER BY s.id FOR UPDATE OF s`, event.Issuer, event.Subject, event.SID, event.IssuedAt)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[pgtype.UUID])
		if err != nil {
			return err
		}
		if err = lifecycleFence(ctx, tx); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE oxi_go.sessions SET revoked=true WHERE id=ANY($1::uuid[])`, ids)
		return err
	})
}
