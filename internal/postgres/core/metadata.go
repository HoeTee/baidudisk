package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	pginbox "github.com/AtalayaLabs/OxiCloud/internal/postgres/notifications"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

const metadataColumns = `n.id,coalesce(n.parent_id::text,''),n.drive_id,n.owner_id,n.name,n.kind,
 n.created_at,n.modified_at,coalesce(v.mime,''),coalesce(o.size,0),
 coalesce(v.id::text,''),coalesce(encode(o.sha256,'hex'),''),
 EXISTS(SELECT FROM oxi_go.grants g WHERE g.node_id=n.id AND g.user_id IS DISTINCT FROM n.owner_id),
 ` + category

const metadataRelation = ` FROM oxi_go.nodes n LEFT JOIN oxi_go.versions v ON v.id=n.current_version
 LEFT JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key)`

const selectMetadata = `SELECT ` + metadataColumns + metadataRelation

func (s Store) favoriteColumn(actor string) string {
	if !s.LibraryMarks {
		return "false"
	}
	return strings.Replace(libraryFavorite, "$1", actor, 1)
}

func scanFavorite(row pgx.Row, extra ...any) (Item, error) {
	var favorite bool
	item, err := scanItem(row, append([]any{&favorite}, extra...)...)
	item.Favorite = favorite
	return item, err
}

const category = `CASE
 WHEN n.kind='folder' THEN 'Folder'
 WHEN v.mime LIKE 'image/%' THEN 'Image'
 WHEN v.mime LIKE 'video/%' THEN 'Video'
 WHEN v.mime LIKE 'audio/%' THEN 'Audio'
 WHEN v.mime='application/pdf' THEN 'PDF'
 WHEN v.mime='application/zip' THEN 'Archive'
 WHEN v.mime='text/markdown' THEN 'Markdown'
 WHEN v.mime LIKE 'text/%' THEN 'Text'
 ELSE 'Unknown' END`

type Item struct {
	ID        string    `json:"id"`
	ParentID  string    `json:"parent_id,omitempty"`
	DriveID   string    `json:"drive_id"`
	OwnerID   string    `json:"owner_id"`
	CreatedBy string    `json:"created_by"`
	Name      string    `json:"name"`
	Created   time.Time `json:"created_at"`
	Modified  time.Time `json:"modified_at"`
	FolderID  string    `json:"folder_id,omitempty"`
	MIME      string    `json:"mime_type,omitempty"`
	Size      int64     `json:"size"`
	VersionID string    `json:"version_id,omitempty"`
	SHA256    string    `json:"sha256,omitempty"`
	Kind      string    `json:"type"`
	Category  string    `json:"category"`
	ETag      string    `json:"etag"`
	Shared    bool      `json:"is_shared"`
	Favorite  bool      `json:"is_favorite"`
}

func scanItem(row pgx.Row, extra ...any) (Item, error) {
	var item Item
	err := row.Scan(append([]any{&item.ID, &item.ParentID, &item.DriveID, &item.OwnerID, &item.Name, &item.Kind,
		&item.Created, &item.Modified, &item.MIME, &item.Size, &item.VersionID, &item.SHA256, &item.Shared, &item.Category}, extra...)...)
	item.CreatedBy = item.OwnerID
	if item.Kind == "file" {
		item.FolderID, item.ParentID = item.ParentID, ""
		item.ETag = contract.VersionID(item.VersionID).ETag()
	} else {
		item.ETag = fmt.Sprintf("\"f-%s-%d\"", item.ID, item.Modified.UnixMicro())
	}
	return item, err
}

func readItem(ctx context.Context, tx pgx.Tx, id string) (Item, error) {
	return scanItem(tx.QueryRow(ctx, selectMetadata+` WHERE n.id=$1 AND NOT n.trashed`, id))
}

type ChangedFile struct {
	Item
	ContentHash string `json:"content_hash"`
	Path        string `json:"path"`
}

func (s Store) ChangesMetadata(ctx context.Context, tx pgx.Tx, p contract.Principal, ids []string) (map[string]ChangedFile, error) {
	// A direct grant can make the file visible while its parent names remain private.
	rows, err := tx.Query(ctx, `WITH RECURSIVE paths(file_id,parent_id,parts,seen) AS (
	 SELECT id,parent_id,ARRAY[name],ARRAY[id] FROM oxi_go.nodes
	 WHERE id=ANY($1::uuid[]) AND NOT trashed
	 UNION ALL
	 SELECT paths.file_id,folder.parent_id,array_prepend(folder.name,paths.parts),paths.seen || folder.id
	 FROM paths JOIN oxi_go.nodes folder ON folder.id=paths.parent_id
	 WHERE folder.parent_id IS NOT NULL AND NOT folder.trashed AND NOT folder.id=ANY(paths.seen)
	  AND oxi_go.permission(folder.id,$2,folder.drive_id,false)>=1
	), deepest AS (
	 SELECT DISTINCT ON (file_id) file_id, '/' || array_to_string(parts,'/') AS relative_path
	 FROM paths ORDER BY file_id,cardinality(parts) DESC
	)
	SELECT `+metadataColumns+`,`+s.favoriteColumn("$2")+`,deepest.relative_path`+metadataRelation+`
	JOIN deepest ON deepest.file_id=n.id`, ids, p.UserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make(map[string]ChangedFile, len(ids))
	for rows.Next() {
		var path string
		item, err := scanFavorite(rows, &path)
		if err != nil {
			return nil, err
		}
		items[item.ID] = ChangedFile{Item: item, ContentHash: item.SHA256, Path: path}
	}
	return items, rows.Err()
}

func (s Store) Metadata(ctx context.Context, p contract.Principal, id, kind string) (item Item, err error) {
	err = s.catalogTx(ctx, p, false, func(tx pgx.Tx) error {
		if _, err := require(ctx, tx, p, id, kind, readLevel, false); err != nil {
			return err
		}
		item, err = scanFavorite(tx.QueryRow(ctx, `SELECT `+metadataColumns+`,`+s.favoriteColumn("$2")+metadataRelation+
			` WHERE n.id=$1 AND NOT n.trashed AND $2::uuid IS NOT NULL`, id, p.UserID))
		return err
	})
	return
}

func (s Store) catalogTx(ctx context.Context, p contract.Principal, write bool, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		expires, err := s.lockIdentity(ctx, tx, p, write)
		if err != nil {
			return err
		}
		var live bool
		if err = tx.QueryRow(ctx, `SELECT $1::timestamptz>clock_timestamp()`, expires).Scan(&live); err != nil {
			return err
		}
		if !live {
			return ErrSession
		}
		return fn(tx)
	})
}

func (s Store) CheckBrowserAccess(ctx context.Context, p contract.Principal) error {
	if !s.BrowserIdentity {
		return nil
	}
	return s.catalogTx(ctx, p, false, func(pgx.Tx) error { return nil })
}

func (s Store) CreateFolder(ctx context.Context, p contract.Principal, parentID, name string) (item Item, err error) {
	name, err = NormalizeName(name)
	if err != nil {
		return
	}
	err = s.catalogTx(ctx, p, true, func(tx pgx.Tx) error {
		var locked string
		if err := tx.QueryRow(ctx, `SELECT id FROM oxi_go.nodes WHERE id=$1 FOR UPDATE`, parentID).Scan(&locked); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		parent, err := require(ctx, tx, p, parentID, "folder", writeLevel, false)
		if err != nil {
			return err
		}
		if _, err = uniqueName(ctx, tx, parentID, name, contract.Fail); err != nil {
			return err
		}
		id := NewID()
		if _, err = tx.Exec(ctx, `INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id) VALUES($1,$2,$3,'folder',$4,$5)`, id, parent.drive, parentID, name, p.UserID); err != nil {
			return err
		}
		if s.FolderInvalidations {
			if err := pginbox.EnqueueFolderInvalidation(ctx, tx, id, parentID); err != nil {
				return err
			}
		}
		item, err = readItem(ctx, tx, id)
		return err
	})
	return
}

type Resource struct {
	Kind string `json:"resource_type"`
	Item Item   `json:"resource"`
}

type Page struct {
	Items []Resource `json:"items"`
	Next  *string    `json:"next_cursor"`
}

type PageQuery struct {
	Order, Cursor string
	Limit         int
	Reverse       bool
}

func (s Store) Listing(ctx context.Context, p contract.Principal, parentID string, q PageQuery) (page Page, err error) {
	page.Items = []Resource{}
	order, ok := map[string]string{
		"name": "n.name", "type": category,
		"created_at":  "to_char(n.created_at AT TIME ZONE 'UTC','YYYYMMDDHH24MISSUS')",
		"modified_at": "to_char(n.modified_at AT TIME ZONE 'UTC','YYYYMMDDHH24MISSUS')",
		"size":        "lpad(coalesce(o.size,0)::text,16,'0')",
	}[q.Order]
	if !ok || q.Limit < 1 || q.Limit > 500 {
		return page, upload.ErrInvalid
	}
	comparison, direction := ">", "ASC"
	if q.Reverse {
		comparison, direction = "<", "DESC"
	}
	cursor := []string{q.Order, direction, "", "00000000-0000-0000-0000-000000000000"}
	if q.Cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil || len(decoded) > 1024 || json.Unmarshal(decoded, &cursor) != nil || len(cursor) != 4 || cursor[0] != q.Order || cursor[1] != direction || !upload.IsUUID(cursor[3]) {
			return page, upload.ErrInvalid
		}
	}
	err = s.catalogTx(ctx, p, false, func(tx pgx.Tx) error {
		folder, err := require(ctx, tx, p, parentID, "folder", readLevel, false)
		if err != nil {
			return err
		}
		sortKey := "(" + order + `) COLLATE "C"`
		selectSorted := `SELECT ` + metadataColumns + `,` + s.favoriteColumn("$2") + `,` + sortKey + ` AS sort_key` + metadataRelation
		// require already proved the parent folder is live and caller has >= readLevel
		// on its lineage under policy_fence FOR SHARE; because oxi_go.permission is
		// monotonic over ancestors for non-trashed children in the same drive,
		// repeating oxi_go.permission per child row is redundant and degrades O(users).
		rows, err := tx.Query(ctx, selectSorted+`
   WHERE n.parent_id=$1 AND n.drive_id=$7 AND NOT n.trashed
   AND ($3 OR (`+sortKey+`,n.id) `+comparison+` ($4::text COLLATE "C",$5::uuid))
   ORDER BY sort_key `+direction+`,n.id `+direction+` LIMIT $6`, parentID, p.UserID, q.Cursor == "", cursor[2], cursor[3], q.Limit+1, folder.drive)
		if err != nil {
			return err
		}
		defer rows.Close()
		var lastKey, lastID string
		for rows.Next() {
			if len(page.Items) == q.Limit {
				encoded, _ := json.Marshal([]string{q.Order, direction, lastKey, lastID})
				value := base64.RawURLEncoding.EncodeToString(encoded)
				page.Next = &value
				break
			}
			item, err := scanFavorite(rows, &lastKey)
			if err != nil {
				return err
			}
			lastID = item.ID
			page.Items = append(page.Items, Resource{item.Kind, item})
		}
		return rows.Err()
	})
	return
}

type Ancestors struct {
	Items  []Item         `json:"ancestors"`
	Source map[string]any `json:"access_source"`
}

func (s Store) Ancestors(ctx context.Context, p contract.Principal, id string) (result Ancestors, err error) {
	err = s.catalogTx(ctx, p, false, func(tx pgx.Tx) error {
		n, err := require(ctx, tx, p, id, "folder", readLevel, false)
		if err != nil {
			return err
		}
		for current := n.id; current != ""; {
			item, err := readItem(ctx, tx, current)
			if err != nil {
				return err
			}
			if _, err = require(ctx, tx, p, item.ID, "folder", readLevel, false); errors.Is(err, ErrMissing) {
				break
			} else if err != nil {
				return err
			}
			result.Items = append(result.Items, item)
			current = item.ParentID
		}
		for i, j := 0, len(result.Items)-1; i < j; i, j = i+1, j-1 {
			result.Items[i], result.Items[j] = result.Items[j], result.Items[i]
		}
		if len(result.Items) == 0 {
			return ErrMissing
		}
		result.Source = map[string]any{"kind": "direct_share"}
		if result.Items[0].ParentID == "" {
			var kind, name string
			if err := tx.QueryRow(ctx, `SELECT kind,name FROM oxi_go.drives WHERE id=$1`, n.drive).Scan(&kind, &name); err != nil {
				return err
			}
			result.Source = map[string]any{"kind": "drive", "drive": map[string]string{"id": n.drive, "kind": kind, "name": name}}
		}
		return nil
	})
	return
}

// drivePolicyBag resolves a drive's effective policy next to its row. The
// bag is read through to_jsonb(d), so a catalog without revision 12 still
// lists drives and falls back to the column-backed knobs, which stay the
// enforced truth even when they were written by hand. jsonb || is strict,
// so the missing key is coalesced to an empty object first; without that
// the whole bag were NULL and every knob read as false.
func (s Store) drivePolicyBag() string {
	bag := `(SELECT coalesce(to_jsonb(d)->'policy_effective','{}'::jsonb) || jsonb_build_object('read_only',NOT d.writable`
	if s.PublicSharing {
		bag += `,'forbid_public_links',d.forbid_public_links,'require_public_link_password',d.require_public_link_password,
		 'max_public_link_days',d.max_public_link_days`
	}
	return "JOIN LATERAL " + bag + ") AS bag) e ON true"
}

// drivePolicyJSON is the policy object of a drive DTO. forbidSharing is a
// SQL boolean for a platform-level sharing refusal, which no knob can lift.
func (s Store) drivePolicyJSON(forbidSharing string) string {
	knob := func(key string) string { return "coalesce((e.bag->>'" + key + "')::boolean,false)" }
	policies := `'forbid_sharing',(` + forbidSharing + `) OR ` + knob("forbid_sharing")
	for _, key := range []string{"forbid_external_sharing", "forbid_cross_drive_move", "forbid_owner_role_change", "include_in_photo_index", "include_in_music_index"} {
		policies += `,'` + key + `',` + knob(key)
	}
	policies += `,'read_only',` + knob("read_only")
	if !s.PublicSharing {
		return "json_build_object(" + policies + ",'forbid_public_links',true)"
	}
	return "json_build_object(" + policies + `,'forbid_public_links',` + knob("forbid_public_links") +
		`,'require_public_link_password',` + knob("require_public_link_password") +
		`,'max_public_link_days',(e.bag->>'max_public_link_days')::integer)`
}

func (s Store) Drives(ctx context.Context, p contract.Principal) (result []json.RawMessage, err error) {
	result = []json.RawMessage{}
	err = s.catalogTx(ctx, p, false, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT json_build_object('id',d.id,'kind',d.kind,'name',d.name,'root_folder_id',d.root_id,
   'default_for_user',d.default_for,'used_bytes',q.used,'quota_bytes',CASE WHEN $2 THEN nullif(q.quota,9007199254740991) ELSE q.quota END,
   'policies',`+s.drivePolicyJSON("NOT $2")+`,
    'caller_role',CASE a.level WHEN 3 THEN 'owner' WHEN 2 THEN 'editor' ELSE 'viewer' END,
    'created_at',d.created_at,'updated_at',d.created_at)
   FROM (`+visibleRoots+`) roots JOIN oxi_go.drives d ON d.root_id=roots.node_id
   JOIN oxi_go.drive_quota q ON q.id=d.id
   `+s.drivePolicyBag()+`
   JOIN LATERAL (SELECT oxi_go.permission(d.root_id,$1,d.id,false) AS level) a ON a.level>0
   ORDER BY (d.default_for=$1) DESC NULLS LAST,d.id`, p.UserID, s.BrowserIdentity)
		if err != nil {
			return err
		}
		result, err = pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
		if result == nil && err == nil {
			result = []json.RawMessage{}
		}
		return err
	})
	return
}

const visibleRoots = `SELECT node_id FROM oxi_go.grants WHERE user_id=$1
 UNION SELECT g.node_id FROM oxi_go.members m JOIN oxi_go.grants g ON g.group_id=m.group_id WHERE m.user_id=$1`

func (s Store) FolderRoots(ctx context.Context, p contract.Principal) (items []Item, err error) {
	items = []Item{}
	err = s.catalogTx(ctx, p, false, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+metadataColumns+`,`+s.favoriteColumn("$1")+metadataRelation+` JOIN oxi_go.drives d ON d.root_id=n.id JOIN (`+visibleRoots+`) roots ON roots.node_id=n.id
   WHERE NOT n.trashed AND oxi_go.permission(n.id,$1,n.drive_id,false)>0 ORDER BY (d.default_for=$1) DESC NULLS LAST,n.name`, p.UserID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanFavorite(rows)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	return
}

type PreflightFolder struct {
	ID   string `json:"id"`
	Path string `json:"relative_path"`
}

type PreflightFile struct {
	Item
	Path   string `json:"relative_path"`
	Update bool   `json:"can_update"`
}

type KindConflict struct {
	Path     string `json:"relative_path"`
	Existing string `json:"existing_kind"`
	ID       string `json:"existing_id"`
}

type Preflight struct {
	Supported bool              `json:"supported"`
	Folders   []PreflightFolder `json:"existing_folders"`
	Files     []PreflightFile   `json:"existing_files"`
	Conflicts []KindConflict    `json:"kind_conflicts"`
}

func (s Store) Preflight(ctx context.Context, p contract.Principal, id string, paths []string) (result Preflight, err error) {
	result = Preflight{true, []PreflightFolder{}, []PreflightFile{}, []KindConflict{}}
	if len(paths) > 500 {
		return result, upload.ErrInvalid
	}
	err = s.catalogTx(ctx, p, true, func(tx pgx.Tx) error {
		if _, err := require(ctx, tx, p, id, "folder", writeLevel, false); err != nil {
			return err
		}
		reportedFolders := make(map[string]bool)
		reportedConflicts := make(map[string]bool)
		type slot struct{ parent, name string }
		type existing struct {
			item  Item
			level int
		}
		cache := make(map[slot]existing)
		for _, relative := range paths {
			if len(relative) > 4096 {
				return upload.ErrInvalid
			}
			parts := strings.Split(relative, "/")
			if len(parts) > 64 {
				return upload.ErrInvalid
			}
			canonical := make([]string, 0, len(parts))
			for _, part := range parts {
				clean, err := NormalizeName(part)
				if err != nil {
					return err
				}
				canonical = append(canonical, clean)
			}
			parent := id
			for index, name := range canonical {
				key := slot{parent, name}
				found, known := cache[key]
				if !known {
					var err error
					found.item, err = scanItem(tx.QueryRow(ctx, selectMetadata+` WHERE n.parent_id=$1 AND n.name=$2 AND NOT n.trashed`, parent, name))
					if err != nil && !errors.Is(err, pgx.ErrNoRows) {
						return err
					}
					if err == nil {
						n := node{id: found.item.ID, drive: found.item.DriveID}
						if found.level, err = permission(ctx, tx, p, n, false); err != nil {
							return err
						}
					}
					cache[key] = found
				}
				if found.item.ID == "" {
					break
				}
				prefix := strings.Join(parts[:index+1], "/")
				final := index == len(parts)-1
				if found.level == 0 {
					return ErrMissing
				}
				if final && found.item.Kind == "file" {
					result.Files = append(result.Files, PreflightFile{found.item, relative, found.level >= writeLevel})
				} else if (final && found.item.Kind == "folder") || (!final && found.item.Kind == "file") {
					if !reportedConflicts[prefix] {
						result.Conflicts = append(result.Conflicts, KindConflict{prefix, found.item.Kind, found.item.ID})
						reportedConflicts[prefix] = true
					}
					break
				} else if !reportedFolders[prefix] {
					result.Folders = append(result.Folders, PreflightFolder{found.item.ID, prefix})
					reportedFolders[prefix] = true
				}
				parent = found.item.ID
			}
		}
		return nil
	})
	return
}
