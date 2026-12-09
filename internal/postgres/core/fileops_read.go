package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/fileops"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

func (s Store) ListFiles(ctx context.Context, p contract.Principal, folder string) (any, error) {
	if folder != "" && !operations.ValidID(folder) {
		return nil, upload.ErrInvalid
	}
	files := make([]ChangedFile, 0)
	err := s.catalogTx(ctx, p, false, func(tx pgx.Tx) error {
		if folder == "" {
			if err := tx.QueryRow(ctx, `SELECT root_id FROM oxi_go.drives WHERE default_for=$1`, p.UserID).Scan(&folder); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrMissing
				}
				return err
			}
		}
		n, err := require(ctx, tx, p, folder, "folder", readLevel, false)
		if err != nil {
			return err
		}
		parents, err := s.ChangesMetadata(ctx, tx, p, []string{folder})
		if err != nil {
			return err
		}
		prefix := parents[folder].Path
		if n.parent == "" {
			prefix = ""
		}
		rows, err := tx.Query(ctx, selectMetadata+` WHERE n.parent_id=$1 AND n.kind='file' AND NOT n.trashed
			ORDER BY n.name,n.id`, folder)
		if err != nil {
			return err
		}
		files, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ChangedFile, error) {
			item, err := scanItem(r)
			return ChangedFile{Item: item, ContentHash: item.SHA256, Path: prefix + "/" + item.Name}, err
		})
		return err
	})
	return files, fileOpError(err)
}

type trashItem struct {
	Resource  fileOpItem `json:"resource"`
	Kind      string     `json:"resource_type"`
	Drive     string     `json:"drive_id"`
	TrashedAt time.Time  `json:"trashed_at"`
	ExpiresAt *time.Time `json:"expires_at"`
	Tag       string     `json:"trash_etag"`
}

type fileOpItem struct {
	ChangedFile
	TreeModified *time.Time `json:"tree_modified_at,omitempty"`
}

func (s Store) fileOpItem(ctx context.Context, tx pgx.Tx, p contract.Principal, n node) (fileOpItem, error) {
	items, err := s.ChangesMetadata(ctx, tx, p, []string{n.id})
	if err != nil {
		return fileOpItem{}, err
	}
	item, ok := items[n.id]
	if !ok {
		return fileOpItem{}, ErrMissing
	}
	result := fileOpItem{ChangedFile: item}
	if n.kind == "folder" {
		var modified time.Time
		err = tx.QueryRow(ctx, `WITH RECURSIVE live(id,modified_at) AS (
			SELECT id,modified_at FROM oxi_go.nodes WHERE id=$1
			UNION ALL
			SELECT n.id,n.modified_at FROM oxi_go.nodes n JOIN live ON n.parent_id=live.id WHERE NOT n.trashed
		) SELECT max(modified_at) FROM live`, n.id).Scan(&modified)
		result.TreeModified = &modified
	}
	return result, err
}

type trashPage struct {
	Items []trashItem `json:"items"`
	Next  string      `json:"next_cursor,omitempty"`
}

type trashPosition struct {
	Order, Kinds, Value, ID string
	Reverse                 bool
}

const fileOpVisibleDrives = `SELECT d.id FROM (` + visibleRoots + `) roots
	JOIN oxi_go.drives d ON d.root_id=roots.node_id
	WHERE oxi_go.permission(d.root_id,$1,d.id,false)`

func (s Store) ListTrash(ctx context.Context, p contract.Principal, q fileops.TrashQuery) (any, error) {
	axis, cursorType := "", ""
	switch q.Order {
	case "expires_at":
		// No automatic expiration is installed. All items have the same
		// expiry, so use trash time and ID as the stable tie-breakers.
		axis, cursorType = "n.trashed_at", "timestamptz"
	case "trashed_at":
		axis, cursorType = "n.trashed_at", "timestamptz"
	case "name":
		axis, cursorType = "n.name", "text"
	case "type":
		axis, cursorType = category+` COLLATE "C"`, "text"
	case "size":
		axis, cursorType = "coalesce(o.size,0)", "bigint"
	default:
		return nil, upload.ErrInvalid
	}
	if q.Limit < 1 || q.Limit > 200 || len(q.Kinds) > 2 || len(q.Cursor) > 2048 {
		return nil, upload.ErrInvalid
	}
	kinds := slices.Clone(q.Kinds)
	for _, kind := range kinds {
		if kind != "file" && kind != "folder" {
			return nil, upload.ErrInvalid
		}
	}
	slices.Sort(kinds)
	kindsKey := strings.Join(slices.Compact(kinds), ",")
	position := trashPosition{Order: q.Order, Kinds: kindsKey, Reverse: q.Reverse}
	query := `WITH visible AS MATERIALIZED (` + fileOpVisibleDrives + `>=1)
		SELECT ` + metadataColumns + `,n.trashed_at,(` + axis + `)::text` + metadataRelation + `
		JOIN visible ON visible.id=n.drive_id
		WHERE n.trashed
		AND ($3='' OR n.kind=ANY(string_to_array($3,',')))`
	args := []any{p.UserID, q.Limit + 1, kindsKey}
	operator, direction := ">", " ASC"
	if q.Reverse {
		operator, direction = "<", " DESC"
	}
	if q.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil || json.Unmarshal(raw, &position) != nil ||
			position.Order != q.Order || position.Kinds != kindsKey || position.Reverse != q.Reverse ||
			!operations.ValidID(position.ID) || !validTrashSortValue(position.Value, cursorType) {
			return nil, upload.ErrInvalid
		}
		query += ` AND ((` + axis + `),n.id) ` + operator + ` (($4::text)::` + cursorType + `,$5::uuid)`
		args = append(args, position.Value, position.ID)
	}
	query += ` ORDER BY ` + axis + direction + `,n.id` + direction + ` LIMIT $2`
	page := trashPage{Items: make([]trashItem, 0, q.Limit)}
	err := s.catalogTx(ctx, p, false, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if len(page.Items) == q.Limit {
				raw, err := json.Marshal(position)
				if err != nil {
					return err
				}
				page.Next = base64.RawURLEncoding.EncodeToString(raw)
				break
			}
			var at time.Time
			item, err := scanItem(rows, &at, &position.Value)
			if err != nil {
				return err
			}
			if cursorType == "timestamptz" {
				position.Value = at.UTC().Format(time.RFC3339Nano)
			}
			position.ID = item.ID
			resource := fileOpItem{ChangedFile: ChangedFile{Item: item, ContentHash: item.SHA256}}
			if item.Kind == "folder" {
				resource.TreeModified = &item.Modified
			}
			page.Items = append(page.Items, trashItem{
				Resource: resource, Kind: item.Kind, Drive: item.DriveID, TrashedAt: at, Tag: trashETag(item.ID, at),
			})
		}
		return rows.Err()
	})
	return page, fileOpError(err)
}

func validTrashSortValue(value, kind string) bool {
	switch kind {
	case "bigint":
		_, err := strconv.ParseInt(value, 10, 64)
		return err == nil
	case "timestamptz":
		_, err := time.Parse(time.RFC3339Nano, value)
		return err == nil
	default:
		return len(value) <= 255 && !strings.ContainsRune(value, 0)
	}
}
