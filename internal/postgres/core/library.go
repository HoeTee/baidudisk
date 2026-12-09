package core

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/library"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

type libraryPage[T any] struct {
	Items []T     `json:"items"`
	Next  *string `json:"next_cursor"`
}

type libraryResource struct {
	Kind     string      `json:"resource_type"`
	Resource ChangedFile `json:"resource"`
}

type libraryPosition struct {
	Query                  [32]byte
	Group                  int
	Primary, Secondary, ID string
}

type libraryOrder struct {
	group, primary, secondary       string
	descending, secondaryDescending bool
}

const libraryName = `lower(n.name COLLATE "default")`
const librarySize = `lpad(coalesce(o.size,0)::text,20,'0')`
const libraryModified = `CASE WHEN n.kind='file' THEN coalesce(v.created_at,n.created_at) ELSE n.modified_at END`

func libraryTime(expression string) string {
	return "to_char(" + expression + " AT TIME ZONE 'UTC','YYYYMMDDHH24MISSUS')"
}

func librarySort(q library.PageQuery, order libraryOrder, key any, actor contract.UserID) (libraryPosition, error) {
	var pos libraryPosition
	shape, err := json.Marshal([]any{actor, key})
	if err != nil {
		return pos, err
	}
	fingerprint := sha256.Sum256(shape)
	if order.primary == "" || q.Limit < 0 || q.Limit > 200 || len(q.Cursor) > 4096 {
		return pos, upload.ErrInvalid
	}
	if q.Cursor == "" {
		return libraryPosition{Query: fingerprint, ID: "00000000-0000-0000-0000-000000000000"}, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(q.Cursor)
	if err != nil || json.Unmarshal(data, &pos) != nil || pos.Query != fingerprint ||
		pos.Group < 0 || pos.Group > 1 || !upload.IsUUID(pos.ID) ||
		strings.ContainsRune(pos.Primary, 0) || strings.ContainsRune(pos.Secondary, 0) {
		return pos, upload.ErrInvalid
	}
	return pos, nil
}

func (p libraryPosition) cursor() *string {
	data, _ := json.Marshal(p)
	encoded := base64.RawURLEncoding.EncodeToString(data)
	return &encoded
}

func libraryAxis(q library.PageQuery, mark string) libraryOrder {
	order := libraryOrder{group: "0", secondary: "''", descending: q.Reverse, secondaryDescending: q.Reverse}
	switch q.Order {
	case "name":
		order.group, order.primary = "CASE WHEN n.kind='folder' THEN 0 ELSE 1 END", libraryName
	case "type":
		order.primary, order.secondary = category, libraryName
	case "size":
		order.primary = librarySize
	case "modified_at":
		order.primary = libraryTime("(" + libraryModified + ")")
		order.descending = !q.Reverse
	case "created_at":
		order.primary = libraryTime("n.created_at")
		order.descending = !q.Reverse
	case "favorited_at", "accessed_at":
		if q.Order == mark {
			order.primary = libraryTime("m.marked_at")
			order.descending = !q.Reverse
		}
	case "owner":
		if mark != "" {
			// Unclaimed usernames share an empty key, with mark time and node ID as tie breaks.
			order.primary, order.secondary = `coalesce(lower(u.username COLLATE "default"), '')`, libraryTime("m.marked_at")
			order.secondaryDescending = !q.Reverse
		}
	}
	if q.Order == "type" && mark == "" || q.Order == "created_at" && mark != "" {
		order.primary = ""
	}
	return order
}

const libraryFavorite = `EXISTS (SELECT FROM oxi_go.library_marks f
  WHERE f.actor_id=$1 AND f.collection='favorites' AND f.node_id=n.id)`
const libraryPermission = `oxi_go.permission(n.id,$1,n.drive_id,false)>=1`

// The query selects and projects a page in one statement. The policy fence
// also keeps namespace and authorized path prefixes stable during hydration.
func (s Store) libraryRows(ctx context.Context, tx pgx.Tx, p contract.Principal, q library.PageQuery, pos libraryPosition,
	order libraryOrder, prefix, extra, from, where string, args []any,
	readExtra func() []any) ([]libraryResource, *string, error) {
	cmp, direction := ">", "ASC"
	if order.descending {
		cmp, direction = "<", "DESC"
	}
	secondCmp, secondDirection := ">", "ASC"
	if order.secondaryDescending {
		secondCmp, secondDirection = "<", "DESC"
	}
	first := "(" + order.primary + ` COLLATE "C")`
	second := "(" + order.secondary + ` COLLATE "C")`
	cursor, limit := len(args)+1, len(args)+6
	group := "(" + order.group + ")"
	filter := fmt.Sprintf(` AND ($%[1]d::bool OR %[2]s>$%[3]d::int OR
	  (%[2]s=$%[3]d AND (%[4]s %[5]s $%[6]d OR (%[4]s=$%[6]d AND
	    (%[7]s %[8]s $%[9]d OR (%[7]s=$%[9]d AND n.id %[5]s $%[10]d::uuid))))))`,
		cursor, group, cursor+1, first, cmp, cursor+2, second, secondCmp, cursor+3, cursor+4)
	query := prefix + ` SELECT ` + metadataColumns + "," + libraryFavorite + "," + libraryModified + "," + group + "," + first + "," + second + extra +
		metadataRelation + from + " WHERE " + where + filter +
		fmt.Sprintf(" ORDER BY (%s + 0),%s %s,%s %s,n.id %s LIMIT $%d",
			order.group, first, direction, second, secondDirection, direction, limit)
	args = append(args, q.Cursor == "", pos.Group, pos.Primary, pos.Secondary, pos.ID, q.Limit+1)
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, nil, err
	}
	resources := make([]libraryResource, 0, q.Limit)
	ids := make([]string, 0, q.Limit)
	var next *string
	for rows.Next() {
		if len(resources) == q.Limit {
			next = pos.cursor()
			break
		}
		var favorite bool
		var modified time.Time
		fields := append([]any{&favorite, &modified, &pos.Group, &pos.Primary, &pos.Secondary}, readExtra()...)
		item, err := scanItem(rows, fields...)
		if err != nil {
			rows.Close()
			return nil, nil, err
		}
		item.Favorite = favorite
		item.Modified = modified
		pos.ID = item.ID
		ids = append(ids, item.ID)
		resources = append(resources, libraryResource{item.Kind, ChangedFile{Item: item, ContentHash: item.SHA256}})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(ids) == 0 {
		return resources, next, nil
	}
	paths, err := s.ChangesMetadata(ctx, tx, p, ids)
	if err != nil {
		return nil, nil, err
	}
	for i := range resources {
		path, found := paths[ids[i]]
		if !found {
			return nil, nil, errors.New("library resource disappeared during path projection")
		}
		resources[i].Resource.Path = path.Path
	}
	return resources, next, nil
}

func (s Store) libraryWrite(ctx context.Context, p contract.Principal, fn func(pgx.Tx) error) error {
	return fileOpError(s.catalogTx(ctx, p, true, fn))
}

func (s Store) ClearSearchCache(ctx context.Context, p contract.Principal) error {
	// Search pages are uncached. Keep the operator action behind its existing gate.
	return fileOpError(pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := s.teamGate(ctx, tx, p, teamPolicy{admin: true, write: true})
		return err
	}))
}

func libraryTargetError(err error) error {
	if errors.Is(err, ErrMissing) || errors.Is(err, ErrDenied) || errors.Is(err, pgx.ErrNoRows) {
		return upload.ErrNotFound
	}
	return err
}

type favoriteWire struct {
	ID     string          `json:"id"`
	UserID contract.UserID `json:"user_id"`
	library.Target
	Created  time.Time `json:"created_at"`
	Category string    `json:"category"`
	Name     string    `json:"item_name"`
	Size     *int64    `json:"item_size,omitempty"`
	MIME     *string   `json:"item_mime_type,omitempty"`
	Parent   string    `json:"parent_id,omitempty"`
	Modified time.Time `json:"modified_at"`
}

type favoriteStats struct {
	Requested      int   `json:"requested"`
	Inserted       int64 `json:"inserted"`
	AlreadyExisted int64 `json:"already_existed"`
}

type favoriteBatch struct {
	Stats     favoriteStats  `json:"stats"`
	Favorites []favoriteWire `json:"favorites"`
}

func (s Store) SaveLibrary(ctx context.Context, p contract.Principal, c library.Collection, target library.Target) error {
	_, err := s.saveLibrary(ctx, p, c, []library.Target{target}, false)
	return err
}

func (s Store) BatchFavorites(ctx context.Context, p contract.Principal, targets []library.Target) (any, error) {
	return s.saveLibrary(ctx, p, library.Favorites, targets, true)
}

func (s Store) saveLibrary(ctx context.Context, p contract.Principal, c library.Collection, targets []library.Target, batch bool) (any, error) {
	if (c != library.Favorites && c != library.Recent) || len(targets) < 1 || len(targets) > 200 {
		return nil, upload.ErrInvalid
	}
	ids, kinds := make([]string, 0, len(targets)), make([]string, 0, len(targets))
	for _, target := range targets {
		if !target.Valid() {
			return nil, upload.ErrInvalid
		}
		ids, kinds = append(ids, target.ID), append(kinds, target.Kind)
	}
	result := favoriteBatch{Stats: favoriteStats{Requested: len(targets)}, Favorites: []favoriteWire{}}
	err := s.libraryWrite(ctx, p, func(tx pgx.Tx) error {
		const input = `unnest($2::uuid[],$3::text[]) AS i(id,kind)
		 JOIN oxi_go.nodes n ON (n.id,n.kind)=(i.id,i.kind)`
		var allowed int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+input+` WHERE NOT n.trashed AND `+libraryPermission,
			p.UserID, ids, kinds).Scan(&allowed); err != nil {
			return err
		}
		if allowed != len(targets) {
			return upload.ErrNotFound
		}
		conflict := "DO NOTHING"
		if c == library.Recent {
			if err := lockRecent(ctx, tx, p); err != nil {
				return err
			}
			conflict = "DO UPDATE SET marked_at=greatest(oxi_go.library_marks.marked_at,excluded.marked_at)"
		}
		tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.library_marks(actor_id,node_id,collection)
		 SELECT DISTINCT $1::uuid,n.id,$4::text FROM `+input+` ORDER BY n.id
		 ON CONFLICT(actor_id,collection,node_id) `+conflict, p.UserID, ids, kinds, c)
		if err != nil {
			return err
		}
		if c == library.Recent {
			_, err := tx.Exec(ctx, `DELETE FROM oxi_go.library_marks WHERE id IN (
			 SELECT id FROM oxi_go.library_marks WHERE actor_id=$1 AND collection='recent'
			 ORDER BY marked_at DESC,node_id DESC OFFSET 50)`, p.UserID)
			return err
		}
		if !batch {
			return nil
		}
		result.Stats.Inserted = tag.RowsAffected()
		result.Stats.AlreadyExisted = int64(len(targets)) - result.Stats.Inserted
		rows, err := tx.Query(ctx, `SELECT m.id,n.id,n.kind,m.marked_at,`+category+`,
		 n.name,o.size,v.mime,coalesce(n.parent_id::text,''),`+libraryModified+metadataRelation+`
		 JOIN oxi_go.library_marks m ON m.node_id=n.id AND m.actor_id=$1 AND m.collection='favorites'
		 WHERE NOT n.trashed AND `+libraryPermission+`
		 ORDER BY m.marked_at DESC,n.id DESC`, p.UserID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item := favoriteWire{UserID: p.UserID}
			if err := rows.Scan(&item.ID, &item.Target.ID, &item.Kind, &item.Created, &item.Category,
				&item.Name, &item.Size, &item.MIME, &item.Parent, &item.Modified); err != nil {
				return err
			}
			result.Favorites = append(result.Favorites, item)
		}
		return rows.Err()
	})
	return result, err
}

func (s Store) RemoveLibrary(ctx context.Context, p contract.Principal, c library.Collection, target library.Target) error {
	if (c != library.Favorites && c != library.Recent) || !target.Valid() {
		return upload.ErrInvalid
	}
	return s.libraryWrite(ctx, p, func(tx pgx.Tx) error {
		if c == library.Recent {
			if err := lockRecent(ctx, tx, p); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `DELETE FROM oxi_go.library_marks m USING oxi_go.nodes n
		 WHERE m.node_id=n.id AND m.actor_id=$1 AND m.collection=$2 AND (n.id,n.kind)=($3,$4)`,
			p.UserID, c, target.ID, target.Kind)
		if err == nil && tag.RowsAffected() == 0 {
			return upload.ErrNotFound
		}
		return err
	})
}

func (s Store) ClearRecent(ctx context.Context, p contract.Principal) error {
	return s.libraryWrite(ctx, p, func(tx pgx.Tx) error {
		if err := lockRecent(ctx, tx, p); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM oxi_go.library_marks WHERE actor_id=$1 AND collection='recent'`, p.UserID)
		return err
	})
}

// A per-actor transaction lock keeps recording and pruning atomic across
// concurrent browser sessions. Clear and removal use the same order.
func lockRecent(ctx context.Context, tx pgx.Tx, p contract.Principal) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('oxicloud:library:recent:' || $1::text,0))`, p.UserID)
	return err
}

func (s Store) ListLibrary(ctx context.Context, p contract.Principal, c library.Collection, q library.PageQuery) (any, error) {
	var mark string
	switch c {
	case library.Favorites:
		mark = "favorited_at"
	case library.Recent:
		mark = "accessed_at"
	default:
		return nil, upload.ErrInvalid
	}
	order := libraryAxis(q, mark)
	cursor := q.Cursor
	q.Cursor = ""
	pos, err := librarySort(library.PageQuery{Cursor: cursor, Limit: q.Limit}, order, []any{c, q}, p.UserID)
	q.Cursor = cursor
	if err != nil || q.Limit < 1 {
		return nil, upload.ErrInvalid
	}
	type item struct {
		libraryResource
		Favorited *time.Time `json:"favorited_at,omitempty"`
		Accessed  *time.Time `json:"accessed_at,omitempty"`
	}
	page := libraryPage[item]{Items: []item{}}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.BeginRead(ctx, tx, p); err != nil {
			return err
		}
		var marks []*time.Time
		resources, next, err := s.libraryRows(ctx, tx, p, q, pos, order, "", ",m.marked_at",
			` JOIN oxi_go.library_marks m ON m.node_id=n.id AND m.actor_id=$1 AND m.collection=$2
			   JOIN oxi_go.users u ON u.id=n.owner_id`,
			`NOT n.trashed AND ($3::text[] IS NULL OR n.kind=ANY($3)) AND `+libraryPermission,
			[]any{p.UserID, c, q.Kinds}, func() []any {
				stamp := new(time.Time)
				marks = append(marks, stamp)
				return []any{stamp}
			})
		if err != nil {
			return err
		}
		for i, resource := range resources {
			row := item{libraryResource: resource}
			if c == library.Favorites {
				row.Favorited = marks[i]
			} else {
				row.Accessed = marks[i]
			}
			page.Items = append(page.Items, row)
		}
		page.Next = next
		return nil
	})
	return page, err
}
