package core

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	dl "github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

func lockObject(ctx context.Context, tx pgx.Tx, ref contract.ObjectRef) error {
	var deleting bool
	err := tx.QueryRow(ctx, `SELECT deleting FROM oxi_go.objects WHERE backend=$1 AND key=$2 FOR UPDATE`, ref.Backend, ref.Key).Scan(&deleting)
	if err == nil && deleting {
		return errors.New("generation already claimed for deletion")
	}
	return err
}

func addPin(ctx context.Context, tx pgx.Tx, kind, holder string, ref contract.ObjectRef) error {
	if err := lockObject(ctx, tx, ref); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO oxi_go.object_pins(kind,holder,backend,object_key) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, kind, holder, ref.Backend, ref.Key)
	return err
}

func releasePins(ctx context.Context, tx pgx.Tx, kind, holder string) error {
	rows, err := tx.Query(ctx, `SELECT o.key FROM oxi_go.objects o JOIN oxi_go.object_pins p ON (p.backend,p.object_key)=(o.backend,o.key)
 WHERE p.kind=$1 AND p.holder=$2 ORDER BY o.backend,o.key FOR UPDATE OF o`, kind, holder)
	if err != nil {
		return err
	}
	for rows.Next() {
	}
	if err = rows.Err(); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM oxi_go.object_pins WHERE kind=$1 AND holder=$2`, kind, holder)
	return err
}

func (s Store) ReserveUploadObject(ctx context.Context, tx pgx.Tx, a upload.Attempt) error {
	spec := a.Object
	if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.objects(backend,key,size,sha256) VALUES($1,$2,$3,$4)`, spec.Ref.Backend, spec.Ref.Key, spec.SizeBytes, spec.SHA256[:]); err != nil {
		return err
	}
	return addPin(ctx, tx, "upload", a.Token, spec.Ref)
}

func (s Store) ReleaseUploadObject(ctx context.Context, tx pgx.Tx, a upload.Attempt) error {
	return releasePins(ctx, tx, "upload", a.Token)
}

func (s Store) PinSources(ctx context.Context, tx pgx.Tx, job string, entries []dl.Entry) error {
	refs := make([]contract.ObjectRef, 0, len(entries))
	for _, entry := range entries {
		refs = append(refs, entry.Version.Object)
	}
	slices.SortFunc(refs, func(a, b contract.ObjectRef) int {
		if byBackend := cmp.Compare(a.Backend, b.Backend); byBackend != 0 {
			return byBackend
		}
		return cmp.Compare(a.Key, b.Key)
	})
	for _, ref := range slices.Compact(refs) {
		if err := addPin(ctx, tx, "archive", job, ref); err != nil {
			return err
		}
	}
	return nil
}

func (s Store) ReleaseSources(ctx context.Context, tx pgx.Tx, job string) error {
	return releasePins(ctx, tx, "archive", job)
}

func (s Store) ReleaseOriginal(ctx context.Context, tx pgx.Tx, id string) error {
	return releasePins(ctx, tx, "original", id)
}

// The configured, database-bound archive workspace lock excludes a prior runtime.
func (s Store) RecoverOriginalPins(ctx context.Context) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM oxi_go.object_pins WHERE kind='original'`)
	return err
}

func (s Store) Collect(ctx context.Context, objects contract.ObjectStore, limit int) error {
	for range limit {
		var ref contract.ObjectRef
		var claimed bool
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			err := tx.QueryRow(ctx, `SELECT backend,key FROM oxi_go.objects o
    WHERE deleting OR (NOT EXISTS (SELECT FROM oxi_go.versions WHERE (backend,object_key)=(o.backend,o.key))
    AND NOT EXISTS (SELECT FROM oxi_go.object_pins WHERE (backend,object_key)=(o.backend,o.key)))
    ORDER BY deleting DESC,backend,key LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&ref.Backend, &ref.Key)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			// Recheck with a fresh statement snapshot after taking the registry fence.
			result, err := tx.Exec(ctx, `UPDATE oxi_go.objects o SET deleting=true WHERE backend=$1 AND key=$2
    AND NOT EXISTS (SELECT FROM oxi_go.versions WHERE (backend,object_key)=(o.backend,o.key))
    AND NOT EXISTS (SELECT FROM oxi_go.object_pins WHERE (backend,object_key)=(o.backend,o.key))`, ref.Backend, ref.Key)
			claimed = result.RowsAffected() == 1
			return err
		})
		if err != nil || !claimed {
			return err
		}
		if err = objects.Delete(ctx, ref); err != nil {
			return err
		}
		if _, err = s.Pool.Exec(ctx, `DELETE FROM oxi_go.objects WHERE backend=$1 AND key=$2 AND deleting`, ref.Backend, ref.Key); err != nil {
			return err
		}
	}
	return nil
}
