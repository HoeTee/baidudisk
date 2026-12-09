package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/fileops"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	pgsharing "github.com/AtalayaLabs/OxiCloud/internal/postgres/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// One save copies at most this many nodes, nested at most this deep under
// the saved root, so a request never walks an unbounded tree.
const (
	shareSaveNodes = 2000
	shareSaveDepth = 32
)

// ShareSave copies a public link's item into a signed-in caller's folder.
// The nodes and versions are new rows over the issuer's existing objects:
// no bytes move, and the caller's quota is charged as a full logical copy.
type ShareSave struct {
	Catalog SharingCatalog
}

type saveSeat struct {
	session, link string
}

// Save resolves the ring seat holding the token, then runs the copy in one
// transaction. The lookup only shapes the request and answers the refusals a
// visitor can read from the link alone; the transaction re-verifies the link
// under the policy fence before anything is written.
func (s ShareSave) Save(ctx context.Context, p contract.Principal, visit sharing.Visit, token, key string, input sharing.SaveInput) (result sharing.SaveResult, created bool, err error) {
	if !operations.ValidID(key) || !input.Valid() || !operations.ValidID(visit.BrowserID) {
		return result, false, sharing.ErrInvalid
	}
	slices.Sort(input.ItemIDs)
	input.ItemIDs = slices.Compact(input.ItemIDs)
	seat, err := s.saveSeat(ctx, token, visit)
	if err != nil {
		return result, false, err
	}
	err = pgx.BeginFunc(ctx, s.Catalog.Pool, func(tx pgx.Tx) error {
		result, created, err = s.save(ctx, tx, p, sharing.Principal(seat.session), seat.link, key, input)
		return err
	})
	return result, created, saveError(err)
}

// saveSeat finds the live visit of this token in the ring. A browser without
// one reads the same not-found as a stranger, whatever the token is; a
// holder sees that a collection box, a preview-only link or an expired one
// has nothing to save.
func (s ShareSave) saveSeat(ctx context.Context, token string, visit sharing.Visit) (saveSeat, error) {
	var seat saveSeat
	var mode string
	var preview, expired bool
	err := s.Catalog.Pool.QueryRow(ctx, `SELECT v.id::text,l.id::text,l.mode,l.preview_only,
	  coalesce(l.expires_at<=clock_timestamp(),false) FROM oxi_go.public_visits v
	  JOIN oxi_go.public_links l ON l.id=v.link_id
	  WHERE l.token=$1 AND l.revoked_at IS NULL AND v.browser_id=$2 AND v.id=ANY($3::uuid[])
	  AND v.password_revision=l.password_revision AND v.expires_at>clock_timestamp()`,
		token, visit.BrowserID, visit.SessionIDs).Scan(&seat.session, &seat.link, &mode, &preview, &expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return seat, sharing.ErrMissing
	}
	if err != nil {
		return seat, err
	}
	switch {
	case mode == sharing.ModeUploadOnly || preview:
		return seat, sharing.ErrDenied
	case expired:
		return seat, sharing.ErrExpired
	}
	return seat, nil
}

// save runs under the publication lock order: the caller's session, then the
// exclusive policy fence, then the link row, quota accounts, node rows and
// object generations. The fence makes this the only writer, so the tree read
// before the locks cannot change underneath the copy.
func (s ShareSave) save(ctx context.Context, tx pgx.Tx, p, visitor contract.Principal, linkID, key string, input sharing.SaveInput) (sharing.SaveResult, bool, error) {
	var result sharing.SaveResult
	if _, err := s.Catalog.teamGate(ctx, tx, p, teamPolicy{write: true, files: true}); err != nil {
		return result, false, err
	}
	if replay, found, err := saveReplay(ctx, tx, p.UserID, linkID, key, savePayload(input)); err != nil || found {
		return replay, false, err
	}
	if _, _, err := s.Catalog.Links.LiveUpload(ctx, tx, visitor); err == nil {
		return result, false, sharing.ErrDenied
	}
	link, err := s.Catalog.Links.Live(ctx, tx, visitor, false)
	if err != nil {
		return result, false, saveLinkError(ctx, tx, link, err)
	}
	if link.PreviewOnly {
		return result, false, sharing.ErrDenied
	}
	dest, err := require(ctx, tx, p, input.TargetFolderID, "folder", writeLevel, false)
	if err != nil {
		return result, false, err
	}
	roots, err := saveRoots(ctx, tx, link, input.ItemIDs)
	if err != nil {
		return result, false, err
	}
	groups, err := shareSaveTree(ctx, tx, roots)
	if err != nil {
		return result, false, err
	}
	if len(groups) != len(roots) {
		return result, false, sharing.ErrMissing
	}
	// Every walked row is a copy that pays quota; the locks need each node once.
	var copies []string
	distinct := map[string]bool{}
	for _, group := range groups {
		for _, n := range group {
			copies = append(copies, n.id)
			distinct[n.id] = true
		}
	}
	ids := slices.Sorted(maps.Keys(distinct))
	if slices.Contains(ids, dest.id) {
		return result, false, fileops.ErrCycle
	}
	used, err := shareSaveBytes(ctx, tx, copies)
	if err != nil {
		return result, false, err
	}
	if err := applyFileOpQuota(ctx, tx, []fileOpCharge{{dest.drive, used}}, []fileOpCharge{{string(p.UserID), used}}); err != nil {
		return result, false, err
	}
	if err := lockFileOpNodes(ctx, tx, slices.Concat(ids, []string{dest.id})); err != nil {
		return result, false, err
	}
	if err := lockFileOpObjects(ctx, tx, ids, true); err != nil {
		return result, false, err
	}
	// The locks above may have waited on another writer: read the caller's
	// authority and the destination grant again before writing.
	if _, err := s.Catalog.teamGate(ctx, tx, p, teamPolicy{write: true, files: true}); err != nil {
		return result, false, err
	}
	if _, err := require(ctx, tx, p, dest.id, "folder", writeLevel, false); err != nil {
		return result, false, err
	}
	result = sharing.SaveResult{TargetFolderID: dest.id, TargetDriveID: dest.drive, Items: []sharing.SavedItem{}}
	for _, root := range roots {
		item, err := s.insertSave(ctx, tx, p, dest, key, groups[root])
		if err != nil {
			return sharing.SaveResult{}, false, err
		}
		result.Items = append(result.Items, item)
	}
	result.SavedCount = len(result.Items)
	_, err = tx.Exec(ctx, `INSERT INTO oxi_go.file_copy_receipts
		(actor_id,request_key,source_id,destination_id,copied_id,result) VALUES($1,$2,$3,$4,$5,$6)`,
		p.UserID, key, linkID, dest.id, result.Items[0].ID, saveReceipt{Payload: savePayload(input), Result: result})
	return result, err == nil, err
}

// saveRoots resolves what to copy: the link's own item, or a selection that
// must be live, inside the shared folder and still readable to its issuer.
func saveRoots(ctx context.Context, tx pgx.Tx, link pgsharing.LinkRow, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return []string{link.Target.ID}, nil
	}
	rows, err := tx.Query(ctx, `SELECT id,kind FROM oxi_go.nodes WHERE id=ANY($1::uuid[]) AND drive_id=$2 AND NOT trashed`, ids, link.Drive)
	if err != nil {
		return nil, err
	}
	var files, folders []string
	found := map[string]bool{}
	err = func() error {
		defer rows.Close()
		for rows.Next() {
			var id, kind string
			if err := rows.Scan(&id, &kind); err != nil {
				return err
			}
			found[id] = true
			if kind == "file" {
				files = append(files, id)
			} else {
				folders = append(folders, id)
			}
		}
		return rows.Err()
	}()
	if err != nil {
		return nil, err
	}
	if len(found) != len(ids) {
		return nil, sharing.ErrMissing
	}
	for _, selection := range []struct {
		ids  []string
		kind string
	}{{files, "file"}, {folders, "folder"}} {
		if err := sharedNodes(ctx, tx, link, selection.ids, selection.kind, true); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

type saveNode struct {
	id, parent, kind, name, version string
	depth                           int
}

type saveRow struct {
	root string
	saveNode
}

// shareSaveTree walks the live subtree of every root with a depth column, so
// one bounded read decides both the node and the depth limit. A node reached
// from two selected roots, a folder and a file inside it, is one row per
// root: each root is copied whole, so the file lands twice.
func shareSaveTree(ctx context.Context, tx pgx.Tx, roots []string) (map[string][]saveNode, error) {
	rows, err := tx.Query(ctx, `WITH RECURSIVE tree(root,id,parent_id,depth) AS (
	  SELECT id,id,parent_id,0 FROM oxi_go.nodes WHERE id=ANY($1::uuid[]) AND NOT trashed
	  UNION ALL
	  SELECT t.root,n.id,n.parent_id,t.depth+1 FROM tree t JOIN oxi_go.nodes n ON n.parent_id=t.id WHERE NOT n.trashed
	) SELECT t.root,n.id,n.parent_id,n.kind,n.name,coalesce(n.current_version::text,''),t.depth
	  FROM tree t JOIN oxi_go.nodes n ON n.id=t.id LIMIT $2`, roots, shareSaveNodes+1)
	if err != nil {
		return nil, err
	}
	walked, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row saveRow, err error) {
		err = r.Scan(&row.root, &row.id, &row.parent, &row.kind, &row.name, &row.version, &row.depth)
		return
	})
	if err != nil {
		return nil, err
	}
	if len(walked) > shareSaveNodes || slices.ContainsFunc(walked, func(row saveRow) bool { return row.depth > shareSaveDepth }) {
		return nil, fileops.ErrTooLarge
	}
	groups := make(map[string][]saveNode, len(roots))
	for _, row := range walked {
		groups[row.root] = append(groups[row.root], row.saveNode)
	}
	return groups, nil
}

// shareSaveBytes is the logical size of the copies. Every walked row pays,
// so a file reached through two selected roots is charged twice.
func shareSaveBytes(ctx context.Context, tx pgx.Tx, copies []string) (used int64, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(o.size),0)::bigint FROM unnest($1::uuid[]) copied(id)
	  JOIN oxi_go.nodes n ON n.id=copied.id
	  JOIN oxi_go.versions v ON v.id=n.current_version
	  JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key)`, copies).Scan(&used)
	return
}

// insertSave writes one root and its subtree under dest through the
// ordinary copy insert. Only the root takes a keep-both name: its children
// land in a folder nobody else writes to.
func (s ShareSave) insertSave(ctx context.Context, tx pgx.Tx, p contract.Principal, dest node, key string, group []saveNode) (sharing.SavedItem, error) {
	at := slices.IndexFunc(group, func(n saveNode) bool { return n.depth == 0 })
	if at < 0 {
		return sharing.SavedItem{}, ErrMissing
	}
	source := node{id: group[at].id, parent: group[at].parent, kind: group[at].kind, name: group[at].name}
	name, err := uniqueName(ctx, tx, dest.id, source.name, contract.KeepBoth)
	if err != nil {
		return sharing.SavedItem{}, err
	}
	source.name = name
	subtree := make([]fileOpTreeNode, 0, len(group))
	for _, n := range group {
		child := fileOpTreeNode{id: n.id, parent: n.parent, kind: n.kind, name: n.name, version: n.version}
		if n.id == source.id {
			child.name = name
		}
		subtree = append(subtree, child)
	}
	copied, _, err := insertFileOpCopy(ctx, tx, p, source, dest, subtree)
	if err != nil {
		return sharing.SavedItem{}, err
	}
	if err := fileOpEvent(ctx, tx, p, operations.Copied, copied, source.parent, dest.id, key); err != nil {
		return sharing.SavedItem{}, err
	}
	return sharing.SavedItem{ID: copied.id, Name: copied.name, Type: copied.kind}, nil
}

// saveReceipt keeps the outcome of a save under the caller, key and link,
// with the payload it answered, so a retry returns the same copies.
type saveReceipt struct {
	Payload string             `json:"payload"`
	Result  sharing.SaveResult `json:"result"`
}

// savePayload is the canonical fingerprint of a request: the destination and
// the sorted selection, independent of the order the caller listed them in.
func savePayload(input sharing.SaveInput) string {
	raw, _ := json.Marshal(struct {
		Target string   `json:"target_folder_id"`
		Items  []string `json:"item_ids"`
	}{input.TargetFolderID, input.ItemIDs})
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func saveReplay(ctx context.Context, tx pgx.Tx, actor contract.UserID, link, key, payload string) (sharing.SaveResult, bool, error) {
	var result sharing.SaveResult
	var raw json.RawMessage
	err := tx.QueryRow(ctx, `SELECT result FROM oxi_go.file_copy_receipts
		WHERE actor_id=$1 AND request_key=$2 AND source_id=$3`, actor, key, link).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, false, nil
	}
	if err != nil {
		return result, false, err
	}
	var receipt saveReceipt
	if json.Unmarshal(raw, &receipt) != nil || receipt.Payload != payload {
		return result, false, sharing.ErrSaveConflict
	}
	return receipt.Result, true, nil
}

// saveLinkError tells an expired link apart from a missing one: the link
// store answers both with not-found, and the page shows 410 for expiry.
func saveLinkError(ctx context.Context, tx pgx.Tx, link pgsharing.LinkRow, err error) error {
	if errors.Is(err, sharing.ErrMissing) && link.ID != "" && link.Expires != nil {
		var expired bool
		if dbErr := tx.QueryRow(ctx, `SELECT $1::timestamptz<=clock_timestamp()`, link.Expires).Scan(&expired); dbErr == nil && expired {
			return sharing.ErrExpired
		}
	}
	return err
}

// saveError maps the catalog's sentinels onto the sharing API's.
func saveError(err error) error {
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrSession):
		return download.ErrUnauthenticated
	case errors.Is(err, ErrScope), errors.Is(err, ErrDenied):
		return sharing.ErrDenied
	case errors.Is(err, ErrMissing):
		return sharing.ErrMissing
	case errors.Is(err, identity.ErrPasswordPending):
		return download.ErrPasswordPending
	case errors.Is(err, fileops.ErrTooLarge):
		return sharing.ErrLimit
	case errors.Is(err, fileops.ErrCycle):
		return sharing.ErrCycle
	case errors.Is(err, upload.ErrQuota):
		return sharing.ErrQuota
	case errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "oxi_live_slot":
		return upload.ErrNameConflict
	}
	return err
}
