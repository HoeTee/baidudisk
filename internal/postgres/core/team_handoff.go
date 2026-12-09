package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

// An employee offboarding hands a departing user's personal drive over to a
// colleague. The move runs under the exclusive policy fence the gate already
// holds, in the publication lock order: drive quota, then user quota, then
// nodes, then grants, then the operation log. The quota rows are locked
// through applyFileOpQuota, which sorts them by id, so two handoffs that share
// a drive cannot deadlock.

// handoffEvent is the fingerprinted semantics every operation event of one
// handoff carries.
type handoffEvent struct{ Handoff, Source, Target, Drive string }

func handoffRejected(p contract.Principal, q *team.Request, reason string) {
	slog.Info("asset handoff rejected", "target", "audit", "event", "team.handoff_rejected", "reason", reason,
		"operation", q.Operation, "caller_id", p.UserID, "source_user_id", q.ID, "target_user_id", q.Handoff.TargetUserID)
}

// handoffPersonalDrive resolves a user's default personal drive. An external
// account has none.
func handoffPersonalDrive(ctx context.Context, tx pgx.Tx, user string) (drive, root string, err error) {
	err = tx.QueryRow(ctx, `SELECT id,root_id FROM oxi_go.drives WHERE default_for=$1 AND kind='personal'`, user).Scan(&drive, &root)
	return
}

// handoffSource is the departing account's drive, telling an unknown account
// apart from one that simply owns no personal drive.
func handoffSource(ctx context.Context, tx pgx.Tx, p contract.Principal, q *team.Request) (drive, root string, err error) {
	if drive, root, err = handoffPersonalDrive(ctx, tx, q.ID); err == nil {
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", "", err
	}
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.users WHERE id=$1)`, q.ID).Scan(&exists); err != nil {
		return "", "", err
	}
	if !exists {
		return "", "", team.ErrMissing
	}
	handoffRejected(p, q, "no_personal_drive")
	return "", "", team.ErrHandoffDrive
}

// handoffRecipient admits only another active internal account, the only kind
// that owns a personal drive to receive the handoff.
func handoffRecipient(ctx context.Context, tx pgx.Tx, p contract.Principal, q *team.Request) (drive, root string, err error) {
	target := q.Handoff.TargetUserID
	var eligible bool
	err = tx.QueryRow(ctx, `SELECT active AND NOT external FROM oxi_go.users WHERE id=$1`, target).Scan(&eligible)
	if errors.Is(err, pgx.ErrNoRows) {
		handoffRejected(p, q, "target_not_found")
		return "", "", team.ErrMissing
	}
	if err != nil {
		return "", "", err
	}
	if target == q.ID || !eligible {
		handoffRejected(p, q, "target_ineligible")
		return "", "", team.ErrHandoffTarget
	}
	if drive, root, err = handoffPersonalDrive(ctx, tx, target); errors.Is(err, pgx.ErrNoRows) {
		handoffRejected(p, q, "target_ineligible")
		return "", "", team.ErrHandoffTarget
	}
	return
}

// handoffBytesFrom is the current-version size of every file in a drive. The
// trash is included: trashing does not release quota, only purging does.
const handoffBytesFrom = ` FROM oxi_go.nodes n JOIN oxi_go.versions v ON v.id=n.current_version
  JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key)
  WHERE n.drive_id=$1 AND n.parent_id IS NOT NULL`

// handoffMeasure counts what a handoff would move. The totals cover the whole
// drive; the trashed figures are the subset still in its trash.
func handoffMeasure(ctx context.Context, tx pgx.Tx, drive string) (preview team.HandoffSummary, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE kind='file' AND NOT trashed),count(*) FILTER (WHERE kind='folder' AND NOT trashed),
	  count(*) FILTER (WHERE kind='file' AND trashed),count(*) FILTER (WHERE kind='folder' AND trashed)
	  FROM oxi_go.nodes WHERE drive_id=$1 AND parent_id IS NOT NULL`, drive).
		Scan(&preview.FileCount, &preview.FolderCount, &preview.TrashedFileCount, &preview.TrashedFolderCount)
	if err != nil {
		return
	}
	preview.FileCount += preview.TrashedFileCount
	preview.FolderCount += preview.TrashedFolderCount
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(o.size) FILTER (WHERE NOT n.trashed),0)::bigint,
	  coalesce(sum(o.size) FILTER (WHERE n.trashed),0)::bigint`+handoffBytesFrom, drive).Scan(&preview.TotalBytes, &preview.TrashedBytes)
	preview.TotalBytes += preview.TrashedBytes
	return
}

// handoffOwnerCharges is what leaves each owner's personal counter. Every node
// changes hands to the recipient, so usage follows the nodes.
func handoffOwnerCharges(ctx context.Context, tx pgx.Tx, drive string) ([]fileOpCharge, error) {
	rows, err := tx.Query(ctx, `SELECT n.owner_id,sum(o.size)::bigint`+handoffBytesFrom+` GROUP BY n.owner_id`, drive)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (c fileOpCharge, err error) {
		err = r.Scan(&c.id, &c.delta)
		c.delta = -c.delta
		return
	})
}

// handoffSoleOwnerDrives lists the shared drives whose only permanent owner is
// the departing user, directly or through a group. Another active internal
// owner, however reached, takes the drive off the list.
func handoffSoleOwnerDrives(ctx context.Context, tx pgx.Tx, source string) ([]team.HandoffDrive, error) {
	rows, err := tx.Query(ctx, `SELECT d.id,d.name FROM oxi_go.drives d
	  JOIN oxi_go.grants g ON g.node_id=d.root_id AND g.level=3 AND g.expires_at IS NULL
	  WHERE d.kind='shared' AND (g.user_id=$1 OR EXISTS(SELECT FROM oxi_go.members m WHERE m.group_id=g.group_id AND m.user_id=$1))
	    AND NOT EXISTS (
	      SELECT FROM oxi_go.grants o JOIN oxi_go.users u ON u.active AND NOT u.external
	      WHERE o.node_id=d.root_id AND o.level=3 AND o.expires_at IS NULL AND u.id<>$1
	        AND (u.id=o.user_id OR EXISTS(SELECT FROM oxi_go.members m WHERE m.group_id=o.group_id AND m.user_id=u.id)))
	  ORDER BY d.id`, source)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]team.HandoffDrive{}, rows, func(r pgx.CollectableRow) (d team.HandoffDrive, err error) {
		err = r.Scan(&d.ID, &d.Name)
		return
	})
}

func teamHandoffPreview(ctx context.Context, tx pgx.Tx, p contract.Principal, q *team.Request) (any, error) {
	drive, _, err := handoffSource(ctx, tx, p, q)
	if err != nil {
		return nil, err
	}
	preview, err := handoffMeasure(ctx, tx, drive)
	if err != nil {
		return nil, err
	}
	preview.SourceUserID, preview.PersonalDriveID = q.ID, drive
	if preview.SoleOwnerSharedDrives, err = handoffSoleOwnerDrives(ctx, tx, q.ID); err != nil {
		return nil, err
	}
	if q.Handoff.TargetUserID == "" {
		return preview, nil
	}
	targetDrive, _, err := handoffRecipient(ctx, tx, p, q)
	if err != nil {
		return nil, err
	}
	// An upload is charged against both envelopes, so the smaller headroom is
	// what the recipient can actually receive.
	var remaining int64
	if err = tx.QueryRow(ctx, `SELECT least(d.quota-d.used,u.quota-u.used) FROM oxi_go.drive_quota d
	  JOIN oxi_go.user_quota u ON u.id=$2 WHERE d.id=$1`, targetDrive, q.Handoff.TargetUserID).Scan(&remaining); err != nil {
		return nil, err
	}
	enough := remaining >= preview.TotalBytes
	preview.TargetUserID, preview.TargetRemainingBytes, preview.QuotaSufficient = &q.Handoff.TargetUserID, &remaining, &enough
	return preview, nil
}

func teamHandoffExecute(ctx context.Context, tx pgx.Tx, p contract.Principal, q *team.Request) (any, error) {
	h := q.Handoff
	// The gate holds the fence exclusively, so a key found here belongs to a
	// handoff that already committed: return its record untouched.
	stored, err := handoffStored(ctx, tx, h.IdempotencyKey)
	if err == nil {
		if stored.SourceUserID != q.ID || stored.TargetUserID != h.TargetUserID {
			handoffRejected(p, q, "idempotency_key_conflict")
			return nil, team.ErrHandoffKey
		}
		stored.Replayed = true
		return stored, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	drive, sourceRoot, err := handoffSource(ctx, tx, p, q)
	if err != nil {
		return nil, err
	}
	targetDrive, targetRoot, err := handoffRecipient(ctx, tx, p, q)
	if err != nil {
		return nil, err
	}
	a, err := handoffMeasure(ctx, tx, drive)
	if err != nil {
		return nil, err
	}
	sole, err := handoffSoleOwnerDrives(ctx, tx, q.ID)
	if err != nil {
		return nil, err
	}
	var transfers []team.HandoffDrive
	if h.TransferSoleOwnerDrives {
		transfers = sole
	}
	if a.FileCount+a.FolderCount == 0 && len(transfers) == 0 {
		handoffRejected(p, q, "nothing_to_hand_off")
		return nil, team.ErrHandoffEmpty
	}
	owners, err := handoffOwnerCharges(ctx, tx, drive)
	if err != nil {
		return nil, err
	}
	net := make(map[string]int64, len(owners)+1)
	for _, charge := range owners {
		net[charge.id] += charge.delta
	}
	net[h.TargetUserID] += a.TotalBytes
	users := make([]fileOpCharge, 0, len(net))
	for id, delta := range net {
		users = append(users, fileOpCharge{id, delta})
	}
	if err := applyFileOpQuota(ctx, tx, []fileOpCharge{{drive, -a.TotalBytes}, {targetDrive, a.TotalBytes}}, users); err != nil {
		if errors.Is(err, upload.ErrQuota) {
			handoffRejected(p, q, "quota_exceeded")
		}
		return nil, err
	}
	if err := lockFileOpNodes(ctx, tx, []string{sourceRoot, targetRoot}); err != nil {
		return nil, err
	}
	handoffID, folderID, folderName := NewID(), "", ""
	if a.FileCount+a.FolderCount > 0 {
		var display string
		if err := tx.QueryRow(ctx, `SELECT coalesce(nullif(username,''),email) FROM oxi_go.users WHERE id=$1`, q.ID).Scan(&display); err != nil {
			return nil, err
		}
		if folderName, err = handoffFolderName(ctx, tx, targetRoot, display, time.Now().UTC()); err != nil {
			return nil, err
		}
		folderID = NewID()
		if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id) VALUES($1,$2,$3,'folder',$4,$5)`,
			folderID, targetDrive, targetRoot, folderName, h.TargetUserID); err != nil {
			return nil, err
		}
	}
	var created time.Time
	if err := tx.QueryRow(ctx, `INSERT INTO oxi_go.asset_handoffs(id,idempotency_key,source_user_id,target_user_id,handoff_folder_id,status,created_by)
	  VALUES($1,$2,$3,$4,nullif($5::text,'')::uuid,'running',$6) RETURNING created_at`,
		handoffID, h.IdempotencyKey, q.ID, h.TargetUserID, folderID, p.UserID).Scan(&created); err != nil {
		return nil, err
	}
	if folderID != "" {
		if err := handoffMove(ctx, tx, handoffID, drive, sourceRoot, targetDrive, folderID, h.TargetUserID, h.BatchSize); err != nil {
			return nil, err
		}
	}
	if err := handoffTransferDrives(ctx, tx, p, handoffID, transfers, q.ID, h.TargetUserID); err != nil {
		return nil, err
	}
	if folderID != "" {
		// One move event stands for the whole transfer: the handoff folder is
		// the container the content arrived in, and per-node events would
		// scale with the drive for no extra information.
		if err := recordOperation(ctx, tx, p.UserID, operations.Event{Action: operations.Moved, DriveID: &targetDrive,
			OperationID: operations.OperationID(handoffID), Target: operations.Target{Kind: operations.FolderTarget, ID: folderID, Name: &folderName},
			ParentAfterID: &targetRoot}, handoffEvent{handoffID, q.ID, h.TargetUserID, targetDrive}); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE oxi_go.asset_handoffs SET status='completed',transferred_files=$2,transferred_bytes=$3,transferred_drives=$4,
	  updated_at=statement_timestamp() WHERE id=$1`, handoffID, a.FileCount, a.TotalBytes, len(transfers)); err != nil {
		return nil, err
	}
	slog.Info("asset handoff completed", "target", "audit", "event", "team.asset_handoff", "handoff_id", handoffID, "caller_id", p.UserID,
		"source_user_id", q.ID, "target_user_id", h.TargetUserID, "handoff_folder_id", folderID, "transferred_files", a.FileCount,
		"transferred_bytes", a.TotalBytes, "transferred_drives", len(transfers))
	if transfers == nil {
		transfers = []team.HandoffDrive{}
	}
	return team.HandoffResult{ID: handoffID, SourceUserID: q.ID, TargetUserID: h.TargetUserID, HandoffFolderID: folderID, HandoffFolderName: folderName,
		Status: "completed", TransferredFiles: a.FileCount, TransferredBytes: a.TotalBytes, TransferredDrives: len(transfers), SharedDrives: transfers,
		CreatedAt: created.UTC()}, nil
}

func handoffStored(ctx context.Context, tx pgx.Tx, key string) (result team.HandoffResult, err error) {
	var created time.Time
	err = tx.QueryRow(ctx, `SELECT h.id,h.source_user_id,h.target_user_id,coalesce(h.handoff_folder_id::text,''),coalesce(n.name,''),
	  h.status,h.transferred_files,h.transferred_bytes,h.transferred_drives,h.created_at
	  FROM oxi_go.asset_handoffs h LEFT JOIN oxi_go.nodes n ON n.id=h.handoff_folder_id WHERE h.idempotency_key=$1`, key).
		Scan(&result.ID, &result.SourceUserID, &result.TargetUserID, &result.HandoffFolderID, &result.HandoffFolderName, &result.Status,
			&result.TransferredFiles, &result.TransferredBytes, &result.TransferredDrives, &created)
	result.CreatedAt, result.SharedDrives = created.UTC(), []team.HandoffDrive{}
	return
}

// handoffFolderName is the recipient-visible label: who left, and when. The
// display name is reduced to path-safe text first, because a user name may
// carry the separators NormalizeName refuses.
func handoffFolderName(ctx context.Context, tx pgx.Tx, parent, display string, now time.Time) (string, error) {
	display = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return '_'
		}
		return r
	}, display))
	for len(display) > 160 {
		_, size := utf8.DecodeLastRuneInString(display)
		display = display[:len(display)-size]
	}
	if display == "" {
		display = "user"
	}
	name, err := NormalizeName("Handoff - " + display + " - " + now.Format("2006-01-02 150405"))
	if err != nil {
		return "", err
	}
	return uniqueName(ctx, tx, parent, name, contract.KeepBoth)
}

// handoffMove rewrites the whole personal drive into the handoff folder, a
// few top-level items per statement. A statement always carries whole
// subtrees: the (parent_id, drive_id) foreign key is checked from both ends
// at the end of each statement, so a node can only move once its parent is on
// the far side and none of its children is left behind.
func handoffMove(ctx context.Context, tx pgx.Tx, id, drive, sourceRoot, targetDrive, folder, owner string, batch int) error {
	var after *string
	for {
		rows, err := tx.Query(ctx, `SELECT id FROM oxi_go.nodes WHERE parent_id=$1 AND ($2::uuid IS NULL OR id>$2) ORDER BY id LIMIT $3`,
			sourceRoot, after, batch)
		if err != nil {
			return err
		}
		roots, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(roots) == 0 {
			break
		}
		if _, err := tx.Exec(ctx, `WITH RECURSIVE tree AS (
		  SELECT id,TRUE AS top FROM oxi_go.nodes WHERE id=ANY($1::uuid[])
		  UNION ALL
		  SELECT n.id,FALSE FROM oxi_go.nodes n JOIN tree t ON n.parent_id=t.id)
		  UPDATE oxi_go.nodes n SET drive_id=$2,owner_id=$3,
		    parent_id=CASE WHEN tree.top THEN $4 ELSE n.parent_id END,
		    modified_at=CASE WHEN tree.top THEN statement_timestamp() ELSE n.modified_at END
		  FROM tree WHERE n.id=tree.id`, roots, targetDrive, owner, folder); err != nil {
			return err
		}
		last := roots[len(roots)-1]
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.asset_handoffs SET cursor=$2,updated_at=statement_timestamp() WHERE id=$1`, id, last); err != nil {
			return err
		}
		after = &last
	}
	// A job that skips work must never report success.
	var left int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM oxi_go.nodes WHERE drive_id=$1 AND parent_id IS NOT NULL`, drive).Scan(&left); err != nil {
		return err
	}
	if left != 0 {
		return fmt.Errorf("asset handoff left %d nodes behind", left)
	}
	return nil
}

// handoffTransferDrives makes the recipient a permanent owner of every drive
// the departing user was the sole owner of, then drops the departing user's
// own permanent grant. The recipient is in place first, so the sole-owner
// invariant never wavers. Ownership held through a group is left alone: the
// group is not this handoff's to edit.
func handoffTransferDrives(ctx context.Context, tx pgx.Tx, p contract.Principal, id string, drives []team.HandoffDrive, source, target string) error {
	for _, d := range drives {
		var root string
		if err := tx.QueryRow(ctx, `SELECT root_id FROM oxi_go.drives WHERE id=$1`, d.ID).Scan(&root); err != nil {
			return err
		}
		var locked string
		if err := tx.QueryRow(ctx, `SELECT id FROM oxi_go.nodes WHERE id=$1 FOR UPDATE`, root).Scan(&locked); err != nil {
			return err
		}
		grantID, err := teamPutGrant(ctx, tx, p, root, team.GrantInput{Subject: team.Subject{Type: "user", ID: target}, Role: "owner"}, 3)
		if err != nil {
			return err
		}
		var revoked string
		err = tx.QueryRow(ctx, `DELETE FROM oxi_go.grants WHERE node_id=$1 AND user_id=$2 AND level=3 AND expires_at IS NULL RETURNING id`, root, source).Scan(&revoked)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := teamCheckDriveOwner(ctx, tx, d.ID); err != nil {
			return err
		}
		event := operations.Event{Action: operations.GrantChanged, DriveID: &d.ID, OperationID: operations.OperationID(id),
			Target: operations.Target{Kind: operations.GrantTarget, ID: grantID}}
		if err := recordOperation(ctx, tx, p.UserID, event, handoffEvent{id, source, target, d.ID}); err != nil {
			return err
		}
		if revoked != "" {
			event.Action, event.Target.ID = operations.GrantRevoked, revoked
			if err := recordOperation(ctx, tx, p.UserID, event, handoffEvent{id, source, target, d.ID}); err != nil {
				return err
			}
		}
	}
	return nil
}
