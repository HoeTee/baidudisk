package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrUnavailable = errors.New("PostgreSQL readiness query failed")
	ErrLegacy      = errors.New("legacy schema detected; use a dedicated Go database")
)

func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid DATABASE_URL")
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, errors.New("cannot initialize PostgreSQL pool")
	}
	return pool, nil
}

// Probe is read-only even when a runtime DSN accidentally names a legacy database.
func Probe(ctx context.Context, pool *pgxpool.Pool) error {
	var legacy bool
	err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT FROM pg_catalog.pg_namespace WHERE nspname IN ('auth', 'storage')
		) OR EXISTS (
			SELECT FROM pg_catalog.pg_class WHERE relname = '_sqlx_migrations'
		)`).Scan(&legacy)
	if err != nil {
		return ErrUnavailable
	}
	if legacy {
		return ErrLegacy
	}
	return nil
}
