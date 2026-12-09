package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/jackc/pgx/v5"
)

func (s TeamStore) teamDriveJSON() string {
	return `json_build_object('id',d.id,'kind',d.kind,'name',d.name,'root_folder_id',d.root_id,
 'default_for_user',d.default_for,'used_bytes',q.used,'quota_bytes',nullif(q.quota,9007199254740991),
 'policies',` + s.Store.drivePolicyJSON("false") + `,
 'caller_role',CASE oxi_go.permission(d.root_id,$1,d.id,false) WHEN 3 THEN 'owner' WHEN 2 THEN 'editor' WHEN 1 THEN 'viewer' END,
 'created_at',d.created_at,'updated_at',d.created_at)`
}

func (s TeamStore) teamDriveRelation() string {
	return ` FROM oxi_go.drives d JOIN oxi_go.drive_quota q ON q.id=d.id ` + s.Store.drivePolicyBag()
}

func (s TeamStore) teamAllDrives(ctx context.Context, tx pgx.Tx, p contract.Principal) (any, error) {
	return teamRows(ctx, tx, `SELECT `+s.teamDriveJSON()+s.teamDriveRelation()+` ORDER BY d.kind,d.name,d.id`, p.UserID)
}

func (s TeamStore) teamCreateDrive(ctx context.Context, tx pgx.Tx, p contract.Principal, q *team.Request) (any, error) {
	if q.Drive.Kind == "personal" {
		return nil, &team.Error{Status: 501, Code: "not_implemented", Message: "Secondary personal drives are unavailable"}
	}
	if q.Drive.Kind != "shared" {
		return nil, team.ErrInvalid
	}
	name, err := teamName(q.Drive.Name)
	if err != nil {
		return nil, err
	}
	limit := teamDefaultDriveQuota
	if q.Drive.Quota != nil {
		if *q.Drive.Quota >= teamUnlimited {
			return nil, team.ErrInvalid
		}
		limit = teamQuotaLimit(*q.Drive.Quota)
	}
	if err := teamSubject(ctx, tx, q.Drive.Owner); err != nil {
		return nil, err
	}
	q.ID = NewID()
	root := NewID()
	if _, err = tx.Exec(ctx, `INSERT INTO oxi_go.drives(id,root_id,name,kind) VALUES($1,$2,$3,'shared')`, q.ID, root, name); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO oxi_go.nodes(id,drive_id,kind,name,owner_id) VALUES($1,$2,'folder',$3,$4)`, root, q.ID, name, p.UserID); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO oxi_go.drive_quota(id,quota) VALUES($1,$2)`, q.ID, limit); err != nil {
		return nil, err
	}
	q.Grant = team.GrantInput{Subject: q.Drive.Owner, Resource: team.Resource{Type: "drive", ID: q.ID}, Role: "owner"}
	q.Quota = q.Drive.Quota
	if _, err = teamPutGrant(ctx, tx, p, root, q.Grant, 3); err != nil {
		return nil, err
	}
	if err = teamCheckDriveOwner(ctx, tx, q.ID); err != nil {
		return nil, err
	}
	q.Changed = true
	q.Drive.Name = name
	return teamJSON(ctx, tx, `SELECT `+s.teamDriveJSON()+s.teamDriveRelation()+` WHERE d.id=$2`, p.UserID, q.ID)
}

type teamTarget struct {
	node, drive, driveKind string
}

// A drive's membership is stored at its root and participates in the same
// ancestor cascade as a grant on any other folder.
func teamTargetFor(ctx context.Context, tx pgx.Tx, p contract.Principal, r team.Resource, minimum int, bypass bool) (t teamTarget, err error) {
	if r.Type == "drive" {
		err = tx.QueryRow(ctx, `SELECT root_id,id,kind FROM oxi_go.drives WHERE id=$1`, r.ID).Scan(&t.node, &t.drive, &t.driveKind)
	} else {
		err = tx.QueryRow(ctx, `SELECT n.id,n.drive_id,d.kind FROM oxi_go.nodes n JOIN oxi_go.drives d ON d.id=n.drive_id
    WHERE n.id=$1 AND n.kind=$2 AND n.parent_id IS NOT NULL AND NOT n.trashed`, r.ID, r.Type).Scan(&t.node, &t.drive, &t.driveKind)
	}
	if err != nil || bypass {
		return t, err
	}
	var level int
	if err := tx.QueryRow(ctx, `SELECT oxi_go.permission($1,$2,$3,false)`, t.node, p.UserID, t.drive).Scan(&level); err != nil {
		return t, err
	}
	if level < minimum {
		return t, errTeamGrantRequired
	}
	return t, nil
}

func teamGrants(ctx context.Context, tx pgx.Tx, p contract.Principal, q *team.Request) (any, error) {
	var granter string
	if q.Operation == team.GrantRemove {
		err := tx.QueryRow(ctx, `SELECT CASE WHEN n.parent_id IS NULL THEN 'drive' ELSE n.kind END,
   CASE WHEN n.parent_id IS NULL THEN n.drive_id ELSE n.id END,
   CASE WHEN g.user_id IS NULL THEN 'group' ELSE 'user' END,coalesce(g.user_id,g.group_id),coalesce(g.granted_by::text,'')
   FROM oxi_go.grants g JOIN oxi_go.nodes n ON n.id=g.node_id WHERE g.id=$1`, q.ID).
			Scan(&q.Grant.Resource.Type, &q.Grant.Resource.ID, &q.Grant.Subject.Type, &q.Grant.Subject.ID, &granter)
		if err != nil {
			return nil, err
		}
	}
	if q.Operation == team.DriveMembers {
		q.Grant.Resource = team.Resource{Type: "drive", ID: q.ID}
	}
	minimum := 3
	if q.Operation == team.DriveMembers {
		minimum = 1
	}
	isDrive := q.Grant.Resource.Type == "drive"
	mayRevokeOwnGrant := q.Operation == team.GrantRemove && !isDrive && granter == string(p.UserID)
	adminMemberOperation := q.AdminDrive && (q.Operation == team.DriveMembers || q.Operation == team.DriveMemberSet || q.Operation == team.DriveMemberRemove)
	target, err := teamTargetFor(ctx, tx, p, q.Grant.Resource, minimum, adminMemberOperation || mayRevokeOwnGrant)
	if err != nil {
		return nil, err
	}

	switch q.Operation {
	case team.DriveMembers, team.GrantList:
		return teamListGrants(ctx, tx, target.node, q.Grant.Resource)
	}
	if isDrive && target.driveKind == "personal" {
		return nil, team.ErrPersonal
	}
	// Enforcement is creation-time: a drive that forbids sharing takes no new
	// per-resource grant, while grants already in place keep working.
	if q.Operation == team.GrantCreate && !isDrive {
		var forbidden bool
		if err := tx.QueryRow(ctx, `SELECT coalesce((to_jsonb(d)->'policy_effective'->>'forbid_sharing')::boolean,false)
		  FROM oxi_go.drives d WHERE d.id=$1`, target.drive).Scan(&forbidden); err != nil {
			return nil, err
		}
		if forbidden {
			return nil, errTeamForbidSharing
		}
	}
	q.DriveID = target.drive
	var result any
	switch q.Operation {
	case team.DriveMemberRemove, team.GrantRemove:
		subject := q.Grant.Subject
		err := tx.QueryRow(ctx, `DELETE FROM oxi_go.grants WHERE node_id=$1
   AND (($2='user' AND user_id=$3) OR ($2='group' AND group_id=$3)) RETURNING id`, target.node, subject.Type, subject.ID).Scan(&q.GrantID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		q.Changed = err == nil
	case team.DriveMemberSet, team.GrantCreate, team.GrantSet:
		level := teamGrantLevel(q.Grant.Role)
		if level == 0 {
			return nil, team.ErrInvalid
		}
		if err := teamSubject(ctx, tx, q.Grant.Subject); err != nil {
			return nil, err
		}
		err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM oxi_go.grants WHERE node_id=$1
		  AND (($2='user' AND user_id=$3) OR ($2='group' AND group_id=$3))
		  AND level=$4 AND expires_at IS NOT DISTINCT FROM $5 AND granted_by IS NOT NULL)`,
			target.node, q.Grant.Subject.Type, q.Grant.Subject.ID, level, q.Grant.Expiry.Time).Scan(&q.Changed)
		if err != nil {
			return nil, err
		}
		grantID, err := teamPutGrant(ctx, tx, p, target.node, q.Grant, level)
		if err != nil {
			return nil, err
		}
		q.GrantID = grantID
		if q.Operation == team.GrantSet {
			result, err = teamListGrants(ctx, tx, target.node, q.Grant.Resource)
		} else {
			var grant team.Grant
			grant, err = scanTeamGrant(tx.QueryRow(ctx, `SELECT `+teamGrantColumns+teamGrantRelation+` WHERE g.id=$1`, grantID), q.Grant.Resource)
			result = grant
			if q.Operation == team.GrantCreate {
				result = map[string]any{"grants": []team.Grant{grant}, "notification": map[string]any{"total_recipients": 0, "outcomes": []any{}}}
			}
		}
		if err != nil {
			return nil, err
		}
	}
	if isDrive {
		if err := teamCheckDriveOwner(ctx, tx, target.drive); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func teamSubject(ctx context.Context, tx pgx.Tx, subject team.Subject) error {
	var exists bool
	var err error
	switch subject.Type {
	case "user":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.users WHERE id=$1 AND active AND NOT external)`, subject.ID).Scan(&exists)
	case "group":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.groups WHERE id=$1)`, subject.ID).Scan(&exists)
	default:
		return team.ErrInvalid
	}
	if err == nil && !exists {
		return team.ErrMissing
	}
	return err
}

func teamGrantLevel(role string) int {
	switch role {
	case "viewer":
		return 1
	case "editor":
		return 2
	case "owner":
		return 3
	}
	return 0
}

func teamPutGrant(ctx context.Context, tx pgx.Tx, p contract.Principal, node string, g team.GrantInput, level int) (id string, err error) {
	var userID, groupID *string
	key := "user_id"
	if g.Subject.Type == "user" {
		userID = &g.Subject.ID
	} else {
		key = "group_id"
		groupID = &g.Subject.ID
	}
	err = tx.QueryRow(ctx, `INSERT INTO oxi_go.grants(id,node_id,user_id,group_id,level,expires_at,granted_by)
  SELECT $1,$2,$3,$4,$5,$6,$7 WHERE $6::timestamptz IS NULL OR $6>statement_timestamp()
  ON CONFLICT (node_id,`+key+`) WHERE `+key+` IS NOT NULL DO UPDATE SET
    level=excluded.level,expires_at=excluded.expires_at,
    granted_at=CASE WHEN (grants.level,grants.expires_at) IS DISTINCT FROM (excluded.level,excluded.expires_at)
       THEN statement_timestamp() ELSE grants.granted_at END,
    granted_by=CASE WHEN (grants.level,grants.expires_at) IS DISTINCT FROM (excluded.level,excluded.expires_at)
       THEN excluded.granted_by ELSE coalesce(grants.granted_by,excluded.granted_by) END
  RETURNING id`, NewID(), node, userID, groupID, level, g.Expiry.Time, p.UserID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = &team.Error{Status: 400, Code: "invalid_expiry", Message: "Expiry must be in the future"}
	}
	return
}

const teamGrantColumns = `g.id,CASE WHEN g.user_id IS NULL THEN 'group' ELSE 'user' END,coalesce(g.user_id,g.group_id),
 CASE g.level WHEN 3 THEN 'owner' WHEN 2 THEN 'editor' ELSE 'viewer' END,
 g.expires_at,g.granted_at,coalesce(g.granted_by,n.owner_id)`
const teamGrantRelation = ` FROM oxi_go.grants g JOIN oxi_go.nodes n ON n.id=g.node_id`

func scanTeamGrant(row pgx.Row, resource team.Resource) (g team.Grant, err error) {
	g.Resource = resource
	err = row.Scan(&g.ID, &g.Subject.Type, &g.Subject.ID, &g.Role, &g.ExpiresAt, &g.GrantedAt, &g.GrantedBy)
	g.GrantedAt = g.GrantedAt.UTC()
	if g.ExpiresAt != nil {
		utc := g.ExpiresAt.UTC()
		g.ExpiresAt = &utc
	}
	return
}

func teamListGrants(ctx context.Context, tx pgx.Tx, node string, resource team.Resource) ([]team.Grant, error) {
	rows, err := tx.Query(ctx, `SELECT `+teamGrantColumns+teamGrantRelation+` WHERE g.node_id=$1 ORDER BY g.granted_at,g.id`, node)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]team.Grant{}, rows, func(row pgx.CollectableRow) (team.Grant, error) { return scanTeamGrant(row, resource) })
}

const teamOwnerPredicate = `EXISTS (
 SELECT FROM oxi_go.grants g
 WHERE g.node_id=d.root_id AND g.level=3 AND g.expires_at IS NULL
 AND EXISTS(SELECT FROM oxi_go.users u WHERE u.active AND NOT u.external AND (
   u.id=g.user_id OR EXISTS(SELECT FROM oxi_go.members m WHERE m.group_id=g.group_id AND m.user_id=u.id)
 ))
)`

func teamCheckDriveOwner(ctx context.Context, tx pgx.Tx, id string) error {
	var owned bool
	err := tx.QueryRow(ctx, `SELECT `+teamOwnerPredicate+` FROM oxi_go.drives d WHERE d.id=$1`, id).Scan(&owned)
	if err == nil && !owned {
		return team.ErrLastOwner
	}
	return err
}

// teamEffectivePolicy is the policy in force on a drive row aliased d: the
// materialized bag with the column-backed knobs laid over it, because a
// column written by hand is still what enforcement reads.
const teamEffectivePolicy = `oxi_go.resolve_drive_policy(d.policy_effective,d.forbid_public_links,
 d.require_public_link_password,d.max_public_link_days,d.writable)`

func (s TeamStore) teamPolicies(ctx context.Context, tx pgx.Tx, p contract.Principal, role string, q *team.Request) (any, error) {
	switch q.Operation {
	case team.DriveDelete:
		return nil, s.teamDeleteDrive(ctx, tx, p, q)
	case team.DrivePolicySet:
		return s.teamUpdatePolicies(ctx, tx, p, teamAdmin(role), q)
	case team.PolicyDefaults:
		defaults, err := teamPolicyDefaults(ctx, tx, q.Kind)
		return defaults, err
	case team.PolicyDefaultsSet:
		return s.teamSetPolicyDefaults(ctx, tx, p, q)
	case team.PolicyDrift:
		return teamPolicyDrift(ctx, tx)
	}
	return nil, team.ErrInvalid
}

// teamDeleteDrive removes an empty shared drive together with its root,
// quota row and grants, in the transaction that recorded the operation.
// Lock order follows upload publication once the gate holds the fence:
// drive quota, then the root node.
func (s TeamStore) teamDeleteDrive(ctx context.Context, tx pgx.Tx, p contract.Principal, q *team.Request) error {
	if !q.AdminDrive {
		// An owner deletes their own drive; anyone else sees it as absent.
		if _, err := teamTargetFor(ctx, tx, p, team.Resource{Type: "drive", ID: q.ID}, 3, false); err != nil {
			return err
		}
	}
	var personal bool
	var name, root string
	err := tx.QueryRow(ctx, `SELECT kind<>'shared' OR default_for IS NOT NULL,name,root_id FROM oxi_go.drives WHERE id=$1`, q.ID).
		Scan(&personal, &name, &root)
	if errors.Is(err, pgx.ErrNoRows) {
		return team.ErrMissing
	}
	if err != nil {
		return err
	}
	if personal {
		return team.ErrUndeletable
	}
	var locked string
	if err := tx.QueryRow(ctx, `SELECT id FROM oxi_go.drive_quota WHERE id=$1 FOR UPDATE`, q.ID).Scan(&locked); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM oxi_go.nodes WHERE id=$1 FOR UPDATE`, root).Scan(&locked); err != nil {
		return err
	}
	// Counted under the locks, trashed rows included: purging them is the
	// trash's job, and it is what releases their objects.
	var occupied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.nodes WHERE drive_id=$1 AND id<>$2)`, q.ID, root).Scan(&occupied); err != nil {
		return err
	}
	if occupied {
		return team.ErrNotEmpty
	}
	for _, statement := range []struct{ query, id string }{
		{`DELETE FROM oxi_go.grants WHERE node_id=$1`, root},
		{`DELETE FROM oxi_go.nodes WHERE id=$1 AND parent_id IS NULL`, root},
		{`DELETE FROM oxi_go.drive_quota WHERE id=$1`, q.ID},
		{`DELETE FROM oxi_go.drives WHERE id=$1`, q.ID},
	} {
		if _, err := tx.Exec(ctx, statement.query, statement.id); err != nil {
			return err
		}
	}
	if err := recordOperation(ctx, tx, p.UserID, operations.Event{
		Action: operations.DriveDeleted, DriveID: &q.ID, OperationID: operations.OperationID(NewID()),
		Target: operations.Target{Kind: operations.DriveTarget, ID: q.ID, Name: &name},
	}, q.ID); err != nil {
		return err
	}
	event := "drive.deleted"
	if q.AdminDrive {
		event = "drive.deleted_via_admin"
	}
	slog.Info("drive deleted", "target", "audit", "event", event, "drive_id", q.ID, "name", name, "caller_id", p.UserID)
	return nil
}

// teamUpdatePolicies merges an admin's partial policy patch into a drive's
// override bag. A knob sent as null drops the drive's override, so the drive
// inherits its kind's default again; the column-backed knobs follow by
// trigger. The response is the policy in force afterwards.
func (s TeamStore) teamUpdatePolicies(ctx context.Context, tx pgx.Tx, p contract.Principal, admin bool, q *team.Request) (any, error) {
	if !admin {
		return nil, errTeamAdminOnly
	}
	if q.Policies == nil {
		q.Policies = team.PolicyBag{}
	}
	set, err := json.Marshal(q.Policies)
	if err != nil {
		return nil, err
	}
	removed := append([]string{}, q.Remove...)
	var raw []byte
	err = tx.QueryRow(ctx, `UPDATE oxi_go.drives d SET policy_overrides=(d.policy_overrides-$2::text[])||$3::jsonb
	  WHERE d.id=$1 RETURNING `+teamEffectivePolicy, q.ID, removed, set).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, team.ErrMissing
	}
	if err != nil {
		return nil, err
	}
	effective := team.ReadPolicies(team.DecodePolicyBag(raw))
	slog.Info("drive policies updated", "target", "audit", "event", "drive.policy_changed", "drive_id", q.ID, "caller_id", p.UserID,
		"forbid_sharing", effective.ForbidSharing, "forbid_external_sharing", effective.ForbidExternalSharing,
		"forbid_public_links", effective.ForbidPublicLinks, "forbid_cross_drive_move", effective.ForbidCrossDriveMove,
		"forbid_owner_role_change", effective.ForbidOwnerRoleChange, "include_in_photo_index", effective.IncludeInPhotoIndex,
		"include_in_music_index", effective.IncludeInMusicIndex, "read_only", effective.ReadOnly,
		"max_public_link_days", effective.MaxPublicLinkDays, "require_public_link_password", effective.RequirePublicLinkPassword)
	return effective, nil
}

// teamPolicyDefaults is the typed view of a kind's default bag. No row means
// no defaults, which is today's all-permissive posture.
func teamPolicyDefaults(ctx context.Context, tx pgx.Tx, kind string) (team.DrivePolicies, error) {
	if err := team.ValidateDriveKind(kind); err != nil {
		return team.DrivePolicies{}, err
	}
	raw, err := teamJSON(ctx, tx, `SELECT policies FROM oxi_go.drive_policy_defaults WHERE kind=$1`, kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return team.DrivePolicies{}, nil
	}
	if err != nil {
		return team.DrivePolicies{}, err
	}
	return team.ReadPolicies(team.DecodePolicyBag(raw)), nil
}

// teamSetPolicyDefaults replaces the default bag of a kind. A default is a
// complete statement of posture, so nothing is merged. With dry_run the bag
// is validated exactly as a real write and only its impact is returned.
func (s TeamStore) teamSetPolicyDefaults(ctx context.Context, tx pgx.Tx, p contract.Principal, q *team.Request) (any, error) {
	if err := team.ValidateDefaults(q.Kind, q.Policies); err != nil {
		return nil, err
	}
	candidate := team.ReadPolicies(q.Policies)
	if q.DryRun {
		current, err := teamPolicyDefaults(ctx, tx, q.Kind)
		if err != nil {
			return nil, err
		}
		drives, err := teamPolicyDrives(ctx, tx, q.Kind, false)
		return team.PreviewDefaults(q.Kind, candidate, current, drives), err
	}
	if q.Policies == nil {
		q.Policies = team.PolicyBag{}
	}
	bag, err := json.Marshal(q.Policies)
	if err != nil {
		return nil, err
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `INSERT INTO oxi_go.drive_policy_defaults(kind,policies,updated_by,updated_at)
	  VALUES($1,$2::jsonb,$3,statement_timestamp())
	  ON CONFLICT (kind) DO UPDATE SET policies=EXCLUDED.policies,updated_by=EXCLUDED.updated_by,updated_at=statement_timestamp()
	  RETURNING policies`, q.Kind, bag, p.UserID).Scan(&raw); err != nil {
		return nil, err
	}
	effective := team.ReadPolicies(team.DecodePolicyBag(raw))
	slog.Info("drive policy defaults updated", "target", "audit", "event", "drive.policy_defaults_changed", "kind", q.Kind,
		"caller_id", p.UserID, "forbid_sharing", effective.ForbidSharing, "forbid_external_sharing", effective.ForbidExternalSharing,
		"forbid_public_links", effective.ForbidPublicLinks, "forbid_cross_drive_move", effective.ForbidCrossDriveMove,
		"forbid_owner_role_change", effective.ForbidOwnerRoleChange, "include_in_photo_index", effective.IncludeInPhotoIndex,
		"include_in_music_index", effective.IncludeInMusicIndex, "max_public_link_days", effective.MaxPublicLinkDays,
		"require_public_link_password", effective.RequirePublicLinkPassword)
	return effective, nil
}

// teamPolicyDrift lists, live and across both kinds, the drives whose policy
// in force is laxer than their kind's default.
func teamPolicyDrift(ctx context.Context, tx pgx.Tx) (any, error) {
	drift := []team.WeakerDrive{}
	for _, kind := range team.DriveKinds {
		target, err := teamPolicyDefaults(ctx, tx, kind)
		if err != nil {
			return nil, err
		}
		drives, err := teamPolicyDrives(ctx, tx, kind, true)
		if err != nil {
			return nil, err
		}
		drift = append(drift, team.Drift(kind, target, drives)...)
	}
	return drift, nil
}

// teamPolicyDrives reads the drives of a kind. With effective set, each row
// carries the policy in force on it; a preview resolves that itself from the
// candidate default.
func teamPolicyDrives(ctx context.Context, tx pgx.Tx, kind string, effective bool) ([]team.PolicyDriveState, error) {
	columns := `d.id,d.name,d.policy_overrides`
	if effective {
		columns += `,` + teamEffectivePolicy
	}
	rows, err := tx.Query(ctx, `SELECT `+columns+` FROM oxi_go.drives d WHERE d.kind=$1 ORDER BY d.id`, kind)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]team.PolicyDriveState{}, rows, func(row pgx.CollectableRow) (state team.PolicyDriveState, err error) {
		var overrides, inForce []byte
		targets := []any{&state.ID, &state.Name, &overrides}
		if effective {
			targets = append(targets, &inForce)
		}
		if err = row.Scan(targets...); err != nil {
			return
		}
		state.Overrides = team.DecodePolicyBag(overrides)
		state.Effective = team.ReadPolicies(team.DecodePolicyBag(inForce))
		return
	})
}
