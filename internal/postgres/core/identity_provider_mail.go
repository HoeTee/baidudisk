package core

import (
	"context"
	"errors"
	"net"
	"strings"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/jackc/pgx/v5"
)

func (s ProviderStore) MailAccount(ctx context.Context, identifier string) (id contract.UserID, mailbox string, err error) {
	if !s.MailEnabled {
		return "", "", providers.ErrDisabled
	}
	lookup := "lower(u.username)=lower($1)"
	if strings.Contains(identifier, "@") {
		identifier = providers.Mailbox(identifier)
		lookup = "m.mailbox=$1"
	}
	if identifier == "" || len(identifier) > 254 {
		return "", "", providers.ErrIneligible
	}
	err = s.Pool.QueryRow(ctx, `SELECT m.user_id,m.mailbox FROM oxi_go.identity_mail_eligibility m JOIN oxi_go.users u ON u.id=m.user_id
  WHERE `+lookup+` AND lower(u.email)=m.mailbox AND u.active AND NOT u.force_password_change AND (NOT u.external OR u.role='user')`, identifier).Scan(&id, &mailbox)
	if errors.Is(err, pgx.ErrNoRows) {
		err = providers.ErrIneligible
	}
	return
}

// AllowMailSend keys a fixed hour_bucket on the trusted peer address. A global
// bucket bounds storage and work across distinct peers as well.
func (s ProviderStore) AllowMailSend(ctx context.Context, remote string) (allowed bool, err error) {
	if !s.MailEnabled {
		return false, providers.ErrDisabled
	}
	host, _, err := net.SplitHostPort(remote)
	if err != nil || net.ParseIP(host) == nil {
		return false, providers.ErrInvalid
	}
	host = net.ParseIP(host).String()
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var nowBucket int64
		if err := tx.QueryRow(ctx, `SELECT floor(extract(epoch FROM clock_timestamp())/3600)::bigint`).Scan(&nowBucket); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM oxi_go.identity_mail_rate WHERE hour_bucket<$1`, nowBucket); err != nil {
			return err
		}
		for _, limit := range []struct {
			subject string
			cap     int
		}{{"*", providerFlowLimit}, {host, 30}} {
			tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.identity_mail_rate(hour_bucket,peer,sends) VALUES($1,$2,1)
    ON CONFLICT(hour_bucket,peer) DO UPDATE SET sends=identity_mail_rate.sends+1 WHERE identity_mail_rate.sends<$3`, nowBucket, limit.subject, limit.cap)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return providers.ErrBusy
			}
		}
		allowed = true
		return nil
	})
	if errors.Is(err, providers.ErrBusy) {
		return false, nil
	}
	return
}

func mailEligible(ctx context.Context, db identityReader, user contract.UserID, mailbox string) (eligible bool, err error) {
	err = db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.identity_mail_eligibility m JOIN oxi_go.users u ON u.id=m.user_id
   WHERE m.user_id=$1 AND m.mailbox=$2 AND lower(u.email)=m.mailbox AND u.active AND NOT u.force_password_change
    AND (NOT u.external OR u.role='user'))`, user, mailbox).Scan(&eligible)
	return
}

func allowMailboxFlow(ctx context.Context, tx pgx.Tx, user contract.UserID) error {
	tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.identity_mail_rate(hour_bucket,peer,sends)
   VALUES(floor(extract(epoch FROM clock_timestamp())/3600)::bigint,'account:'||$1::uuid::text,1)
   ON CONFLICT(hour_bucket,peer) DO UPDATE SET sends=identity_mail_rate.sends+1 WHERE identity_mail_rate.sends<5`, user)
	if err == nil && tag.RowsAffected() == 0 {
		return providers.ErrBusy
	}
	return err
}
