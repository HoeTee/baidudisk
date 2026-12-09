package core

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

// PublicMetadata returns the visitor's resource shape with account, drive,
// object checksum and out-of-scope parent fields removed.
func (s SharingCatalog) PublicMetadata(ctx context.Context, p contract.Principal, target sharing.Target) (item Item, err error) {
	if !target.Valid() {
		return item, sharing.ErrInvalid
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		link, err := s.Links.Live(ctx, tx, p, false)
		if err != nil {
			return err
		}
		if err := sharedNodes(ctx, tx, link, []string{target.ID}, target.Kind, false); err != nil {
			return err
		}
		item, err = readItem(ctx, tx, target.ID)
		if item.ID == link.Target.ID {
			item.ParentID, item.FolderID = "", ""
		}
		scrubPublicItem(&item)
		return err
	})
	return
}

func scrubPublicItem(item *Item) {
	item.OwnerID, item.CreatedBy, item.DriveID, item.SHA256 = "", "", "", ""
	item.VersionID, item.ETag = "", ""
	item.Shared, item.Favorite = true, false
}

// PublicListing uses the ordinary resource page DTO. Every returned row is
// an immediate live child of a folder already proven to be inside the link.
func (s SharingCatalog) PublicListing(ctx context.Context, p contract.Principal, folder string, q PageQuery) (page Page, err error) {
	page.Items = []Resource{}
	if !operations.ValidID(folder) || q.Limit < 1 || q.Limit > 500 || q.Order != "" && q.Order != "name" {
		return page, sharing.ErrInvalid
	}
	cursor := [2]string{}
	if q.Cursor != "" {
		if len(q.Cursor) > 2048 {
			return page, sharing.ErrInvalid
		}
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil || json.Unmarshal(raw, &cursor) != nil || !operations.ValidID(cursor[1]) {
			return page, sharing.ErrInvalid
		}
	}
	op, order := ">", "ASC"
	if q.Reverse {
		op, order = "<", "DESC"
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		link, err := s.Links.Live(ctx, tx, p, false)
		if err != nil {
			return err
		}
		if err := sharedNodes(ctx, tx, link, []string{folder}, "folder", false); err != nil {
			return err
		}
		// sharedNodes already proved the folder is live and link.Creator has >= readLevel
		// on its lineage; non-trashed direct children in the same drive inherit that level.
		rows, err := tx.Query(ctx, selectMetadata+`
 WHERE n.parent_id=$1 AND n.drive_id=$2 AND NOT n.trashed
 AND ($3 OR (n.name COLLATE "C",n.id) `+op+` ($4::text COLLATE "C",nullif($5,'')::uuid))
 ORDER BY n.name COLLATE "C" `+order+`,n.id `+order+` LIMIT $6`,
			folder, link.Drive, q.Cursor == "", cursor[0], cursor[1], q.Limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if len(page.Items) == q.Limit {
				last := page.Items[len(page.Items)-1].Item
				value, _ := json.Marshal([2]string{last.Name, last.ID})
				next := base64.RawURLEncoding.EncodeToString(value)
				page.Next = &next
				break
			}
			item, err := scanItem(rows)
			if err != nil {
				return err
			}
			scrubPublicItem(&item)
			page.Items = append(page.Items, Resource{item.Kind, item})
		}
		return rows.Err()
	})
	return
}

// ── Grant listings: what was shared with the caller, and what the caller shared ──

// grantCursor is the keyset position of the last row of a page. The sort
// axis and direction travel inside it, so a cursor cannot be replayed under
// another sort.
type grantCursor struct {
	Order   string `json:"o"`
	Reverse bool   `json:"r"`
	Text    string `json:"t"`
	At      string `json:"a"`
	Num     int    `json:"n"`
	ID      string `json:"i"`
}

const grantTimeLayout = "2006-01-02T15:04:05.000000Z07:00"

func encodeGrantCursor(c grantCursor) string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeGrantCursor(encoded, order string, reverse bool) (grantCursor, error) {
	var c grantCursor
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	_, atErr := time.Parse(grantTimeLayout, c.At)
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Order != order || c.Reverse != reverse ||
		!upload.IsUUID(c.ID) || len(c.Text) > 1024 || c.At != "" && atErr != nil {
		return c, team.ErrInvalid
	}
	return c, nil
}

func (c grantCursor) at() any {
	if c.At == "" {
		return nil
	}
	at, _ := time.Parse(grantTimeLayout, c.At)
	return at
}

// grantKey is one column of a listing sort. The last key is always the
// resource id, which makes the order strict.
type grantKey struct {
	expr  string
	value any
	desc  bool
}

// grantSQL assembles a statement while binding its arguments, so a
// placeholder and its value can never drift apart.
type grantSQL struct {
	strings.Builder
	args []any
}

func (b *grantSQL) bind(value any) string {
	b.args = append(b.args, value)
	return "$" + strconv.Itoa(len(b.args))
}

// keyset writes the predicate that resumes after the cursor's position, or
// the whole set when there is none, then the ORDER BY and the page LIMIT.
func (b *grantSQL) keyset(keys []grantKey, limit int) {
	var order, terms, equal []string
	// A page resumes only from a decoded cursor, which always carries the
	// resource id of its last row; the zero value of a leading text or rank
	// key is not a position.
	last := keys[len(keys)-1].value
	paged := last != nil && last != ""
	for _, key := range keys {
		direction, comparison := " ASC", " > "
		if key.desc {
			direction, comparison = " DESC", " < "
		}
		order = append(order, key.expr+direction)
		if !paged {
			continue
		}
		slot := b.bind(key.value)
		terms = append(terms, strings.Join(append(slices.Clone(equal), key.expr+comparison+slot), " AND "))
		equal = append(equal, key.expr+" = "+slot)
	}
	if paged {
		b.WriteString("(" + strings.Join(terms, " OR ") + ")")
	} else {
		b.WriteString("true")
	}
	b.WriteString(" ORDER BY " + strings.Join(order, ",") + " LIMIT " + b.bind(limit))
}

// grantKeys reverses a sort by flipping the direction of every key column.
func grantKeys(reverse bool, keys ...grantKey) []grantKey {
	if reverse {
		for i := range keys {
			keys[i].desc = !keys[i].desc
		}
	}
	return keys
}

// categoryOrder ranks a node for the type sort: folders first, then files in
// the display order of the category labels.
const categoryOrder = `CASE ` + category + ` WHEN 'Folder' THEN 0 WHEN 'Image' THEN 100 WHEN 'Video' THEN 200
 WHEN 'Audio' THEN 300 WHEN 'PDF' THEN 400 WHEN 'Archive' THEN 800 WHEN 'Markdown' THEN 1000 WHEN 'Text' THEN 1100 ELSE 9999 END`

// grantKind is the resource type of a node: a drive root reads as a drive.
const grantKind = `CASE WHEN n.parent_id IS NULL THEN 'drive' ELSE n.kind END`

const grantSubjectDisplay = `coalesce(nullif(u.username,''),u.email,gr.name,gr.id::text)`

const grantLive = `(g.expires_at IS NULL OR g.expires_at>statement_timestamp())`

// grantNotSelf leaves a granter's own ownership grant out of their shares:
// the owner of a drive does not share it with themselves.
const grantNotSelf = `g.user_id IS DISTINCT FROM g.granted_by`

const grantLinkLive = `(l.expires_at IS NULL OR l.expires_at>statement_timestamp())`

// grantPageRow is one row of a listing page in sort order.
type grantPageRow struct {
	id, driveID, grantedBy, subjectType, subjectID, text string
	at                                                   time.Time
	sortAt                                               *time.Time
	drive                                                bool
	level, num                                           int
}

func scanGrantPage(row pgx.CollectableRow) (r grantPageRow, err error) {
	err = row.Scan(&r.id, &r.at, &r.grantedBy, &r.drive, &r.driveID, &r.level, &r.subjectType, &r.subjectID, &r.text, &r.sortAt, &r.num)
	return
}

const grantPageColumns = `id,at,granted_by,is_drive,drive_id,level,subject_type,subject_id,sort_text,sort_at,sort_num`

// grantDriveID is the drive a drive-root row belongs to, empty for files and
// folders. A root node id is not a drive id.
const grantDriveID = `CASE WHEN n.parent_id IS NULL THEN n.drive_id::text ELSE '' END AS drive_id`

func (r grantPageRow) cursor(order string, reverse bool) grantCursor {
	c := grantCursor{Order: order, Reverse: reverse, Text: r.text, Num: r.num, ID: r.id}
	if r.sortAt != nil {
		c.At = r.sortAt.UTC().Format(grantTimeLayout)
	}
	return c
}

// incoming writes the page of resources holding a live grant to the caller,
// directly or through a group. Access is re-checked per row with the
// permission function, so an expired, revoked or trashed resource never takes
// a page slot, and the caller's own default drive is not a share.
func (b *grantSQL) incoming(caller contract.UserID, page team.ResourceQuery, cursor grantCursor) {
	actor := b.bind(string(caller))
	b.WriteString(` WITH candidates AS MATERIALIZED (
  SELECT n.id,n.drive_id,n.owner_id,g.granted_at,g.granted_by FROM oxi_go.grants g JOIN oxi_go.nodes n ON n.id=g.node_id
  JOIN oxi_go.drives d ON d.id=n.drive_id AND d.default_for IS DISTINCT FROM ` + actor + `
  WHERE (g.user_id=` + actor + ` OR g.group_id IN (SELECT m.group_id FROM oxi_go.members m WHERE m.user_id=` + actor + `))
    AND ` + grantLive + ` AND NOT n.trashed AND `)
	b.kinds(page.ResourceTypes)
	b.WriteString(`), live AS MATERIALIZED (
  SELECT c.id,c.drive_id,min(c.granted_at) AS granted_at,(array_agg(c.owner_id))[1] AS owner_id,
    array_agg(c.granted_by ORDER BY c.granted_at,c.granted_by) FILTER (WHERE c.granted_by IS NOT NULL) AS granters,
    max(oxi_go.permission(c.id,` + actor + `,c.drive_id,false)) AS level
  FROM candidates c GROUP BY c.id,c.drive_id HAVING max(oxi_go.permission(c.id,` + actor + `,c.drive_id,false))>0
), page AS (
  SELECT l.id,l.granted_at AS at,coalesce(l.granters[1],l.owner_id)::text AS granted_by,n.parent_id IS NULL AS is_drive,` + grantDriveID + `,l.level,
    ''::text AS subject_type,''::text AS subject_id,`)
	var text, at, num string
	var keys []grantKey
	switch page.Order {
	case "name":
		text = `lower(n.name) COLLATE "C"`
		keys = []grantKey{{expr: text, value: cursor.Text}, {expr: "l.id", value: cursor.ID}}
	case "type":
		text = `lower(n.name) COLLATE "C"`
		keys = []grantKey{{expr: categoryOrder, value: cursor.Num}, {expr: text, value: cursor.Text}, {expr: "l.id", value: cursor.ID}}
	case "granted_by":
		text = `lower(coalesce(u.username,''))`
		at = "l.granted_at"
		keys = []grantKey{{expr: text, value: cursor.Text}, {expr: "l.granted_at", value: cursor.at(), desc: true}, {expr: "l.id", value: cursor.ID, desc: true}}
	default:
		at, num = "l.granted_at", "0"
		keys = []grantKey{{expr: "l.granted_at", value: cursor.at(), desc: true}, {expr: "l.id", value: cursor.ID, desc: true}}
	}
	if text == "" {
		text = "''::text"
	}
	if at == "" {
		at = "NULL::timestamptz"
	}
	if num == "" {
		num = "0"
	}
	b.WriteString(text + ` AS sort_text,` + at + ` AS sort_at,` + num + ` AS sort_num
  FROM live l JOIN oxi_go.nodes n ON n.id=l.id`)
	if page.Order == "type" {
		b.WriteString(` LEFT JOIN oxi_go.versions v ON v.id=n.current_version`)
	}
	if page.Order == "granted_by" {
		b.WriteString(` LEFT JOIN oxi_go.users u ON u.id=coalesce(l.granters[1],l.owner_id)`)
	}
	b.WriteString(` WHERE `)
	b.keyset(grantKeys(page.Reverse, keys...), page.Limit+1)
	b.WriteString(`) SELECT ` + grantPageColumns + ` FROM page`)
}

func (b *grantSQL) kinds(types []string) {
	slot := b.bind(grantTypes(types))
	b.WriteString(`(` + slot + `::text[] IS NULL OR ` + grantKind + `=ANY(` + slot + `::text[]))`)
}

// grantTypes narrows a listing to the requested resource types. An empty
// selection is no filter, so a value nobody knows does not empty the page.
func grantTypes(types []string) any {
	if len(types) == 0 {
		return nil
	}
	return types
}

// outgoing writes the page of resources the caller shared: the grants they
// created, and the public links they minted when public sharing is on. A
// resource under a trashed ancestor is left out; the caller's own current
// access is not required, since a granter keeps owning their grants. The
// subject and role sorts page on (resource, subject) pairs so a subject's
// entries stay contiguous across pages.
func (b *grantSQL) outgoing(caller contract.UserID, page team.ResourceQuery, cursor grantCursor, links bool) {
	actor := b.bind(string(caller))
	b.WriteString(` WITH RECURSIVE mine AS MATERIALIZED (
  SELECT n.id,g.granted_at FROM oxi_go.grants g JOIN oxi_go.nodes n ON n.id=g.node_id
  WHERE g.granted_by=` + actor + ` AND ` + grantLive + ` AND ` + grantNotSelf + ` AND NOT n.trashed AND `)
	b.kinds(page.ResourceTypes)
	if links {
		b.WriteString(` UNION ALL
  SELECT n.id,l.created_at FROM oxi_go.public_links l JOIN oxi_go.nodes n ON n.id=l.item_id
  WHERE l.creator_id=` + actor + ` AND l.revoked_at IS NULL AND ` + grantLinkLive + ` AND NOT n.trashed AND `)
		b.kinds(page.ResourceTypes)
	}
	b.WriteString(`), alive(node_id,cur_id,parent_id,dead) AS (
  SELECT m.id,m.id,n.parent_id,false FROM mine m JOIN oxi_go.nodes n ON n.id=m.id
  UNION ALL
  SELECT a.node_id,p.id,p.parent_id,a.dead OR p.trashed FROM alive a JOIN oxi_go.nodes p ON p.id=a.parent_id
), live(node_id) AS MATERIALIZED (SELECT node_id FROM alive GROUP BY node_id HAVING NOT bool_or(dead))
`)
	var keys []grantKey
	switch page.Order {
	case "subject", "role":
		subjectRank, linkRank := `CASE WHEN g.user_id IS NULL THEN 0 ELSE 1 END`, `CASE WHEN l.password_hash IS NOT NULL THEN 2 ELSE 3 END`
		if page.Order == "role" {
			subjectRank, linkRank = "4-g.level", "3"
		}
		b.WriteString(`, pairs AS MATERIALIZED (
  SELECT m.node_id,CASE WHEN g.user_id IS NULL THEN 'group' ELSE 'user' END AS subject_type,
    coalesce(g.user_id,g.group_id)::text AS subject_id,` + grantSubjectDisplay + ` AS display,` + subjectRank + ` AS rank,g.granted_at
  FROM live m JOIN oxi_go.grants g ON g.node_id=m.node_id AND g.granted_by=` + actor + ` AND ` + grantLive + ` AND ` + grantNotSelf + `
  LEFT JOIN oxi_go.users u ON u.id=g.user_id LEFT JOIN oxi_go.groups gr ON gr.id=g.group_id`)
		if links {
			b.WriteString(` UNION ALL
  SELECT m.node_id,'token',l.id::text,coalesce(nullif(l.label,''),n.name),` + linkRank + `,l.created_at
  FROM live m JOIN oxi_go.public_links l ON l.item_id=m.node_id AND l.creator_id=` + actor + ` AND l.revoked_at IS NULL AND ` + grantLinkLive + `
  JOIN oxi_go.nodes n ON n.id=l.item_id`)
		}
		b.WriteString(`), page AS (
  SELECT p.node_id AS id,p.granted_at AS at,''::text AS granted_by,n.parent_id IS NULL AS is_drive,` + grantDriveID + `,0 AS level,
    p.subject_type,p.subject_id,lower(p.display) AS sort_text,NULL::timestamptz AS sort_at,p.rank AS sort_num
  FROM pairs p JOIN oxi_go.nodes n ON n.id=p.node_id WHERE `)
		keys = []grantKey{{expr: "p.rank", value: cursor.Num}, {expr: "lower(p.display)", value: cursor.Text}, {expr: "p.node_id", value: cursor.ID}}
	default:
		var text, at, num string
		switch page.Order {
		case "name":
			text = `lower(n.name) COLLATE "C"`
			keys = []grantKey{{expr: text, value: cursor.Text}, {expr: "r.id", value: cursor.ID}}
		case "type":
			text = `lower(n.name) COLLATE "C"`
			keys = []grantKey{{expr: categoryOrder, value: cursor.Num}, {expr: text, value: cursor.Text}, {expr: "r.id", value: cursor.ID}}
		default:
			at, num = "r.first_shared_at", "0"
			keys = []grantKey{{expr: "r.first_shared_at", value: cursor.at(), desc: true}, {expr: "r.id", value: cursor.ID, desc: true}}
		}
		if text == "" {
			text = "''::text"
		}
		if at == "" {
			at = "NULL::timestamptz"
		}
		if num == "" {
			num = "0"
		}
		b.WriteString(`, resources AS MATERIALIZED (
  SELECT m.id,min(m.granted_at) AS first_shared_at FROM mine m JOIN live l ON l.node_id=m.id GROUP BY m.id
), page AS (
  SELECT r.id,r.first_shared_at AS at,''::text AS granted_by,n.parent_id IS NULL AS is_drive,` + grantDriveID + `,0 AS level,
    ''::text AS subject_type,''::text AS subject_id,` + text + ` AS sort_text,` + at + ` AS sort_at,` + num + ` AS sort_num
  FROM resources r JOIN oxi_go.nodes n ON n.id=r.id`)
		if page.Order == "type" {
			b.WriteString(` LEFT JOIN oxi_go.versions v ON v.id=n.current_version`)
		}
		b.WriteString(` WHERE `)
	}
	b.keyset(grantKeys(page.Reverse, keys...), page.Limit+1)
	b.WriteString(`) SELECT ` + grantPageColumns + ` FROM page`)
}

// grantBody is a resource's DTO body with the resource type it is read as.
type grantBody struct {
	kind string
	raw  json.RawMessage
}

// grantResourceBodies loads the DTO bodies of a page's resources: item
// metadata for files and folders, the drive DTO for drive roots.
func (s TeamStore) grantResourceBodies(ctx context.Context, tx pgx.Tx, p contract.Principal, rows []grantPageRow, shared bool) (map[string]grantBody, error) {
	bodies := make(map[string]grantBody, len(rows))
	var items, drives []string
	for _, row := range rows {
		if row.drive {
			drives = append(drives, row.driveID)
		} else {
			items = append(items, row.id)
		}
	}
	if len(items) > 0 {
		rows, err := tx.Query(ctx, `SELECT `+metadataColumns+`,`+s.Store.favoriteColumn("$2")+metadataRelation+` WHERE n.id=ANY($1::uuid[])`, items, p.UserID)
		if err != nil {
			return nil, err
		}
		err = func() error {
			defer rows.Close()
			for rows.Next() {
				item, err := scanFavorite(rows)
				if err != nil {
					return err
				}
				item.Shared = shared || item.Shared
				raw, err := json.Marshal(item)
				if err != nil {
					return err
				}
				bodies[item.ID] = grantBody{item.Kind, raw}
			}
			return rows.Err()
		}()
		if err != nil {
			return nil, err
		}
	}
	if len(drives) > 0 {
		raws, err := teamRows(ctx, tx, `SELECT `+s.teamDriveJSON()+s.teamDriveRelation()+` WHERE d.id=ANY($2::uuid[])`, p.UserID, drives)
		if err != nil {
			return nil, err
		}
		for _, raw := range raws {
			var drive struct {
				ID   string `json:"id"`
				Root string `json:"root_folder_id"`
			}
			if err := json.Unmarshal(raw, &drive); err != nil {
				return nil, err
			}
			// Keyed by the root node the page rows carry, not by the drive id.
			bodies[drive.Root] = grantBody{"drive", raw}
		}
	}
	return bodies, nil
}

// outgoingGrant is one of the caller's grants on a resource of the page.
type outgoingGrant struct {
	node, display string
	rank          int
	grant         team.OutgoingGrant
}

// outgoingGrants loads the caller's live grants and links on a page's
// resources, ordered per resource as the dialog lists subjects: groups, then
// users, then protected links, then public links.
func (s TeamStore) outgoingGrants(ctx context.Context, tx pgx.Tx, p contract.Principal, rows []grantPageRow, links bool) (map[string][]team.OutgoingGrant, error) {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.id
	}
	var entries []outgoingGrant
	collect := func(query string) error {
		rows, err := tx.Query(ctx, query, p.UserID, ids)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e outgoingGrant
			g := &e.grant
			if err := rows.Scan(&e.node, &g.GrantID, &g.SubjectType, &g.SubjectID, &e.display, &g.Role,
				&g.GrantedAt, &g.ExpiresAt, &g.HasPassword, &g.IsExternal); err != nil {
				return err
			}
			g.SubjectDisplay = e.display
			switch {
			case g.SubjectType == "group":
				e.rank = 0
			case g.SubjectType == "user":
				e.rank = 1
			case g.HasPassword:
				e.rank = 2
			default:
				e.rank = 3
			}
			entries = append(entries, e)
		}
		return rows.Err()
	}
	if err := collect(`SELECT n.id,g.id,CASE WHEN g.user_id IS NULL THEN 'group' ELSE 'user' END,coalesce(g.user_id,g.group_id)::text,
  ` + grantSubjectDisplay + `,CASE g.level WHEN 3 THEN 'owner' WHEN 2 THEN 'editor' ELSE 'viewer' END,g.granted_at,g.expires_at,
  false,coalesce(u.external,false)
  FROM oxi_go.grants g JOIN oxi_go.nodes n ON n.id=g.node_id
  LEFT JOIN oxi_go.users u ON u.id=g.user_id LEFT JOIN oxi_go.groups gr ON gr.id=g.group_id
  WHERE g.granted_by=$1 AND ` + grantLive + ` AND ` + grantNotSelf + ` AND n.id=ANY($2::uuid[])`); err != nil {
		return nil, err
	}
	if links {
		if err := collect(`SELECT l.item_id,l.id,'token',l.id::text,coalesce(nullif(l.label,''),n.name),'viewer',l.created_at,
  l.expires_at,l.password_hash IS NOT NULL,false
  FROM oxi_go.public_links l JOIN oxi_go.nodes n ON n.id=l.item_id
  WHERE l.creator_id=$1 AND l.revoked_at IS NULL AND ` + grantLinkLive + ` AND l.item_id=ANY($2::uuid[])`); err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(entries, func(a, b outgoingGrant) int {
		return cmp.Or(cmp.Compare(a.node, b.node), cmp.Compare(a.rank, b.rank),
			cmp.Compare(strings.ToLower(a.display), strings.ToLower(b.display)), a.grant.GrantedAt.Compare(b.grant.GrantedAt))
	})
	grants := make(map[string][]team.OutgoingGrant, len(rows))
	for _, id := range ids {
		grants[id] = []team.OutgoingGrant{}
	}
	for _, e := range entries {
		grants[e.node] = append(grants[e.node], e.grant)
	}
	return grants, nil
}

// teamGrantResources serves the two grant listings. Both page in SQL with a
// keyset cursor, so a filtered-out resource never consumes a page slot.
func (s TeamStore) teamGrantResources(ctx context.Context, tx pgx.Tx, p contract.Principal, q *team.Request) (any, error) {
	page := q.Resources
	incoming := q.Operation == team.GrantIncoming
	var cursor grantCursor
	if page.Cursor != "" {
		var err error
		if cursor, err = decodeGrantCursor(page.Cursor, page.Order, page.Reverse); err != nil {
			return nil, err
		}
	}
	var b grantSQL
	if incoming {
		b.incoming(p.UserID, page, cursor)
	} else {
		b.outgoing(p.UserID, page, cursor, s.Store.PublicSharing)
	}
	rows, err := tx.Query(ctx, b.String(), b.args...)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, scanGrantPage)
	if err != nil {
		return nil, err
	}
	var next *string
	if len(found) > page.Limit {
		found = found[:page.Limit]
		encoded := encodeGrantCursor(found[page.Limit-1].cursor(page.Order, page.Reverse))
		next = &encoded
	}
	bodies, err := s.grantResourceBodies(ctx, tx, p, found, !incoming)
	if err != nil {
		return nil, err
	}
	if incoming {
		result := team.ResourcePage[team.IncomingResource]{Items: []team.IncomingResource{}, Next: next}
		for _, row := range found {
			if body, ok := bodies[row.id]; ok {
				result.Items = append(result.Items, team.IncomingResource{ResourceType: body.kind, Resource: body.raw,
					GrantedAt: row.at.UTC(), GrantedBy: row.grantedBy, Permissions: team.Permissions(row.level)})
			}
		}
		return result, nil
	}
	grants, err := s.outgoingGrants(ctx, tx, p, found, s.Store.PublicSharing)
	if err != nil {
		return nil, err
	}
	result := team.ResourcePage[team.OutgoingResource]{Items: []team.OutgoingResource{}, Next: next}
	for _, row := range found {
		body, ok := bodies[row.id]
		if !ok {
			continue
		}
		list := grants[row.id]
		// The subject and role sorts page on (resource, subject) pairs, so
		// an item carries exactly the grant that placed it.
		if row.subjectType != "" {
			list = nil
			for _, grant := range grants[row.id] {
				if grant.SubjectType == row.subjectType && grant.SubjectID == row.subjectID {
					list = []team.OutgoingGrant{grant}
				}
			}
		}
		if len(list) > 0 {
			result.Items = append(result.Items, team.OutgoingResource{ResourceType: body.kind, Resource: body.raw,
				FirstSharedAt: row.at.UTC(), Grants: list})
		}
	}
	return result, nil
}
