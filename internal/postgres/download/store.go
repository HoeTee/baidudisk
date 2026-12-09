// Package download implements the PostgreSQL archive queue and its catalog
// transaction boundaries. Shared identity, catalog, and registry SQL is
// supplied through adapters by the composition root.
package download

import (
	"context"
	_ "embed"
	"errors"
	"slices"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	dl "github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Schema is registered by I1 after creation of the oxi_go namespace.
//
//go:embed schema.sql
var Schema string

type Authority interface {
	// BeginRead locks the live session, then the shared policy fence, and
	// checks session, principal kind, and download scope against current state.
	BeginRead(context.Context, pgx.Tx, contract.Principal) error
}

type Catalog interface {
	Authority
	// Roots resolves all requested IDs and validates access to selected folders.
	Roots(context.Context, pgx.Tx, contract.Principal, contract.CreateArchive) ([]dl.Node, error)
	// Children returns immediate children with LIMIT set in SQL. Hidden,
	// unreadable or unsupported children must fail or remain visible to PinSources.
	Children(context.Context, pgx.Tx, contract.Principal, contract.FolderID, int) ([]dl.Node, error)
	// CaptureSources authorizes every file and captures fixed versions and SHA-256
	// in selection order. Source file locks use stable ID order.
	CaptureSources(context.Context, pgx.Tx, contract.Principal, []dl.SelectedFile) ([]dl.Entry, error)
	// PinSources creates registry references for these exact generations. Registry
	// locks use stable key order. Never resolve the file's current version here.
	PinSources(context.Context, pgx.Tx, string, []dl.Entry) error
	// AuthorizeSources checks current original-download access for every ID,
	// with current DB time. IDs are deduplicated and sorted.
	AuthorizeSources(context.Context, pgx.Tx, contract.Principal, []contract.FileID) error
	// ReleaseSources drops only this job's persistent registry references.
	ReleaseSources(context.Context, pgx.Tx, string) error
}

type Store struct {
	Pool                 *pgxpool.Pool
	Catalog              Catalog
	RequireStatusSources bool
}

var _ dl.ArchiveStore = Store{}

func (s Store) Create(ctx context.Context, p contract.Principal, req dl.Request, limits dl.Limits) (job dl.Job, replay bool, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Catalog.BeginRead(ctx, tx, p); err != nil {
			return err
		}
		// Queue admission and idempotency share one archive-only lock. It is
		// never acquired by cleanup, worker, catalog, or object GC transactions.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(547891332, 1)`); err != nil {
			return err
		}
		var stored contract.SHA256
		var fingerprint []byte
		err := tx.QueryRow(ctx, `SELECT id, fingerprint FROM oxi_go.archive_jobs
			WHERE owner_id=$1 AND idempotency_key=$2`, p.UserID, req.Key).Scan(&job.ID, &fingerprint)
		switch {
		case err == nil:
			copy(stored[:], fingerprint)
			if stored != req.Fingerprint {
				return dl.ErrConflict
			}
			replay = true
			job, err = s.authorized(ctx, tx, p, job.ID, false)
			return err
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		var full bool
		err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state IN ('queued', 'preparing')) >= $1
			OR count(*) >= $2 OR coalesce(sum(reserved_bytes), 0) > $3
			FROM oxi_go.archive_jobs WHERE NOT cleaned`, limits.MaxJobs, limits.MaxRetained,
			limits.MaxWorkspaceBytes-limits.MaxArtifactBytes).Scan(&full)
		if err != nil {
			return err
		}
		if full {
			return dl.ErrBusy
		}
		roots, err := s.Catalog.Roots(ctx, tx, p, req.Selection)
		if err != nil {
			return err
		}
		if !selectionMatches(roots, req.Selection) {
			return dl.ErrNotFound
		}
		files, err := dl.Expand(roots, func(id contract.FolderID, max int) ([]dl.Node, error) {
			return s.Catalog.Children(ctx, tx, p, id, max)
		}, limits)
		if err != nil {
			return err
		}
		entries, err := s.Catalog.CaptureSources(ctx, tx, p, files)
		if err != nil {
			return err
		}
		manifest, err := dl.Freeze(files, entries, limits)
		if err != nil {
			return err
		}
		if s.RequireStatusSources {
			manifest.Folders = req.Selection.FolderIDs
		}
		// Insert after catalog locking and before registry locking.
		job = dl.Job{ID: req.ID, Principal: p, State: contract.ArchiveQueued, Manifest: manifest}
		err = tx.QueryRow(ctx, `INSERT INTO oxi_go.archive_jobs
			(id, owner_id, idempotency_key, fingerprint, principal, manifest, state, expires_at, reserved_bytes)
			VALUES ($1, $2, $3, $4, $5, $6, 'queued',
			        clock_timestamp() + $7::bigint * interval '1 microsecond', $8)
			RETURNING expires_at`, req.ID, p.UserID, req.Key, req.Fingerprint[:], p, manifest,
			limits.TTL.Microseconds(), limits.MaxArtifactBytes).Scan(&job.ExpiresAt)
		if err != nil {
			return err
		}
		if err := s.Catalog.PinSources(ctx, tx, req.ID, manifest.Entries); err != nil {
			return err
		}
		return checkExpiry(ctx, tx, job)
	})
	return
}

func selectionMatches(roots []dl.Node, selection contract.CreateArchive) bool {
	files := make([]contract.FileID, 0, len(roots))
	folders := make([]contract.FolderID, 0, len(roots))
	for _, root := range roots {
		if (root.File == "") == (root.Folder == "") {
			return false
		}
		if root.File != "" {
			files = append(files, root.File)
		} else {
			folders = append(folders, root.Folder)
		}
	}
	slices.Sort(files)
	slices.Sort(folders)
	return slices.Equal(files, selection.FileIDs) && slices.Equal(folders, selection.FolderIDs)
}

const metadataColumns = `id, state, expires_at, artifact_size, artifact_sha256`

func scanJob(row pgx.Row, full bool, extra ...any) (dl.Job, error) {
	var job dl.Job
	var size *int64
	var digest []byte
	values := []any{&job.ID, &job.State, &job.ExpiresAt, &size, &digest}
	if full {
		values = append(values, &job.Principal, &job.Manifest)
	}
	err := row.Scan(append(values, extra...)...)
	if size != nil {
		if len(digest) != len(contract.SHA256{}) {
			return dl.Job{}, errors.New("invalid archive digest")
		}
		job.Artifact = &dl.Artifact{Size: *size, Digest: contract.SHA256(digest)}
	}
	return job, err
}

func readOwner(ctx context.Context, tx pgx.Tx, owner contract.UserID, id string, full bool) (dl.Job, error) {
	columns := metadataColumns
	if full {
		columns += `, principal, manifest`
	}
	job, err := scanJob(tx.QueryRow(ctx, `SELECT `+columns+` FROM oxi_go.archive_jobs WHERE id=$1 AND owner_id=$2`, id, owner), full)
	if errors.Is(err, pgx.ErrNoRows) {
		return dl.Job{}, dl.ErrNotFound
	}
	if err != nil {
		return dl.Job{}, err
	}
	return job, checkExpiry(ctx, tx, job)
}

func checkExpiry(ctx context.Context, tx pgx.Tx, job dl.Job) error {
	if job.State == contract.ArchiveExpired {
		return dl.ErrExpired
	}
	var expired bool
	if err := tx.QueryRow(ctx, `SELECT $1::timestamptz <= clock_timestamp()`, job.ExpiresAt).Scan(&expired); err != nil {
		return err
	}
	if expired {
		return dl.ErrExpired
	}
	return nil
}

func (s Store) Status(ctx context.Context, p contract.Principal, id string) (dl.Job, error) {
	return s.access(ctx, p, id, false)
}

func (s Store) AuthorizeContent(ctx context.Context, p contract.Principal, id string) (dl.Job, error) {
	return s.access(ctx, p, id, true)
}

func (s Store) access(ctx context.Context, p contract.Principal, id string, content bool) (job dl.Job, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Catalog.BeginRead(ctx, tx, p); err != nil {
			return err
		}
		job, err = s.authorized(ctx, tx, p, id, content)
		return err
	})
	return
}

func (s Store) AuthorizeDelivery(ctx context.Context, tx pgx.Tx, p contract.Principal, id string) (dl.Job, error) {
	return s.authorized(ctx, tx, p, id, true)
}

func (s Store) authorized(ctx context.Context, tx pgx.Tx, p contract.Principal, id string, content bool) (dl.Job, error) {
	job, err := readOwner(ctx, tx, p.UserID, id, content || s.RequireStatusSources)
	if err != nil || !s.RequireStatusSources && (!content || job.State == contract.ArchiveFailed) {
		return job, err
	}
	if err := s.authorize(ctx, tx, p, job); err != nil {
		return job, err
	}
	return job, checkExpiry(ctx, tx, job)
}

func (s Store) authorize(ctx context.Context, tx pgx.Tx, p contract.Principal, job dl.Job) error {
	// Cleanup drops the manifest once a failed job has no workspace or pins.
	// The owned terminal status still has to reach the polling client.
	if job.State == contract.ArchiveFailed && job.Manifest.Format == 0 && job.Manifest.Entries == nil {
		return nil
	}
	if job.Manifest.Format != 1 || job.Manifest.Entries == nil {
		return errors.New("unrecognized archive manifest")
	}
	if len(job.Manifest.Folders) > 0 {
		selection := contract.CreateArchive{FolderIDs: job.Manifest.Folders}
		roots, err := s.Catalog.Roots(ctx, tx, p, selection)
		if err != nil {
			return err
		}
		if !selectionMatches(roots, selection) {
			return dl.ErrNotFound
		}
	}
	ids := make([]contract.FileID, 0, len(job.Manifest.Entries))
	for _, entry := range job.Manifest.Entries {
		ids = append(ids, entry.Version.FileID)
	}
	slices.Sort(ids)
	return s.Catalog.AuthorizeSources(ctx, tx, p, slices.Compact(ids))
}

func (s Store) Claim(ctx context.Context) (dl.Job, error) {
	// The workspace lock permits exactly one preparer for this persistent DB/root pair.
	var remainingMicros int64
	job, err := scanJob(s.Pool.QueryRow(ctx, `WITH abandoned AS (
	        UPDATE oxi_go.archive_jobs SET state='failed' WHERE state='preparing' AND NOT cleaned
	    ) UPDATE oxi_go.archive_jobs SET state='preparing'
		WHERE id=(SELECT id FROM oxi_go.archive_jobs
		          WHERE state='queued' AND expires_at > clock_timestamp()
		          ORDER BY expires_at, id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING `+metadataColumns+`, principal, manifest,
		    (extract(epoch FROM (expires_at - clock_timestamp())) * 1000000)::bigint`), true, &remainingMicros)
	if errors.Is(err, pgx.ErrNoRows) {
		return job, dl.ErrNoWork
	}
	job.BuildFor = time.Duration(remainingMicros) * time.Microsecond
	return job, err
}

func (s Store) CheckSources(ctx context.Context, job dl.Job) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Catalog.BeginRead(ctx, tx, job.Principal); err != nil {
			return err
		}
		if err := s.authorize(ctx, tx, job.Principal, job); err != nil {
			return err
		}
		return checkExpiry(ctx, tx, job)
	})
}

func denied(err error) bool {
	return errors.Is(err, dl.ErrForbidden) || errors.Is(err, dl.ErrNotFound) || errors.Is(err, dl.ErrUnauthenticated) || errors.Is(err, dl.ErrPasswordPending)
}

func (s Store) Finish(ctx context.Context, id string, artifact *dl.Artifact) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		job, err := scanJob(tx.QueryRow(ctx, `SELECT `+metadataColumns+
			`, principal, manifest FROM oxi_go.archive_jobs WHERE id=$1`, id), true)
		if err != nil || job.State != contract.ArchivePreparing {
			return err
		}
		state := contract.ArchiveFailed
		var size *int64
		var digest []byte
		if artifact != nil {
			err = s.Catalog.BeginRead(ctx, tx, job.Principal)
			if err == nil {
				err = s.authorize(ctx, tx, job.Principal, job)
			}
			switch {
			case err == nil:
				state, size, digest = contract.ArchiveReady, &artifact.Size, artifact.Digest[:]
			case !denied(err):
				return err
			}
		}
		// Evaluate the expiry once so each artifact column agrees with state.
		tag, err := tx.Exec(ctx, `WITH decision AS MATERIALIZED (
		        SELECT id, expires_at <= clock_timestamp() AS expired FROM oxi_go.archive_jobs WHERE id=$1
		    ) UPDATE oxi_go.archive_jobs AS j SET
		        state=CASE WHEN d.expired THEN 'expired' ELSE $2 END,
		        artifact_size=CASE WHEN d.expired THEN NULL ELSE $3::bigint END,
		        artifact_sha256=CASE WHEN d.expired THEN NULL ELSE $4::bytea END,
		        reserved_bytes=CASE WHEN NOT d.expired AND $2='ready'
		            THEN least(reserved_bytes, greatest($3::bigint, 4096)) ELSE reserved_bytes END,
		        sources_held=false
		    FROM decision AS d WHERE j.id=d.id AND j.state='preparing'`, id, state, size, digest)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.Catalog.ReleaseSources(ctx, tx, id)
	})
}

func (s Store) CleanupCandidate(ctx context.Context, active []string) (string, error) {
	if active == nil {
		active = []string{}
	}
	var id string
	err := s.Pool.QueryRow(ctx, `UPDATE oxi_go.archive_jobs SET
	      state=CASE WHEN expires_at <= now() THEN 'expired' ELSE state END,
	      artifact_size=NULL, artifact_sha256=NULL
	    WHERE id=(SELECT id FROM oxi_go.archive_jobs WHERE NOT cleaned
	             AND (expires_at <= now() OR state IN ('failed', 'expired'))
	             AND NOT (id::text = ANY($1::text[]))
	             ORDER BY expires_at, id LIMIT 1 FOR UPDATE SKIP LOCKED)
	    RETURNING id`, active).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", dl.ErrNoWork
	}
	return id, err
}

func (s Store) Cleaned(ctx context.Context, id string) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var held bool
		err := tx.QueryRow(ctx, `SELECT sources_held FROM oxi_go.archive_jobs
			WHERE id=$1 AND state IN ('failed', 'expired') AND NOT cleaned FOR UPDATE`, id).Scan(&held)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if held {
			if err := s.Catalog.ReleaseSources(ctx, tx, id); err != nil {
				return err
			}
		}
		// Keep idempotency and expiry metadata after releasing workspace and
		// source references. Terminal rows no longer need the expanded tree.
		_, err = tx.Exec(ctx, `UPDATE oxi_go.archive_jobs SET sources_held=false, cleaned=true, manifest='{}' WHERE id=$1`, id)
		return err
	})
}

func (s Store) Recover(ctx context.Context) error {
	_, err := s.Pool.Exec(ctx, `UPDATE oxi_go.archive_jobs SET state='failed' WHERE state='preparing' AND NOT cleaned`)
	return err
}

func (s Store) ReconcilePath(ctx context.Context, id string) error {
	// A reappearing file after a crash needs a workspace charge until a
	// subsequent cleanup confirms removal.
	tag, err := s.Pool.Exec(ctx, `UPDATE oxi_go.archive_jobs SET cleaned=false WHERE id=$1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return errors.New("archive workspace entry belongs to another database")
	}
	return err
}

// OriginalCatalog uses a non-expiring read pin while a stream is open.
// Durable crash-recovery must fence the old process before retiring its pins.
type OriginalCatalog interface {
	Authority
	CaptureOriginal(context.Context, pgx.Tx, contract.Principal, contract.FileID, string) (contract.Version, string, error)
	ReleaseOriginal(context.Context, pgx.Tx, string) error
}

func Originals(pool *pgxpool.Pool, catalog OriginalCatalog) dl.PinOriginal {
	return func(ctx context.Context, p contract.Principal, file contract.FileID) (result dl.Original, err error) {
		pin := dl.NewID()
		release := func(ctx context.Context) error {
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				return catalog.ReleaseOriginal(ctx, tx, pin)
			})
		}
		commitAttempted := false
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if err := catalog.BeginRead(ctx, tx, p); err != nil {
				return err
			}
			var err error
			result.Version, result.Name, err = catalog.CaptureOriginal(ctx, tx, p, file, pin)
			commitAttempted = err == nil
			return err
		})
		if err != nil && commitAttempted {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			err = errors.Join(err, release(cleanup))
		}
		result.Release = release
		return
	}
}
