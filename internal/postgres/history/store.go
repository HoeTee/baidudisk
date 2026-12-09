package history

import (
	"context"
	_ "embed"
	"errors"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/history"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

//go:embed schema.sql
var Schema string

type Store struct{ Core core.Store }

var _ history.Service = Store{}

func (s Store) List(ctx context.Context, p contract.Principal, file contract.FileID, q history.PageQuery) (page history.Page, err error) {
	err = pgx.BeginFunc(ctx, s.Core.Pool, func(tx pgx.Tx) error {
		page, err = s.Core.ListHistory(ctx, tx, p, file, q)
		return err
	})
	return page, err
}

type revisionCatalog struct {
	core.Store
	version contract.VersionID
}

func (s revisionCatalog) CaptureOriginal(ctx context.Context, tx pgx.Tx, p contract.Principal, file contract.FileID, pin string) (contract.Version, string, error) {
	return s.CaptureHistoricalOriginal(ctx, tx, p, file, s.version, pin)
}

func (s Store) Open(ctx context.Context, p contract.Principal, file contract.FileID, version contract.VersionID) (download.Original, error) {
	return pgdownload.Originals(s.Core.Pool, revisionCatalog{s.Core, version})(ctx, p, file)
}

func (s Store) Restore(ctx context.Context, p contract.Principal, cmd history.RestoreCommand) (history.Restored, error) {
	for attempt := 0; attempt < 4; attempt++ {
		var result history.Restored
		err := pgx.BeginTxFunc(ctx, s.Core.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var err error
			result, err = s.Core.RestoreHistory(ctx, tx, p, cmd)
			return err
		})
		if err == nil {
			return result, nil
		}
		var postgres *pgconn.PgError
		if !errors.As(err, &postgres) || (postgres.Code != "40001" && postgres.Code != "40P01") {
			return history.Restored{}, err
		}
		select {
		case <-ctx.Done():
			return history.Restored{}, ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
		}
	}
	return history.Restored{}, download.ErrUnavailable
}
