package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type TeamStore struct {
	Store  Store
	Record func(context.Context, pgx.Tx, team.Change) error
}

var _ team.Backend = TeamStore{}

type teamPolicy struct {
	write, admin   bool
	sharing, files bool
}

var errTeamGrantRequired = errors.New("insufficient resource grant")

// errTeamAdminOnly marks a route whose admin test must read as an absent
// resource to a non-admin caller, never as a refusal that confirms it exists.
var errTeamAdminOnly = errors.New("server admin role required")

// errTeamForbidSharing marks a grant refused by the forbid_sharing policy of
// the target's drive.
var errTeamForbidSharing = errors.New("drive forbids sharing")

func policy(q team.Request) teamPolicy {
	switch q.Operation {
	case team.Users, team.UserDetail, team.Groups, team.GroupDetail, team.GroupMembers, team.Drives, team.PolicyDefaults, team.PolicyDrift,
		team.HandoffPreview:
		return teamPolicy{admin: true}
	case team.UserQuota, team.GroupCreate, team.GroupRename, team.GroupAdd, team.GroupRemove, team.GroupDelete,
		team.DriveCreate, team.DriveQuota, team.PolicyDefaultsSet, team.HandoffExecute:
		return teamPolicy{write: true, admin: true}
	case team.DriveMembers:
		return teamPolicy{admin: q.AdminDrive, sharing: !q.AdminDrive, files: !q.AdminDrive}
	case team.DriveMemberSet, team.DriveMemberRemove, team.DriveDelete:
		return teamPolicy{write: true, admin: q.AdminDrive, sharing: !q.AdminDrive && q.MemberCreate, files: !q.AdminDrive}
	case team.DrivePolicySet:
		// The admin test happens inside, where a refusal is a 404 rather
		// than the 403 the gate would give, so the drive cannot be enumerated.
		return teamPolicy{write: true, files: true}
	case team.GrantCreate, team.GrantSet, team.GrantRemove:
		return teamPolicy{write: true, sharing: true}
	case team.GrantList, team.GrantIncoming, team.GrantOutgoing, team.GroupSearch, team.Directory, team.UserProfile:
		return teamPolicy{sharing: true}
	default:
		return teamPolicy{}
	}
}

func (s TeamStore) Execute(ctx context.Context, p contract.Principal, q team.Request) (result any, err error) {
	gate := policy(q)
	err = pgx.BeginFunc(ctx, s.Store.Pool, func(tx pgx.Tx) error {
		role, err := s.Store.teamGate(ctx, tx, p, gate)
		if err != nil {
			return err
		}
		result, err = s.run(ctx, tx, p, role, &q)
		if err != nil || !gate.write || s.Record == nil || !q.Changed {
			return err
		}
		name := q.Group.Name
		if q.Operation == team.DriveCreate {
			name = &q.Drive.Name
		}
		return s.Record(ctx, tx, team.Change{
			Operation: q.Operation, Actor: p.UserID, Session: p.SessionID,
			Resource: changeResource(q), Subject: q.Grant.Subject, Role: q.Grant.Role, Quota: q.Quota,
			GrantID: q.GrantID, DriveID: q.DriveID, Expiry: q.Grant.Expiry.Time, Name: name,
		})
	})
	switch {
	case errors.Is(err, errTeamGrantRequired):
		teamDenied(p, q, "insufficient_grant")
		err = team.ErrMissing
	case errors.Is(err, errTeamAdminOnly):
		teamDenied(p, q, "admin_required")
		err = team.ErrMissing
	case errors.Is(err, pgx.ErrNoRows) || errors.Is(err, team.ErrMissing):
		teamDenied(p, q, "resource_not_visible")
		err = team.ErrMissing
	case errors.Is(err, team.ErrDenied) || errors.Is(err, ErrScope):
		teamDenied(p, q, "insufficient_role_or_scope")
		err = team.ErrDenied
	case errors.Is(err, identity.ErrPasswordPending):
		err = &team.Error{Status: 403, Code: "PasswordChangeRequired", Message: "Password change required"}
	case errors.Is(err, ErrSession):
		teamDenied(p, q, "session_not_live")
		err = upload.ErrUnauthenticated
	case errors.Is(err, team.ErrLastOwner):
		teamDenied(p, q, "last_owner")
	case errors.Is(err, team.ErrPersonal):
		teamDenied(p, q, "personal_drive_membership_fixed")
	case errors.Is(err, errTeamForbidSharing):
		teamDenied(p, q, "drive_forbids_sharing")
		err = team.ErrDenied
	case errors.Is(err, team.ErrUndeletable):
		teamDenied(p, q, "default_personal_drive")
	case errors.Is(err, team.ErrNotEmpty):
		teamDenied(p, q, "drive_not_empty")
	case errors.Is(err, team.ErrVirtual):
		teamDenied(p, q, "virtual_group")
	}
	return
}

func changeResource(q team.Request) team.Resource {
	switch q.Operation {
	case team.UserQuota:
		return team.Resource{Type: "user", ID: q.ID}
	case team.GroupCreate, team.GroupRename, team.GroupAdd, team.GroupRemove:
		return team.Resource{Type: "group", ID: q.ID}
	case team.DriveCreate, team.DriveQuota:
		return team.Resource{Type: "drive", ID: q.ID}
	}
	return q.Grant.Resource
}

func teamDenied(p contract.Principal, q team.Request, reason string) {
	id := q.Grant.Resource.ID
	if id == "" {
		id = q.ID
	}
	attrs := []any{"target", "audit", "event", "team.access_rejected", "reason", reason, "operation", q.Operation, "caller_id", p.UserID, "session_id", p.SessionID, "resource_id", id, "subject_id", q.Grant.Subject.ID}
	if q.Operation == team.GrantRemove {
		attrs = append(attrs, "grant_id", q.ID)
	}
	slog.Info("team authorization denied", attrs...)
}

func (s Store) teamGate(ctx context.Context, tx pgx.Tx, p contract.Principal, gate teamPolicy) (string, error) {
	var sessionUntil, accessUntil time.Time
	var scopes []string
	var locked bool
	var role string
	var live, internal bool
	err := tx.QueryRow(ctx, `SELECT expires_at,access_expires_at,scopes FROM oxi_go.sessions
  WHERE id=$1 AND user_id=$2 AND NOT revoked FOR SHARE`, p.SessionID, p.UserID).Scan(&sessionUntil, &accessUntil, &scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrSession
	}
	if err != nil {
		return "", err
	}
	// The session precedes the fence everywhere. A policy write must acquire
	// the exclusive fence directly, since two lock upgrades can deadlock.
	fence := "SELECT singleton FROM oxi_go.policy_fence FOR SHARE"
	if gate.write {
		fence = "SELECT singleton FROM oxi_go.policy_fence FOR UPDATE"
	}
	if err := tx.QueryRow(ctx, fence).Scan(&locked); err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `SELECT role,active AND NOT external,
  least($2::timestamptz,$3::timestamptz)>statement_timestamp()
  FROM oxi_go.users WHERE id=$1`, p.UserID, sessionUntil, accessUntil).Scan(&role, &internal, &live)
	if err != nil {
		return "", err
	}
	if !live {
		return "", ErrSession
	}
	if !internal || p.Kind != contract.InternalUser || gate.admin && !teamAdmin(role) {
		return "", ErrScope
	}
	if s.BrowserIdentity {
		if err := s.requireLiveSource(ctx, tx, p); err != nil {
			return "", err
		}
		if err := s.RequireIdentityPasswordChanged(ctx, tx, p); err != nil {
			return "", err
		}
		access := ":ro"
		if gate.write {
			access = ":rw"
		}
		for _, scope := range []struct {
			area     string
			required bool
		}{
			{"admin", gate.admin}, {"files", gate.files}, {"sharing", gate.sharing},
		} {
			if scope.required && (!identityScope(scopes, scope.area+access) || !identityScope(p.Scopes, scope.area+access)) {
				return "", ErrScope
			}
		}
		return role, nil
	}
	for _, scope := range scopes {
		if scope == "files:rw" || !gate.write && scope == "files:ro" {
			return role, nil
		}
	}
	return "", ErrScope
}

func (s Store) RequireServerAdmin(ctx context.Context, tx pgx.Tx, p contract.Principal) error {
	_, err := s.teamGate(ctx, tx, p, teamPolicy{admin: true})
	return err
}

func teamAdmin(role string) bool { return role == "owner" || role == "admin" }

func (s TeamStore) run(ctx context.Context, tx pgx.Tx, p contract.Principal, role string, q *team.Request) (any, error) {
	switch q.Operation {
	case team.Users, team.UserDetail, team.UserProfile, team.Directory:
		return teamUsers(ctx, tx, p, q)
	case team.UserQuota, team.DriveQuota:
		return teamQuota(ctx, tx, p, role, q)
	case team.Groups, team.GroupSearch, team.GroupDetail, team.GroupCreate, team.GroupRename, team.GroupMembers, team.GroupAdd, team.GroupRemove, team.GroupDelete:
		return teamGroups(ctx, tx, p, teamAdmin(role), q)
	case team.Drives:
		return s.teamAllDrives(ctx, tx, p)
	case team.DriveCreate:
		return s.teamCreateDrive(ctx, tx, p, q)
	case team.DriveDelete, team.DrivePolicySet, team.PolicyDefaults, team.PolicyDefaultsSet, team.PolicyDrift:
		return s.teamPolicies(ctx, tx, p, role, q)
	case team.DriveMembers, team.DriveMemberSet, team.DriveMemberRemove, team.GrantList, team.GrantCreate, team.GrantSet, team.GrantRemove:
		return teamGrants(ctx, tx, p, q)
	case team.GrantIncoming, team.GrantOutgoing:
		return s.teamGrantResources(ctx, tx, p, q)
	case team.HandoffPreview:
		return teamHandoffPreview(ctx, tx, p, q)
	case team.HandoffExecute:
		return teamHandoffExecute(ctx, tx, p, q)
	default:
		return nil, team.ErrInvalid
	}
}

func teamRows(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]json.RawMessage, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]json.RawMessage{}, rows, pgx.RowTo[json.RawMessage])
}

func teamJSON(ctx context.Context, tx pgx.Tx, query string, args ...any) (json.RawMessage, error) {
	var result json.RawMessage
	err := tx.QueryRow(ctx, query, args...).Scan(&result)
	return result, err
}

func teamUnique(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return &team.Error{Status: 409, Code: "name_conflict", Message: "Name already in use"}
	}
	return err
}

const teamFullUser = `json_build_object(
 'user',json_build_object('id',u.id,'username',u.username,'email',u.email,'role',u.role,'is_external',u.external),
 'active',u.active,'has_password',NOT u.external,'storage_used_bytes',q.used,
 'created_at',u.created_at,'updated_at',u.created_at,'opaque_registered',false,'opaque_migrated',false,
 'storage_quota_bytes',CASE q.quota WHEN 9007199254740991 THEN 0 ELSE q.quota END)`

func teamUsers(ctx context.Context, tx pgx.Tx, p contract.Principal, q *team.Request) (any, error) {
	switch q.Operation {
	case team.Users:
		var total int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM oxi_go.users`).Scan(&total); err != nil {
			return nil, err
		}
		items, err := teamRows(ctx, tx, `SELECT `+teamFullUser+` FROM oxi_go.users u JOIN oxi_go.user_quota q USING(id)
   ORDER BY lower(u.username),u.id LIMIT $1 OFFSET $2`, q.Page.Limit, q.Page.Offset)
		return map[string]any{"users": items, "total": total, "limit": q.Page.Limit, "offset": q.Page.Offset}, err
	case team.UserDetail:
		return teamJSON(ctx, tx, `SELECT `+teamFullUser+` FROM oxi_go.users u JOIN oxi_go.user_quota q USING(id) WHERE u.id=$1`, q.ID)
	case team.UserProfile:
		return teamJSON(ctx, tx, `SELECT json_build_object('id',id,'username',username,'email',email,'image',NULL,'is_external',external,'role',role)
   FROM oxi_go.users WHERE id=$1 AND active AND NOT external`, q.ID)
	case team.Directory:
		return teamRows(ctx, tx, `SELECT json_build_object('id',id,'uid',id::text,'address_book_id','system',
    'full_name',coalesce(username,''),'email',json_build_array(json_build_object('email',email,'is_primary',true,'type','work')),
    'phone','[]'::json,'address','[]'::json,'etag',id::text,
    'created_at',created_at,'updated_at',created_at)
   FROM oxi_go.users
   WHERE active AND NOT external AND ($1 OR id<>$2)
     AND ($3='%%' OR lower(username) LIKE lower($3) OR lower(email) LIKE lower($3))
   ORDER BY lower(username),id LIMIT $4 OFFSET $5`, q.Page.IncludeSelf, p.UserID, teamSubstring(q.Page.Query), q.Page.Limit, q.Page.Offset)
	default:
		return nil, team.ErrInvalid
	}
}

var teamLikeEscaper = strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_")

func teamSubstring(s string) string {
	return "%" + teamLikeEscaper.Replace(s) + "%"
}

const teamUnlimited int64 = (1 << 53) - 1
const teamDefaultDriveQuota int64 = 10 << 30

func teamQuota(ctx context.Context, tx pgx.Tx, p contract.Principal, role string, q *team.Request) (any, error) {
	switch q.Operation {
	case team.UserQuota:
		if q.Quota == nil || *q.Quota < 0 || *q.Quota >= teamUnlimited {
			return nil, team.ErrInvalid
		}
		var targetRole string
		if err := tx.QueryRow(ctx, `SELECT role FROM oxi_go.users WHERE id=$1`, q.ID).Scan(&targetRole); err != nil {
			return nil, err
		}
		if role != "owner" && teamAdmin(targetRole) && q.ID != string(p.UserID) {
			return nil, team.ErrDenied
		}
		limit := teamQuotaLimit(*q.Quota)
		// Keep the personal-drive envelope and the per-user counter in the same
		// lock order used at upload publication.
		drives, err := tx.Exec(ctx, `UPDATE oxi_go.drive_quota SET quota=$2 WHERE quota<>$2 AND id IN
   (SELECT id FROM oxi_go.drives WHERE default_for=$1 AND kind='personal')`, q.ID, limit)
		if err != nil {
			return nil, err
		}
		users, err := tx.Exec(ctx, `UPDATE oxi_go.user_quota SET quota=$2 WHERE id=$1 AND quota<>$2`, q.ID, limit)
		q.Changed = drives.RowsAffected()+users.RowsAffected() > 0
		return map[string]any{"message": "User quota updated", "quota_bytes": q.Quota}, err
	case team.DriveQuota:
		if q.Quota != nil && *q.Quota >= teamUnlimited {
			return nil, team.ErrInvalid
		}
		var kind string
		if err := tx.QueryRow(ctx, `SELECT kind FROM oxi_go.drives WHERE id=$1`, q.ID).Scan(&kind); err != nil {
			return nil, err
		}
		if kind != "shared" {
			return nil, &team.Error{Status: 400, Code: "personal_drive_quota", Message: "Change the personal drive quota through its owner"}
		}
		if q.Quota != nil && *q.Quota <= 0 {
			q.Quota = nil
		}
		limit := teamUnlimited
		if q.Quota != nil {
			limit = *q.Quota
		}
		rows, err := tx.Exec(ctx, `UPDATE oxi_go.drive_quota SET quota=$2 WHERE id=$1 AND quota<>$2`, q.ID, limit)
		q.Changed = rows.RowsAffected() > 0
		return map[string]any{"quota_bytes": q.Quota}, err
	}
	return nil, team.ErrInvalid
}

func teamQuotaLimit(limit int64) int64 {
	if limit <= 0 {
		return teamUnlimited
	}
	return limit
}

func teamName(raw string) (string, error) {
	name, err := NormalizeName(strings.TrimSpace(raw))
	if err != nil {
		return "", team.ErrInvalid
	}
	return name, nil
}
