package core_test

import (
	"crypto/sha256"
	"net/http"
	"strings"
	"testing"

	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/jackc/pgx/v5"
)

// personalDrive provisions a default personal drive for a seeded user the way
// account creation does; the fixture's user helper leaves it out.
func personalDrive(f pr2, user string) (drive, root string) {
	f.t.Helper()
	drive, root = core.NewID(), core.NewID()
	must(f.t, pgx.BeginFunc(f.t.Context(), f.pool, func(tx pgx.Tx) error {
		for _, write := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO oxi_go.drives(id,root_id,name,kind,default_for) VALUES($1,$2,'Personal','personal',$3)`, []any{drive, root, user}},
			{`INSERT INTO oxi_go.nodes(id,drive_id,kind,name,owner_id) VALUES($1,$2,'folder','Personal',$3)`, []any{root, drive, user}},
			{`INSERT INTO oxi_go.grants(id,node_id,user_id,level) VALUES($1,$2,$3,3)`, []any{core.NewID(), root, user}},
			{`INSERT INTO oxi_go.drive_quota(id) VALUES($1)`, []any{drive}},
		} {
			if _, err := tx.Exec(f.t.Context(), write.sql, write.args...); err != nil {
				return err
			}
		}
		return nil
	}))
	return
}

// sizedFile is the fixture's file with an explicit object size, so quota can
// be asserted rather than counted in ones.
func sizedFile(f pr2, parent, drive, name, owner string, size int64) string {
	f.t.Helper()
	version, key, id := core.NewID(), core.NewID(), core.NewID()
	digest := sha256.Sum256([]byte(name))
	f.exec(`INSERT INTO oxi_go.objects(backend,key,size,sha256) VALUES($1,$2,$3,$4)`, objectstore.Backend, key, size, digest[:])
	must(f.t, pgx.BeginFunc(f.t.Context(), f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(f.t.Context(), `INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id,current_version) VALUES($1,$2,$3,'file',$4,$5,$6)`, id, drive, parent, name, owner, version); err != nil {
			return err
		}
		_, err := tx.Exec(f.t.Context(), `INSERT INTO oxi_go.versions(id,file_id,backend,object_key,mime) VALUES($1,$2,$3,$4,$5)`, version, id, objectstore.Backend, key, "application/octet-stream")
		return err
	}))
	return id
}

type handoffDriveDTO struct{ ID, Name string }

type handoffSummaryDTO struct {
	SourceUserID          string            `json:"source_user_id"`
	PersonalDriveID       string            `json:"personal_drive_id"`
	FileCount             int64             `json:"file_count"`
	FolderCount           int64             `json:"folder_count"`
	TotalBytes            int64             `json:"total_bytes"`
	TrashedFileCount      int64             `json:"trashed_file_count"`
	TrashedFolderCount    int64             `json:"trashed_folder_count"`
	TrashedBytes          int64             `json:"trashed_bytes"`
	SoleOwnerSharedDrives []handoffDriveDTO `json:"sole_owner_shared_drives"`
	TargetUserID          *string           `json:"target_user_id"`
	TargetRemainingBytes  *int64            `json:"target_remaining_bytes"`
	QuotaSufficient       *bool             `json:"quota_sufficient"`
}

type handoffResultDTO struct {
	ID                string            `json:"id"`
	SourceUserID      string            `json:"source_user_id"`
	TargetUserID      string            `json:"target_user_id"`
	HandoffFolderID   string            `json:"handoff_folder_id"`
	HandoffFolderName string            `json:"handoff_folder_name"`
	Status            string            `json:"status"`
	TransferredFiles  int64             `json:"transferred_files"`
	TransferredBytes  int64             `json:"transferred_bytes"`
	TransferredDrives int               `json:"transferred_drives"`
	SharedDrives      []handoffDriveDTO `json:"shared_drives"`
	Replayed          bool              `json:"replayed"`
}

// TestAssetHandoff pins the offboarding handoff. The preview reports the whole
// personal drive, trash included, and the shared drives the departing user owns
// alone. The execution moves every node, both quota envelopes and the sole
// ownerships in one transaction, refuses an over-quota recipient without
// touching anything, and answers a repeated key with the stored result instead
// of moving anything again.
func TestAssetHandoff(t *testing.T) {
	f := pr2Start(t)
	admin := f.setup("handoff-admin")
	source := f.user("handoff-departing")
	target := f.user("handoff-recipient")
	member := f.user("handoff-bystander")
	sourceDrive, sourceRoot := personalDrive(f, source)
	targetDrive, targetRoot := personalDrive(f, target)
	preview, execute := "/api/admin/users/"+source+"/handoff/preview", "/api/admin/users/"+source+"/handoff"
	toTarget := map[string]any{"target_user_id": target}

	// The departing tree: a nested folder, a loose file, a trashed file, and
	// a file an editor uploaded into a folder shared with them.
	projects := f.folder(sourceRoot, sourceDrive, "Projects", source)
	year := f.folder(projects, sourceDrive, "2026", source)
	sizedFile(f, year, sourceDrive, "plan.bin", source, 20)
	sizedFile(f, sourceRoot, sourceDrive, "notes.bin", source, 30)
	old := sizedFile(f, sourceRoot, sourceDrive, "old.bin", source, 40)
	f.trash(old, true)
	editor := f.folder(sourceRoot, sourceDrive, "Editor drop", source)
	f.grant(editor, "user", member, 2, source, nil)
	theirs := sizedFile(f, editor, sourceDrive, "theirs.bin", member, 5)
	f.exec(`UPDATE oxi_go.drive_quota SET used=95 WHERE id=$1`, sourceDrive)
	f.exec(`UPDATE oxi_go.user_quota SET used=90 WHERE id=$1`, source)
	f.exec(`UPDATE oxi_go.user_quota SET used=5 WHERE id=$1`, member)
	// Shared drives: one owned alone, one co-owned, one owned by someone else.
	sole, soleRoot := f.drive("Sole", source)
	_, coRoot := f.drive("Co-owned", source)
	f.grant(coRoot, "user", member, 3, member, nil)
	f.drive("Theirs", member)

	summary := func(body any) handoffSummaryDTO {
		return decode[handoffSummaryDTO](t, admin.call(http.MethodPost, preview, body, http.StatusOK, ""))
	}
	s := summary(map[string]any{})
	if s.SourceUserID != source || s.PersonalDriveID != sourceDrive || s.FileCount != 4 || s.FolderCount != 3 || s.TotalBytes != 95 ||
		s.TrashedFileCount != 1 || s.TrashedFolderCount != 0 || s.TrashedBytes != 40 || s.TargetUserID != nil || s.QuotaSufficient != nil {
		t.Fatalf("preview = %+v", s)
	}
	if len(s.SoleOwnerSharedDrives) != 1 || s.SoleOwnerSharedDrives[0].ID != sole || s.SoleOwnerSharedDrives[0].Name != "Sole" {
		t.Fatalf("sole-owner drives = %+v", s.SoleOwnerSharedDrives)
	}
	if s = summary(toTarget); s.TargetUserID == nil || *s.TargetUserID != target || s.QuotaSufficient == nil || !*s.QuotaSufficient ||
		s.TargetRemainingBytes == nil || *s.TargetRemainingBytes <= 95 {
		t.Fatalf("preview with recipient = %+v", s)
	}
	admin.call(http.MethodPost, preview, map[string]any{"target_user_id": source}, http.StatusConflict, `"handoff_target_unavailable"`)
	admin.call(http.MethodPost, preview, map[string]any{"target_user_id": member}, http.StatusConflict, `"handoff_target_unavailable"`)
	admin.call(http.MethodPost, preview, map[string]any{"target_user_id": "10000000-0000-4000-8000-00000000ffff"}, http.StatusNotFound, `"not_found"`)
	admin.call(http.MethodPost, preview, map[string]any{"target_user_id": "nope"}, http.StatusBadRequest, `"invalid_request"`)
	admin.call(http.MethodPost, "/api/admin/users/"+member+"/handoff/preview", map[string]any{}, http.StatusConflict, `"handoff_no_personal_drive"`)
	admin.call(http.MethodPost, "/api/admin/users/10000000-0000-4000-8000-00000000ffff/handoff",
		map[string]any{"target_user_id": target, "idempotency_key": "k"}, http.StatusNotFound, `"not_found"`)
	// A non-admin reaches neither route.
	bystander := f.login("handoff-bystander")
	bystander.call(http.MethodPost, preview, toTarget, http.StatusForbidden, `"forbidden"`)
	bystander.call(http.MethodPost, execute, map[string]any{"target_user_id": target, "idempotency_key": "k"}, http.StatusForbidden, `"forbidden"`)

	// A recipient without headroom is refused before anything moves: the
	// drive envelope and the personal counter are both checked.
	f.exec(`UPDATE oxi_go.drive_quota SET quota=50 WHERE id=$1`, targetDrive)
	f.exec(`UPDATE oxi_go.user_quota SET quota=50 WHERE id=$1`, target)
	if s = summary(toTarget); s.QuotaSufficient == nil || *s.QuotaSufficient || s.TargetRemainingBytes == nil || *s.TargetRemainingBytes != 50 {
		t.Fatalf("preview with a tight quota = %+v", s)
	}
	body := map[string]any{"target_user_id": target, "idempotency_key": "handoff-" + core.NewID(), "batch_size": 2}
	admin.call(http.MethodPost, execute, body, http.StatusInsufficientStorage, `"quota_exceeded"`)
	if f.count(`SELECT count(*) FROM oxi_go.nodes WHERE drive_id=$1`, sourceDrive) != 8 || f.count(`SELECT count(*) FROM oxi_go.asset_handoffs`) != 0 ||
		f.one(`SELECT used::text FROM oxi_go.drive_quota WHERE id=$1`, sourceDrive) != "95" || f.one(`SELECT used::text FROM oxi_go.user_quota WHERE id=$1`, member) != "5" {
		t.Fatal("refused handoff changed the source tree, a quota or the record table")
	}
	if !f.audit.contains(`"event":"team.handoff_rejected"`, `"reason":"quota_exceeded"`, `"source_user_id":"`+source+`"`) {
		t.Fatal("refused handoff emitted no audit line")
	}

	f.exec(`UPDATE oxi_go.drive_quota SET quota=1073741824 WHERE id=$1`, targetDrive)
	f.exec(`UPDATE oxi_go.user_quota SET quota=1073741824 WHERE id=$1`, target)
	// Two top-level items per statement, so the move runs several statements
	// and each one has to carry its subtrees whole.
	result := decode[handoffResultDTO](t, admin.call(http.MethodPost, execute, body, http.StatusOK, ""))
	if result.SourceUserID != source || result.TargetUserID != target || result.Status != "completed" || result.TransferredFiles != 4 ||
		result.TransferredBytes != 95 || result.TransferredDrives != 1 || result.Replayed || result.HandoffFolderID == "" ||
		!strings.HasPrefix(result.HandoffFolderName, "Handoff - handoff-departing - ") || len(result.SharedDrives) != 1 || result.SharedDrives[0].ID != sole {
		t.Fatalf("handoff = %+v", result)
	}
	folder := result.HandoffFolderID
	if f.count(`SELECT count(*) FROM oxi_go.nodes WHERE drive_id=$1`, sourceDrive) != 1 ||
		f.count(`SELECT count(*) FROM oxi_go.nodes WHERE drive_id=$1 AND parent_id IS NOT NULL AND owner_id=$2`, targetDrive, target) != 8 {
		t.Fatal("handoff left nodes behind or did not hand them to the recipient")
	}
	for node, want := range map[string]string{
		folder: targetRoot + "/false", projects: folder + "/false", year: projects + "/false", old: folder + "/true",
	} {
		if got := f.one(`SELECT parent_id::text||'/'||trashed::text FROM oxi_go.nodes WHERE id=$1`, node); got != want {
			t.Fatalf("node %s sits at %s, want %s", node, got, want)
		}
	}
	if f.one(`SELECT owner_id FROM oxi_go.nodes WHERE id=$1`, theirs) != target {
		t.Fatal("an editor's upload kept its old owner")
	}
	// Quota follows the bytes on both envelopes and for every owner.
	for _, check := range []struct{ table, id, want string }{
		{"drive_quota", sourceDrive, "0"}, {"drive_quota", targetDrive, "95"},
		{"user_quota", source, "0"}, {"user_quota", member, "0"}, {"user_quota", target, "95"},
	} {
		if got := f.one(`SELECT used::text FROM oxi_go.`+check.table+` WHERE id=$1`, check.id); got != check.want {
			t.Fatalf("%s %s used = %s, want %s", check.table, check.id, got, check.want)
		}
	}
	// The bystander's grant survived the move; the sole ownership changed
	// hands while the co-owned drive stayed as it was.
	if f.count(`SELECT count(*) FROM oxi_go.grants WHERE node_id=$1 AND user_id=$2 AND level=2`, editor, member) != 1 {
		t.Fatal("the handoff dropped a grant on the moved tree")
	}
	for _, check := range []struct{ root, actor, want string }{
		{soleRoot, target, "3"}, {soleRoot, source, "0"}, {coRoot, source, "3"}, {coRoot, target, "0"},
	} {
		if got := f.one(`SELECT oxi_go.permission($1,$2,$3,false)::text`, check.root, check.actor, sole); got != check.want {
			t.Fatalf("permission on %s for %s = %s, want %s", check.root, check.actor, got, check.want)
		}
	}
	if f.count(`SELECT count(*) FROM oxi_go.grants WHERE node_id=$1 AND user_id=$2`, soleRoot, source) != 0 {
		t.Fatal("the departing user kept a grant on the handed-over drive")
	}
	if got := f.one(`SELECT status||'/'||transferred_files::text||'/'||transferred_bytes::text||'/'||transferred_drives::text||'/'||(cursor IS NOT NULL)::text||'/'||created_by::text
	  FROM oxi_go.asset_handoffs WHERE id=$1`, result.ID); got != "completed/4/95/1/true/"+admin.id {
		t.Fatalf("handoff record = %s", got)
	}
	if f.count(`SELECT count(*) FROM oxi_go.operation_events WHERE operation_id=$1 AND actor_id=$2`, result.ID, admin.id) != 3 ||
		f.count(`SELECT count(*) FROM oxi_go.operation_events WHERE action='moved' AND target_kind='folder' AND target_id=$1 AND drive_id=$2 AND parent_after_id=$3 AND parent_before_id IS NULL`,
			folder, targetDrive, targetRoot) != 1 ||
		f.count(`SELECT count(*) FROM oxi_go.operation_events WHERE action='grant_changed' AND drive_id=$1 AND operation_id=$2`, sole, result.ID) != 1 ||
		f.count(`SELECT count(*) FROM oxi_go.operation_events WHERE action='grant_revoked' AND drive_id=$1 AND operation_id=$2`, sole, result.ID) != 1 {
		t.Fatal("handoff recorded the wrong operation events")
	}
	if !f.audit.contains(`"event":"team.asset_handoff"`, `"handoff_id":"`+result.ID+`"`, `"transferred_files":4`, `"transferred_drives":1`) {
		t.Fatal("handoff emitted no audit line")
	}

	// The same key again is the stored result: no second folder, no second
	// charge, no second event.
	events := f.count(`SELECT count(*) FROM oxi_go.operation_events`)
	replay := decode[handoffResultDTO](t, admin.call(http.MethodPost, execute, body, http.StatusOK, ""))
	if !replay.Replayed || replay.ID != result.ID || replay.HandoffFolderID != folder || replay.TransferredBytes != 95 || replay.TransferredDrives != 1 {
		t.Fatalf("replay = %+v", replay)
	}
	if f.count(`SELECT count(*) FROM oxi_go.nodes WHERE parent_id=$1`, targetRoot) != 1 || f.count(`SELECT count(*) FROM oxi_go.operation_events`) != events ||
		f.count(`SELECT count(*) FROM oxi_go.asset_handoffs`) != 1 || f.one(`SELECT used::text FROM oxi_go.drive_quota WHERE id=$1`, targetDrive) != "95" {
		t.Fatal("replayed handoff duplicated work")
	}
	admin.call(http.MethodPost, execute, map[string]any{"target_user_id": admin.id, "idempotency_key": body["idempotency_key"]},
		http.StatusConflict, `"idempotency_key_conflict"`)
	admin.call(http.MethodPost, "/api/admin/users/"+member+"/handoff", map[string]any{"target_user_id": target, "idempotency_key": body["idempotency_key"]},
		http.StatusConflict, `"idempotency_key_conflict"`)
	admin.call(http.MethodPost, execute, map[string]any{"target_user_id": target, "idempotency_key": "handoff-" + core.NewID()},
		http.StatusConflict, `"handoff_empty"`)

	// The drive handover can be declined: the files move, the ownership stays.
	second := f.user("handoff-second")
	secondDrive, secondRoot := personalDrive(f, second)
	sizedFile(f, secondRoot, secondDrive, "keep.bin", second, 7)
	f.exec(`UPDATE oxi_go.drive_quota SET used=7 WHERE id=$1`, secondDrive)
	f.exec(`UPDATE oxi_go.user_quota SET used=7 WHERE id=$1`, second)
	secondSole, secondSoleRoot := f.drive("Second sole", second)
	kept := decode[handoffResultDTO](t, admin.call(http.MethodPost, "/api/admin/users/"+second+"/handoff",
		map[string]any{"target_user_id": target, "idempotency_key": "handoff-" + core.NewID(), "transfer_sole_owner_drives": false}, http.StatusOK, ""))
	if kept.TransferredFiles != 1 || kept.TransferredBytes != 7 || kept.TransferredDrives != 0 || len(kept.SharedDrives) != 0 {
		t.Fatalf("declined handover = %+v", kept)
	}
	if f.one(`SELECT oxi_go.permission($1,$2,$3,false)::text`, secondSoleRoot, second, secondSole) != "3" ||
		f.count(`SELECT count(*) FROM oxi_go.grants WHERE node_id=$1 AND user_id=$2 AND level=3`, secondSoleRoot, target) != 0 ||
		f.one(`SELECT used::text FROM oxi_go.drive_quota WHERE id=$1`, targetDrive) != "102" {
		t.Fatal("declined handover changed an ownership or miscounted the bytes")
	}
}
