package core

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/identity/providers"
	"github.com/jackc/pgx/v5"
)

const providerFlowLimit = 4096

type ProviderStore struct {
	Store
	OIDCIssuer      string
	PersistedPolicy bool
	MailEnabled     bool
	Lifecycle       *LifecycleStore
}

func (s ProviderStore) flowEnabled(kind providers.FlowKind) bool {
	switch kind {
	case providers.AuthorizeFlow, providers.ExchangeFlow:
		return s.OIDCIssuer != ""
	case providers.MailFlow:
		return s.MailEnabled
	default:
		return false
	}
}

func (s ProviderStore) SaveFlow(ctx context.Context, digest, browser providers.Key, flow providers.Flow, ttl time.Duration) error {
	if !s.flowEnabled(flow.Kind) {
		return providers.ErrDisabled
	}
	switch flow.Kind {
	case providers.AuthorizeFlow:
		if flow.Issuer != s.OIDCIssuer || ttl != providers.AuthorizeLifetime {
			return providers.ErrInvalid
		}
	case providers.ExchangeFlow:
		if flow.Subject.Issuer != s.OIDCIssuer || flow.User == "" || flow.BindingGeneration == "" || ttl != providers.ExchangeLifetime {
			return providers.ErrInvalid
		}
	case providers.MailFlow:
		if flow.User == "" || flow.Mailbox == "" || ttl <= 0 || ttl > providers.DefaultMailLifetime {
			return providers.ErrInvalid
		}
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if flow.Kind == providers.MailFlow {
			if err := lockPasswordIssuance(ctx, tx, flow.User); err != nil {
				return err
			}
			if err := lifecycleFence(ctx, tx); err != nil {
				return err
			}
			eligible, err := mailEligible(ctx, tx, flow.User, flow.Mailbox)
			if err != nil {
				return err
			}
			if !eligible {
				return providers.ErrIneligible
			}
			if err = allowMailboxFlow(ctx, tx, flow.User); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('oxi_go:provider-flow:' || $1,0))`, flow.Kind); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM oxi_go.identity_browser_flows WHERE kind=$1 AND expires_at<=clock_timestamp()`, flow.Kind); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM oxi_go.identity_browser_flows WHERE kind=$1`, flow.Kind).Scan(&count); err != nil {
			return err
		}
		if count >= providerFlowLimit {
			return providers.ErrBusy
		}
		tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.identity_browser_flows(kind,digest,browser,expires_at,payload)
    VALUES ($1,$2,$3,clock_timestamp()+make_interval(secs=>$4),$5) ON CONFLICT DO NOTHING`,
			flow.Kind, digest[:], browser[:], ttl.Seconds(), flow)
		if err == nil && tag.RowsAffected() == 0 {
			return providers.ErrBusy
		}
		return err
	})
}

func (s ProviderStore) TakeAuthorize(ctx context.Context, digest, browser providers.Key) (providers.Flow, error) {
	if !s.flowEnabled(providers.AuthorizeFlow) {
		return providers.Flow{}, providers.ErrDisabled
	}
	var flow providers.Flow
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var err error
		flow, err = takeFlow(ctx, tx, providers.AuthorizeFlow, digest, browser, false)
		return err
	})
	return flow, err
}

func (s ProviderStore) AbandonMail(ctx context.Context, key providers.Key) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM oxi_go.identity_browser_flows WHERE kind='mail' AND digest=$1`, key[:])
	return err
}

func readFlow(ctx context.Context, db identityReader, kind providers.FlowKind, key providers.Key) (providers.Flow, error) {
	return scanProviderFlow(db.QueryRow(ctx, `SELECT payload FROM oxi_go.identity_browser_flows
    WHERE kind=$1 AND digest=$2 AND expires_at>clock_timestamp()`, kind, key[:]))
}

func takeFlow(ctx context.Context, tx pgx.Tx, kind providers.FlowKind, key, browser providers.Key, confirmed bool) (providers.Flow, error) {
	return scanProviderFlow(tx.QueryRow(ctx, `DELETE FROM oxi_go.identity_browser_flows WHERE kind=$1 AND digest=$2
    AND expires_at>clock_timestamp() AND (browser=$3 OR ($4 AND kind='mail')) RETURNING payload`, kind, key[:], browser[:], confirmed))
}

func scanProviderFlow(row pgx.Row) (providers.Flow, error) {
	var f providers.Flow
	var payload []byte
	err := row.Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, providers.ErrFlow
	}
	if err != nil {
		return f, err
	}
	err = json.Unmarshal(payload, &f)
	return f, err
}
