package core

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/jackc/pgx/v5"
)

const teamGroupCount = `(SELECT count(*) FROM oxi_go.team_direct_members WHERE group_id=g.id)
 + (SELECT count(*) FROM oxi_go.team_group_edges WHERE parent_id=g.id)`

const teamGroupJSON = `json_build_object('id',g.id,'name',coalesce(g.name,g.id::text),'description',g.description,
 'member_count',` + teamGroupCount + `,'is_virtual',false,'can_manage',true,'created_at',g.created_at,'updated_at',g.updated_at)`

func teamGroups(ctx context.Context, tx pgx.Tx, p contract.Principal, admin bool, q *team.Request) (any, error) {
	switch q.Operation {
	case team.Groups:
		var total int64
		pattern := teamSubstring(q.Page.Query)
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM oxi_go.groups WHERE lower(coalesce(name,id::text)) LIKE lower($1)`, pattern).Scan(&total); err != nil {
			return nil, err
		}
		rows, err := teamRows(ctx, tx, `SELECT `+teamGroupJSON+` FROM oxi_go.groups g
   WHERE lower(coalesce(g.name,g.id::text)) LIKE lower($1) ORDER BY lower(coalesce(g.name,g.id::text)),g.id LIMIT $2 OFFSET $3`, pattern, q.Page.Limit, q.Page.Offset)
		return map[string]any{"items": rows, "total": total}, err
	case team.GroupSearch:
		return teamRows(ctx, tx, `SELECT json_build_object('id',id,'name',coalesce(name,id::text),'description',description,'member_count',0,
    'is_virtual',false,'can_manage',$3::boolean,'created_at',created_at,'updated_at',updated_at)
   FROM oxi_go.groups WHERE lower(coalesce(name,id::text)) LIKE lower($1) ORDER BY lower(coalesce(name,id::text)),id LIMIT $2`, teamSubstring(q.Page.Query), q.Page.Limit, admin)
	case team.GroupCreate:
		if q.Group.Name == nil {
			return nil, team.ErrInvalid
		}
		name, err := teamName(*q.Group.Name)
		if err != nil {
			return nil, err
		}
		if d := q.Group.Description; d != nil && (len(*d) > 4096 || !utf8.ValidString(*d) || strings.ContainsRune(*d, 0)) {
			return nil, team.ErrInvalid
		}
		q.ID = NewID()
		if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.groups(id,name,description) VALUES($1,$2,$3)`, q.ID, name, q.Group.Description); err != nil {
			return nil, teamUnique(err)
		}
		q.Changed = true
		q.Group.Name = &name
		return teamGroup(ctx, tx, q.ID)
	case team.GroupRename:
		if q.Group.Name != nil {
			name, err := teamName(*q.Group.Name)
			if err != nil {
				return nil, err
			}
			tag, err := tx.Exec(ctx, `UPDATE oxi_go.groups SET name=$2,updated_at=statement_timestamp()
     WHERE id=$1 AND name IS DISTINCT FROM $2`, q.ID, name)
			if err != nil {
				return nil, teamUnique(err)
			}
			q.Changed = tag.RowsAffected() > 0
			q.Group.Name = &name
		}
		return teamGroup(ctx, tx, q.ID)
	case team.GroupDetail:
		return teamGroup(ctx, tx, q.ID)
	case team.GroupDelete:
		return nil, teamDeleteGroup(ctx, tx, p, q)
	case team.GroupMembers, team.GroupAdd, team.GroupRemove:
		var id string
		if err := tx.QueryRow(ctx, `SELECT id FROM oxi_go.groups WHERE id=$1`, q.ID).Scan(&id); err != nil {
			return nil, err
		}
		if q.Operation == team.GroupMembers {
			return teamRows(ctx, tx, `SELECT json_build_object('kind',kind,'id',id) FROM (
     SELECT 'user' AS kind,user_id AS id FROM oxi_go.team_direct_members WHERE group_id=$1
     UNION ALL SELECT 'group',child_id FROM oxi_go.team_group_edges WHERE parent_id=$1
    ) members ORDER BY kind,id`, q.ID)
		}
		return nil, teamChangeMember(ctx, tx, q, q.Operation == team.GroupAdd)
	}
	return nil, team.ErrInvalid
}

func teamGroup(ctx context.Context, tx pgx.Tx, id string) (any, error) {
	return teamJSON(ctx, tx, `SELECT `+teamGroupJSON+` FROM oxi_go.groups g WHERE id=$1`, id)
}

// teamDeleteGroup removes a group with its membership rows and every grant
// naming it, then re-derives the effective membership of the groups that
// nested it. A group whose removal would leave a shared drive without an
// owner is refused: the drive it owned alone is checked on the post-deletion
// state, and the re-projection checks the ancestors that lose its users.
func teamDeleteGroup(ctx context.Context, tx pgx.Tx, p contract.Principal, q *team.Request) error {
	if q.ID == team.InternalGroupID {
		return team.ErrVirtual
	}
	var name string
	if err := tx.QueryRow(ctx, `SELECT coalesce(name,id::text) FROM oxi_go.groups WHERE id=$1 FOR UPDATE`, q.ID).Scan(&name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return team.ErrMissing
		}
		return err
	}
	var owned []string
	if err := tx.QueryRow(ctx, `SELECT coalesce(array_agg(d.id),ARRAY[]::uuid[]) FROM oxi_go.drives d WHERE EXISTS (
	  SELECT FROM oxi_go.grants g WHERE g.node_id=d.root_id AND g.group_id=$1 AND g.level=3 AND g.expires_at IS NULL)`, q.ID).Scan(&owned); err != nil {
		return err
	}
	for _, statement := range []string{
		`DELETE FROM oxi_go.grants WHERE group_id=$1`,
		`DELETE FROM oxi_go.team_direct_members WHERE group_id=$1`,
		`DELETE FROM oxi_go.team_group_edges WHERE parent_id=$1`,
	} {
		if _, err := tx.Exec(ctx, statement, q.ID); err != nil {
			return err
		}
	}
	// The group's child edges are gone and its members too, so this drops
	// its users from every ancestor while the edges up to them still exist.
	if err := teamProjectMembership(ctx, tx, q.ID, true); err != nil {
		return err
	}
	var orphaned bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.drives d WHERE d.id=ANY($1::uuid[]) AND NOT (`+teamOwnerPredicate+`))`, owned).Scan(&orphaned); err != nil {
		return err
	}
	if orphaned {
		return team.ErrLastOwner
	}
	for _, statement := range []string{
		`DELETE FROM oxi_go.team_group_edges WHERE child_id=$1`,
		`DELETE FROM oxi_go.members WHERE group_id=$1`,
		`DELETE FROM oxi_go.groups WHERE id=$1`,
	} {
		if _, err := tx.Exec(ctx, statement, q.ID); err != nil {
			return err
		}
	}
	if err := recordOperation(ctx, tx, p.UserID, operations.Event{
		Action: operations.GroupDeleted, OperationID: operations.OperationID(NewID()),
		Target: operations.Target{Kind: operations.GroupTarget, ID: q.ID, Name: &name},
	}, q.ID); err != nil {
		return err
	}
	slog.Info("group deleted", "target", "audit", "event", "group.deleted", "group_id", q.ID, "name", name, "caller_id", p.UserID)
	return nil
}

func teamChangeMember(ctx context.Context, tx pgx.Tx, q *team.Request, add bool) error {
	group, subject := q.ID, q.Grant.Subject
	var query string
	switch {
	case subject.Type == "user" && add:
		if err := teamSubject(ctx, tx, subject); err != nil {
			return err
		}
		query = `INSERT INTO oxi_go.team_direct_members(group_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`
	case subject.Type == "user":
		query = `DELETE FROM oxi_go.team_direct_members WHERE group_id=$1 AND user_id=$2`
	case subject.Type == "group" && add:
		if err := teamSubject(ctx, tx, subject); err != nil {
			return err
		}
		if err := teamCheckEdge(ctx, tx, group, subject.ID); err != nil {
			return err
		}
		query = `INSERT INTO oxi_go.team_group_edges(parent_id,child_id) VALUES($1,$2) ON CONFLICT DO NOTHING`
	case subject.Type == "group":
		query = `DELETE FROM oxi_go.team_group_edges WHERE parent_id=$1 AND child_id=$2`
	default:
		return team.ErrInvalid
	}
	result, err := tx.Exec(ctx, query, group, subject.ID)
	if err != nil || result.RowsAffected() == 0 {
		return err
	}
	q.Changed = true
	return teamProjectMembership(ctx, tx, group, !add)
}

func teamCheckEdge(ctx context.Context, tx pgx.Tx, parent, child string) error {
	var cycle bool
	var depth int
	err := tx.QueryRow(ctx, `WITH RECURSIVE up(id,depth) AS (
  SELECT $1::uuid,1 UNION SELECT e.parent_id,u.depth+1 FROM up u JOIN oxi_go.team_group_edges e ON e.child_id=u.id
 ), down(id,depth) AS (
  SELECT $2::uuid,1 UNION SELECT e.child_id,d.depth+1 FROM down d JOIN oxi_go.team_group_edges e ON e.parent_id=d.id
 ) SELECT (SELECT EXISTS(SELECT FROM down WHERE id=$1)),(SELECT max(depth) FROM up)+(SELECT max(depth) FROM down)`, parent, child).Scan(&cycle, &depth)
	if err != nil {
		return err
	}
	if cycle {
		return &team.Error{Status: 400, Code: "group_cycle", Message: "Group membership would form a cycle"}
	}
	if depth > 8 {
		return &team.Error{Status: 400, Code: "group_depth", Message: "Group nesting exceeds eight levels"}
	}
	return nil
}

func teamProjectMembership(ctx context.Context, tx pgx.Tx, group string, checkOwners bool) error {
	const affected = `WITH RECURSIVE affected(id) AS (
  SELECT $1::uuid UNION SELECT e.parent_id FROM affected a JOIN oxi_go.team_group_edges e ON e.child_id=a.id
 )`
	if _, err := tx.Exec(ctx, affected+` DELETE FROM oxi_go.members WHERE group_id IN (SELECT id FROM affected)`, group); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, affected+`, reach(ancestor,descendant) AS (
  SELECT id,id FROM affected UNION
  SELECT r.ancestor,e.child_id FROM reach r JOIN oxi_go.team_group_edges e ON e.parent_id=r.descendant
 ) INSERT INTO oxi_go.members(user_id,group_id)
  SELECT DISTINCT m.user_id,r.ancestor FROM reach r JOIN oxi_go.team_direct_members m ON m.group_id=r.descendant`, group)
	if err != nil || !checkOwners {
		return err
	}

	var orphaned bool
	err = tx.QueryRow(ctx, affected+` SELECT EXISTS(
  SELECT FROM oxi_go.drives d WHERE d.kind='shared'
   AND EXISTS(SELECT FROM oxi_go.grants g JOIN affected a ON a.id=g.group_id
              WHERE g.node_id=d.root_id AND g.level=3 AND g.expires_at IS NULL)
   AND NOT (`+teamOwnerPredicate+`)
 )`, group).Scan(&orphaned)
	if err == nil && orphaned {
		return team.ErrLastOwner
	}
	return err
}
