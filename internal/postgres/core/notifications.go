package core

import (
	"context"
	"errors"
	"strconv"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/notifications"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	pginbox "github.com/AtalayaLabs/OxiCloud/internal/postgres/notifications"
	"github.com/jackc/pgx/v5"
)

type NotificationStore struct{ Store Store }

var _ notifications.Backend = NotificationStore{}

func (s NotificationStore) withAccount(ctx context.Context, p contract.Principal, write bool, run func(pgx.Tx) error) error {
	scope := "account:ro"
	if write {
		scope = "account:rw"
	}
	return (IdentityStore{Store: s.Store}).withIdentity(ctx, p, "notifications", identityGate{scope: scope}, "", run)
}

func (s NotificationStore) List(ctx context.Context, p contract.Principal, filter notifications.Filter) (page notifications.Page, err error) {
	filter.Limit = min(500, max(1, filter.Limit))
	err = s.withAccount(ctx, p, false, func(tx pgx.Tx) error {
		var e error
		page, e = pginbox.List(ctx, tx, p.UserID, filter)
		return e
	})
	return
}
func (s NotificationStore) Unread(ctx context.Context, p contract.Principal) (n int64, err error) {
	err = s.withAccount(ctx, p, false, func(tx pgx.Tx) error {
		var e error
		n, e = pginbox.Unread(ctx, tx, p.UserID)
		return e
	})
	return
}
func (s NotificationStore) ReadOne(ctx context.Context, p contract.Principal, id string) error {
	return s.withAccount(ctx, p, true, func(tx pgx.Tx) error {
		if !operations.ValidID(id) {
			return nil
		}
		_, err := pginbox.MarkRead(ctx, tx, p.UserID, &id)
		return err
	})
}
func (s NotificationStore) ReadAll(ctx context.Context, p contract.Principal) (n int64, err error) {
	err = s.withAccount(ctx, p, true, func(tx pgx.Tx) error {
		var e error
		n, e = pginbox.MarkRead(ctx, tx, p.UserID, nil)
		return e
	})
	return
}
func (s NotificationStore) Delete(ctx context.Context, p contract.Principal, id string) error {
	return s.withAccount(ctx, p, true, func(tx pgx.Tx) error {
		if !operations.ValidID(id) {
			return nil
		}
		return pginbox.Delete(ctx, tx, p.UserID, id)
	})
}

func (s NotificationStore) NotifyGrant(ctx context.Context, p contract.Principal, id string) (outcomes []notifications.Outcome, err error) {
	if !operations.ValidID(id) {
		return nil, notifications.ErrMissingGrant
	}
	err = (IdentityStore{Store: s.Store}).withIdentity(ctx, p, "grant.notify", identityGate{scope: "sharing:rw"}, "", func(tx pgx.Tx) error {
		var nodeID, kind string
		err := tx.QueryRow(ctx, `SELECT g.node_id,n.kind FROM oxi_go.grants g JOIN oxi_go.nodes n ON n.id=g.node_id
   WHERE g.id=$1 AND g.granted_by=$2 AND (g.expires_at IS NULL OR g.expires_at>statement_timestamp()) FOR UPDATE OF g`, id, p.UserID).Scan(&nodeID, &kind)
		if errors.Is(err, pgx.ErrNoRows) {
			return notifications.ErrMissingGrant
		}
		if err != nil {
			return err
		}
		if _, err = require(ctx, tx, p, nodeID, kind, 3, false); err != nil {
			if errors.Is(err, ErrMissing) || errors.Is(err, ErrDenied) {
				return notifications.ErrMissingGrant
			}
			return err
		}
		outcomes, err = pginbox.EnqueueManualGrant(ctx, tx, id, p.UserID, "manual:"+NewID())
		return err
	})
	return
}

// EnqueueGrantNotification is opt-in at an authorized product mutation. Call
// after recording the corresponding grant_changed event on the same tx.
func EnqueueGrantNotification(ctx context.Context, tx pgx.Tx, eventID int64, grantID string) error {
	return pginbox.EnqueueOperationGrant(ctx, tx, eventID, grantID, "operation:"+strconv.FormatInt(eventID, 10))
}
