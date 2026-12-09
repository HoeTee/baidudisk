package pgupload

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var SchemaSQL string

type Authority interface {
	// LockLiveSession locks the authenticated session, then the shared policy
	// fence. It returns the locked session's current DB expiry.
	LockLiveSession(context.Context, pgx.Tx, contract.Principal) (time.Time, error)
	// AuthorizeUpload reads current permissions under the locked policy fence.
	// It must not take new row locks.
	AuthorizeUpload(context.Context, pgx.Tx, contract.Principal, upload.Declaration) error
}

type Catalog interface {
	// LockPublication prelocks quota accounts, the destination and namespace,
	// then relevant file rows. PublishUpload reuses those locks.
	LockPublication(context.Context, pgx.Tx, contract.Principal, upload.Declaration) error
	// PublishUpload resolves the name and expected version under those locks,
	// updates usage, installs the version reference, then drops its preparation.
	PublishUpload(context.Context, pgx.Tx, Publication) (contract.PublishedFile, contract.VersionID, error)
}

type Preparations interface {
	ReserveUploadObject(context.Context, pgx.Tx, upload.Attempt) error
	// ReleaseUploadObject retires the preparation under the registry fence.
	// Any physical deletion is a separate, generation-fenced GC operation.
	ReleaseUploadObject(context.Context, pgx.Tx, upload.Attempt) error
}

type Publication struct {
	Principal   contract.Principal
	UploadID    string
	Declaration upload.Declaration
	Attempt     upload.Attempt
	MIMEType    string
}

type Limits struct {
	StagingBytes int64
	PartSlots    int64
	Sessions     int64
}

func DefaultLimits() Limits {
	return Limits{StagingBytes: 32 << 30, PartSlots: 8192, Sessions: 4096}
}

type Store struct {
	pool                     *pgxpool.Pool
	authority                Authority
	catalog                  Catalog
	preparations             Preparations
	backend                  string
	limits                   Limits
	reauthorizeContinuations bool
}

func New(pool *pgxpool.Pool, authority Authority, catalog Catalog, preparations Preparations, backend string, limits Limits) (*Store, error) {
	if pool == nil || authority == nil || catalog == nil || preparations == nil || backend == "" ||
		limits.StagingBytes <= 0 || limits.PartSlots <= 0 || limits.Sessions <= 0 {
		return nil, errors.New("invalid PostgreSQL upload configuration")
	}
	return &Store{
		pool: pool, authority: authority, catalog: catalog, preparations: preparations,
		backend: backend, limits: limits,
	}, nil
}

// RequireContinuationAuthorization opts into current destination permission
// for status and receipt recovery. Configure it before opening HTTP traffic.
func (s *Store) RequireContinuationAuthorization() {
	s.reauthorizeContinuations = true
}

func (s *Store) authorizeContinuation(ctx context.Context, tx pgx.Tx, principal contract.Principal, d upload.Declaration) error {
	if !s.reauthorizeContinuations {
		return nil
	}
	return s.authority.AuthorizeUpload(ctx, tx, principal, d)
}

var _ upload.Repository = (*Store)(nil)

func retryable(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "40P01" || pg.Code == "40001")
}

func transact[T any](ctx context.Context, pool *pgxpool.Pool, uncertain bool, work func(pgx.Tx) (T, error)) (T, error) {
	var zero T
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-time.After(time.Duration(attempt*attempt) * 10 * time.Millisecond):
			}
		}
		value, committing, err := runTransaction(ctx, pool, work)
		switch {
		case err == nil:
			return value, nil
		case retryable(err):
			continue
		case uncertain && committing && !errors.Is(err, pgx.ErrTxCommitRollback):
			return zero, errors.Join(upload.ErrUncertainCommit, err)
		default:
			return zero, err
		}
	}
	return zero, fmt.Errorf("%w: transaction retry limit", upload.ErrUnavailable)
}

func runTransaction[T any](ctx context.Context, pool *pgxpool.Pool, work func(pgx.Tx) (T, error)) (T, bool, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		var zero T
		return zero, false, err
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()
	value, err := work(tx)
	if err != nil {
		return value, false, err
	}
	return value, true, tx.Commit(ctx)
}

func dbTime(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var now time.Time
	err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now)
	return now.UTC(), err
}

func currentTime(ctx context.Context, tx pgx.Tx, sessionExpiry time.Time) (time.Time, error) {
	now, err := dbTime(ctx, tx)
	if err == nil && !now.Before(sessionExpiry) {
		err = upload.ErrUnauthenticated
	}
	return now, err
}

func ownedError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return upload.ErrNotFound
	}
	return err
}
