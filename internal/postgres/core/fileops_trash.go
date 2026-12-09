package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/fileops"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/jackc/pgx/v5"
)

func (s Store) trashAction(ctx context.Context, tx pgx.Tx, p contract.Principal, c fileops.Command) (any, error) {
	if c.Action == fileops.Empty {
		return nil, s.emptyFileOp(ctx, tx, p, c)
	}
	var n node
	var trashedAt time.Time
	err := tx.QueryRow(ctx, `SELECT `+nodeColumns+`,trashed_at FROM oxi_go.nodes WHERE id=$1 AND trashed`, c.ID).
		Scan(&n.id, &n.drive, &n.parent, &n.kind, &n.name, &n.owner, &n.version, &trashedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrMissing
	}
	if err != nil {
		return nil, err
	}
	// Restore and purge operate on the actual browser entry ID (the node).
	// Trashed nodes deliberately fail normal permission checks, so use the
	// current drive owner's Delete grant and authorize the live restore parent.
	if err := requireTrashDrive(ctx, tx, p, n.drive); err != nil {
		return nil, err
	}
	if c.TrashTag != "" && c.TrashTag != trashETag(n.id, trashedAt) {
		return nil, fileops.ErrTrashChanged
	}
	if c.Action == fileops.Purge {
		return nil, s.purgeFileOp(ctx, tx, p, []node{n}, "")
	}
	if _, err := require(ctx, tx, p, n.parent, "folder", writeLevel, false); err != nil {
		if errors.Is(err, ErrMissing) {
			return nil, fileops.ErrParentTrashed
		}
		return nil, err
	}
	if err := lockFileOpNodes(ctx, tx, []string{n.id, n.parent}); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE oxi_go.nodes SET trashed=false,trashed_at=NULL,trashed_by=NULL,
		modified_at=statement_timestamp() WHERE id=$1`, n.id); err != nil {
		return nil, err
	}
	return nil, fileOpEvent(ctx, tx, p, operations.Restored, n, "", n.parent, "")
}

func trashETag(id string, at time.Time) string {
	return fmt.Sprintf(`"trash-%s-%d"`, id, at.UnixMicro())
}

func requireTrashDrive(ctx context.Context, tx pgx.Tx, p contract.Principal, drive string) error {
	var root string
	if err := tx.QueryRow(ctx, `SELECT root_id FROM oxi_go.drives WHERE id=$1`, drive).Scan(&root); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMissing
		}
		return err
	}
	_, err := require(ctx, tx, p, root, "folder", deleteLevel, false)
	return err
}

func (s Store) emptyFileOp(ctx context.Context, tx pgx.Tx, p contract.Principal, c fileops.Command) error {
	if c.ID != "" {
		if err := requireTrashDrive(ctx, tx, p, c.ID); err != nil {
			return err
		}
	}
	if c.Key != "" {
		var drive string
		err := tx.QueryRow(ctx, `SELECT coalesce(drive_id::text,'') FROM oxi_go.trash_empty_receipts
			WHERE actor_id=$1 AND request_key=$2`, p.UserID, c.Key).Scan(&drive)
		if err == nil {
			if drive != c.ID {
				return fileops.ErrKeyConflict
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	roots, err := emptyTrashRoots(ctx, tx, p, c.ID)
	if err != nil {
		return err
	}
	if err := s.purgeFileOp(ctx, tx, p, roots, c.Key); err != nil {
		return err
	}
	if c.Key != "" {
		_, err = tx.Exec(ctx, `INSERT INTO oxi_go.trash_empty_receipts(actor_id,request_key,drive_id)
			VALUES($1,$2,nullif($3,'')::uuid)`, p.UserID, c.Key, c.ID)
	}
	return err
}

func emptyTrashRoots(ctx context.Context, tx pgx.Tx, p contract.Principal, drive string) ([]node, error) {
	rows, err := tx.Query(ctx, `WITH visible AS MATERIALIZED (`+fileOpVisibleDrives+`>=$3 AND ($2='' OR d.id::text=$2))
		SELECT n.id,n.drive_id,n.parent_id,n.kind,n.name,n.owner_id,coalesce(n.current_version::text,'')
		FROM oxi_go.nodes n JOIN visible ON visible.id=n.drive_id
		WHERE n.trashed ORDER BY n.id LIMIT $4`, p.UserID, drive, deleteLevel, fileOpTreeLimit+1)
	if err != nil {
		return nil, err
	}
	roots, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (n node, err error) {
		err = r.Scan(&n.id, &n.drive, &n.parent, &n.kind, &n.name, &n.owner, &n.version)
		return
	})
	if len(roots) > fileOpTreeLimit {
		return nil, fileops.ErrTooLarge
	}
	return roots, err
}

func (s Store) purgeFileOp(ctx context.Context, tx pgx.Tx, p contract.Principal, roots []node, key string) error {
	if len(roots) == 0 {
		return nil
	}
	rootIDs := make([]string, 0, len(roots))
	for _, n := range roots {
		rootIDs = append(rootIDs, n.id)
	}
	tree, err := fileOpTree(ctx, tx, rootIDs, false)
	if err != nil {
		return err
	}
	ids := fileOpIDs(tree)
	drive, err := purgeFileOpCharges(ctx, tx, ids, "n.drive_id")
	if err != nil {
		return err
	}
	user, err := purgeFileOpCharges(ctx, tx, ids, "n.owner_id")
	if err != nil {
		return err
	}
	if err := applyFileOpQuota(ctx, tx, drive, user); err != nil {
		return err
	}
	if err := lockFileOpNodes(ctx, tx, ids); err != nil {
		return err
	}
	if err := lockFileOpObjects(ctx, tx, ids, false); err != nil {
		return err
	}
	if _, err := s.teamGate(ctx, tx, p, teamPolicy{write: true, files: true}); err != nil {
		return err
	}
	drives := make(map[string]bool)
	for _, n := range roots {
		if !drives[n.drive] {
			if err := requireTrashDrive(ctx, tx, p, n.drive); err != nil {
				return err
			}
			drives[n.drive] = true
		}
	}
	// Current and retained versions are the durable object references. The
	// registry and its read/archive pins remain available to shared reclamation.
	for _, query := range []string{
		`DELETE FROM oxi_go.grants WHERE node_id=ANY($1::uuid[])`,
		`DELETE FROM oxi_go.versions WHERE file_id=ANY($1::uuid[])`,
		`DELETE FROM oxi_go.nodes WHERE id=ANY($1::uuid[])`,
	} {
		if _, err := tx.Exec(ctx, query, ids); err != nil {
			return err
		}
	}
	for _, n := range roots {
		if err := fileOpEvent(ctx, tx, p, operations.Purged, n, n.parent, "", key); err != nil {
			return err
		}
	}
	return nil
}

func purgeFileOpCharges(ctx context.Context, tx pgx.Tx, ids []string, group string) ([]fileOpCharge, error) {
	rows, err := tx.Query(ctx, `SELECT `+group+`,-sum(o.size)::bigint`+fileOpCurrentBytes+` GROUP BY `+group, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (c fileOpCharge, err error) {
		err = r.Scan(&c.id, &c.delta)
		return
	})
}
