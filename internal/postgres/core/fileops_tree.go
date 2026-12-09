package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/fileops"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

const fileOpTreeLimit = 10000

type fileOpTreeNode struct {
	id, parent, kind, name, version string
	trashed                         bool
}

func fileOpTree(ctx context.Context, tx pgx.Tx, roots []string, liveOnly bool) ([]fileOpTreeNode, error) {
	rows, err := tx.Query(ctx, `WITH RECURSIVE tree(id) AS (
	  SELECT id FROM oxi_go.nodes WHERE id=ANY($1::uuid[])
	  UNION
	  SELECT n.id FROM tree JOIN oxi_go.nodes n ON n.parent_id=tree.id WHERE NOT $2 OR NOT n.trashed
	) SELECT n.id,n.parent_id,n.kind,n.name,coalesce(n.current_version::text,''),n.trashed
	FROM tree JOIN oxi_go.nodes n USING(id) LIMIT $3`, roots, liveOnly, fileOpTreeLimit+1)
	if err != nil {
		return nil, err
	}
	tree, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (n fileOpTreeNode, err error) {
		err = r.Scan(&n.id, &n.parent, &n.kind, &n.name, &n.version, &n.trashed)
		return
	})
	if len(tree) > fileOpTreeLimit {
		return nil, fileops.ErrTooLarge
	}
	return tree, err
}

func fileOpIDs(tree []fileOpTreeNode) []string {
	ids := make([]string, 0, len(tree))
	for _, n := range tree {
		ids = append(ids, n.id)
	}
	return ids
}

func lockFileOpNodes(ctx context.Context, tx pgx.Tx, ids []string) error {
	_, err := tx.Exec(ctx, `SELECT id FROM oxi_go.nodes WHERE id=ANY($1::uuid[]) ORDER BY id FOR UPDATE`, ids)
	return err
}

type fileOpCharge struct {
	id    string
	delta int64
}

func applyFileOpQuota(ctx context.Context, tx pgx.Tx, drive, user []fileOpCharge) error {
	for _, account := range []struct {
		table   string
		charges []fileOpCharge
	}{{"drive_quota", drive}, {"user_quota", user}} {
		slices.SortFunc(account.charges, func(a, b fileOpCharge) int {
			return cmp.Compare(a.id, b.id)
		})
		for _, charge := range account.charges {
			var used, cap int64
			if err := tx.QueryRow(ctx, "SELECT used,quota FROM oxi_go."+account.table+" WHERE id=$1 FOR UPDATE",
				charge.id).Scan(&used, &cap); err != nil {
				return err
			}
			if charge.delta > 0 && charge.delta > cap-used {
				return upload.ErrQuota
			}
			if charge.delta < -used {
				return errors.New("file operation exceeds recorded quota usage")
			}
			if _, err := tx.Exec(ctx, "UPDATE oxi_go."+account.table+" SET used=used+$2 WHERE id=$1",
				charge.id, charge.delta); err != nil {
				return err
			}
		}
	}
	return nil
}

const fileOpCurrentBytes = ` FROM oxi_go.nodes n JOIN oxi_go.versions v ON v.id=n.current_version
	JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key)
	WHERE n.id=ANY($1::uuid[])`

func fileOpBytes(ctx context.Context, tx pgx.Tx, ids []string) (used int64, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(o.size),0)::bigint`+fileOpCurrentBytes, ids).Scan(&used)
	return
}

func lockFileOpObjects(ctx context.Context, tx pgx.Tx, ids []string, currentOnly bool) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT v.backend,v.object_key
	FROM oxi_go.versions v JOIN oxi_go.nodes n ON n.id=v.file_id
	WHERE n.id=ANY($1::uuid[]) AND (NOT $2 OR v.id=n.current_version)
	ORDER BY v.backend,v.object_key`, ids, currentOnly)
	if err != nil {
		return err
	}
	refs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ref contract.ObjectRef, err error) {
		err = r.Scan(&ref.Backend, &ref.Key)
		return
	})
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if err := lockObject(ctx, tx, ref); err != nil {
			return err
		}
	}
	return nil
}

func (s Store) moveFileOp(ctx context.Context, tx pgx.Tx, p contract.Principal, source, dest node) (any, error) {
	if source.parent == dest.id {
		return s.fileOpItem(ctx, tx, p, source)
	}
	if _, err := require(ctx, tx, p, source.parent, "folder", writeLevel, false); err != nil {
		return nil, err
	}
	if source.kind == "folder" && source.drive == dest.drive {
		var cycle bool
		if err := tx.QueryRow(ctx, `WITH RECURSIVE ancestors(id,parent_id) AS (
			SELECT id,parent_id FROM oxi_go.nodes WHERE id=$1
			UNION
			SELECT n.id,n.parent_id FROM oxi_go.nodes n JOIN ancestors a ON n.id=a.parent_id
		) SELECT EXISTS(SELECT FROM ancestors WHERE id=$2)`, dest.id, source.id).Scan(&cycle); err != nil {
			return nil, err
		}
		if cycle {
			return nil, fileops.ErrCycle
		}
	}
	ids := []string{source.id}
	if source.drive != dest.drive {
		tree, err := fileOpTree(ctx, tx, ids, false)
		if err != nil {
			return nil, err
		}
		ids = fileOpIDs(tree)
		var hasGrants bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.grants WHERE node_id=ANY($1::uuid[]))`, ids).Scan(&hasGrants); err != nil {
			return nil, err
		}
		if hasGrants || slices.ContainsFunc(tree, func(n fileOpTreeNode) bool { return n.trashed }) {
			return nil, fileops.ErrCrossDrive
		}
		used, err := fileOpBytes(ctx, tx, ids)
		if err != nil {
			return nil, err
		}
		if err := applyFileOpQuota(ctx, tx, []fileOpCharge{{source.drive, -used}, {dest.drive, used}}, nil); err != nil {
			return nil, err
		}
	}
	if err := lockFileOpNodes(ctx, tx, append(ids, dest.id, source.parent)); err != nil {
		return nil, err
	}
	// One statement keeps the same-drive parent FK true for the entire move.
	if _, err := tx.Exec(ctx, `UPDATE oxi_go.nodes SET drive_id=$3,
		parent_id=CASE WHEN id=$1 THEN $2 ELSE parent_id END,
		modified_at=CASE WHEN id=$1 THEN statement_timestamp() ELSE modified_at END
		WHERE id=ANY($4::uuid[])`, source.id, dest.id, dest.drive, ids); err != nil {
		return nil, err
	}
	source.drive = dest.drive
	if err := fileOpEvent(ctx, tx, p, operations.Moved, source, source.parent, dest.id, ""); err != nil {
		return nil, err
	}
	return s.fileOpItem(ctx, tx, p, source)
}

func (s Store) copyFileOp(ctx context.Context, tx pgx.Tx, p contract.Principal, c fileops.Command, source, dest node) (any, error) {
	if c.Key != "" {
		var destination, copied string
		var result json.RawMessage
		err := tx.QueryRow(ctx, `SELECT destination_id,copied_id,result FROM oxi_go.file_copy_receipts
			WHERE actor_id=$1 AND request_key=$2 AND source_id=$3`, p.UserID, c.Key, source.id).Scan(&destination, &copied, &result)
		if err == nil {
			if destination != dest.id {
				return nil, fileops.ErrKeyConflict
			}
			n, err := require(ctx, tx, p, copied, c.Kind, readLevel, false)
			if err == nil && n.parent != dest.id {
				err = ErrMissing
			}
			return result, err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	tree, err := fileOpTree(ctx, tx, []string{source.id}, true)
	if err != nil {
		return nil, err
	}
	ids := fileOpIDs(tree)
	if slices.Contains(ids, dest.id) {
		return nil, fileops.ErrCycle
	}
	used, err := fileOpBytes(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	if err := applyFileOpQuota(ctx, tx, []fileOpCharge{{dest.drive, used}}, []fileOpCharge{{string(p.UserID), used}}); err != nil {
		return nil, err
	}
	if err := lockFileOpNodes(ctx, tx, append(ids, dest.id)); err != nil {
		return nil, err
	}
	if err := lockFileOpObjects(ctx, tx, ids, true); err != nil {
		return nil, err
	}
	if _, err := s.teamGate(ctx, tx, p, teamPolicy{write: true, files: true}); err != nil {
		return nil, err
	}
	if _, err := require(ctx, tx, p, source.id, source.kind, readLevel, true); err != nil {
		return nil, err
	}
	if _, err := require(ctx, tx, p, dest.id, "folder", writeLevel, false); err != nil {
		return nil, err
	}
	copied, counts, err := insertFileOpCopy(ctx, tx, p, source, dest, tree)
	if err != nil {
		return nil, err
	}
	var result any = counts
	if copied.kind == "file" {
		result, err = s.fileOpItem(ctx, tx, p, copied)
		if err != nil {
			return nil, err
		}
	}
	if err := fileOpEvent(ctx, tx, p, operations.Copied, copied, source.parent, dest.id, c.Key); err != nil {
		return nil, err
	}
	if c.Key != "" {
		_, err = tx.Exec(ctx, `INSERT INTO oxi_go.file_copy_receipts
			(actor_id,request_key,source_id,destination_id,copied_id,result) VALUES($1,$2,$3,$4,$5,$6)`,
			p.UserID, c.Key, source.id, dest.id, copied.id, result)
	}
	return result, err
}

func insertFileOpCopy(ctx context.Context, tx pgx.Tx, p contract.Principal, source, dest node, tree []fileOpTreeNode) (node, fileops.FolderCopy, error) {
	mapping := make(map[string]string, len(tree))
	for _, n := range tree {
		mapping[n.id] = NewID()
	}
	copied := node{id: mapping[source.id], parent: dest.id, drive: dest.drive, kind: source.kind, name: source.name}
	var ids, parents, kinds, names []string
	var versions []*string
	var fileIDs, newVersions, oldVersions []string
	for _, n := range tree {
		id, parent := mapping[n.id], mapping[n.parent]
		if n.id == source.id {
			parent = dest.id
		}
		ids, parents, kinds, names = append(ids, id), append(parents, parent), append(kinds, n.kind), append(names, n.name)
		var version *string
		if n.kind == "file" {
			v := NewID()
			version = &v
			fileIDs, newVersions, oldVersions = append(fileIDs, id), append(newVersions, v), append(oldVersions, n.version)
			if n.id == source.id {
				copied.version = v
			}
		}
		versions = append(versions, version)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.nodes(id,parent_id,kind,name,current_version,drive_id,owner_id)
		SELECT ids.*, $6, $7 FROM unnest($1::uuid[],$2::uuid[],$3::text[],$4::text[],$5::uuid[]) ids`,
		ids, parents, kinds, names, versions, dest.drive, p.UserID); err != nil {
		return copied, fileops.FolderCopy{}, err
	}
	if len(fileIDs) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.versions(id,file_id,backend,object_key,mime)
			SELECT ids.version,ids.file,v.backend,v.object_key,v.mime
			FROM unnest($1::uuid[],$2::uuid[],$3::uuid[]) ids(version,file,source)
			JOIN oxi_go.versions v ON v.id=ids.source`, newVersions, fileIDs, oldVersions); err != nil {
			return copied, fileops.FolderCopy{}, err
		}
	}
	return copied, fileops.FolderCopy{RootID: copied.id, Folders: len(ids) - len(fileIDs), Files: len(fileIDs)}, nil
}
