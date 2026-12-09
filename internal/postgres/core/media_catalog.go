package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/media"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

// MediaTx keeps live session and policy locks through a media catalog operation.
func (s Store) MediaTx(ctx context.Context, p contract.Principal, write, sharing bool, fn func(pgx.Tx) error) error {
	err := s.catalogTx(ctx, p, write, func(tx pgx.Tx) error {
		if sharing {
			var allowed bool
			err := tx.QueryRow(ctx, `SELECT ('sharing:rw'=ANY(scopes) OR (NOT $2 AND 'sharing:ro'=ANY(scopes)))
				FROM oxi_go.sessions WHERE id=$1`, p.SessionID, write).Scan(&allowed)
			if err != nil {
				return err
			}
			if !allowed {
				return ErrScope
			}
		}
		return fn(tx)
	})
	switch {
	case errors.Is(err, ErrSession):
		return download.ErrUnauthenticated
	case errors.Is(err, ErrScope):
		return download.ErrForbidden
	case errors.Is(err, identity.ErrPasswordPending):
		return download.ErrPasswordPending
	default:
		return downloadError(err)
	}
}

// MediaFile checks current file authority inside a catalog transaction.
func (s Store) MediaFile(ctx context.Context, tx pgx.Tx, p contract.Principal, file string) (Item, error) {
	item, err := scanItem(tx.QueryRow(ctx, selectMetadata+`
		WHERE n.id=$1 AND n.kind='file' AND NOT n.trashed AND v.backend=$2 AND NOT o.deleting
		AND oxi_go.permission(n.id,$3,n.drive_id,false)>=1`, file, objectstore.Backend, p.UserID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Item{}, download.ErrNotFound
	}
	return item, err
}

type photoCursor struct {
	At                 time.Time
	ID                 string
	Kind, Order, Drive string
	Reverse            bool
	FavoriteOnly       bool
}

func (s Store) Photos(ctx context.Context, p contract.Principal, q media.PhotoQuery) (page media.PhotoPage, err error) {
	page.Items = []media.PhotoItem{}
	if q.Limit < 1 || q.Limit > 200 || q.Drive != "" && !upload.IsUUID(q.Drive) || len(q.Cursor) > 1024 {
		return page, download.ErrInvalid
	}
	position := photoCursor{Kind: q.Kind, Order: q.Order, Drive: q.Drive, Reverse: q.Reverse, FavoriteOnly: q.FavoriteOnly}
	if q.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil || json.Unmarshal(raw, &position) != nil || !upload.IsUUID(position.ID) || position.At.IsZero() ||
			position.Kind != q.Kind || position.Order != q.Order || position.Drive != q.Drive || position.Reverse != q.Reverse ||
			position.FavoriteOnly != q.FavoriteOnly {
			return page, download.ErrInvalid
		}
	}
	axis := "n.modified_at"
	switch q.Order {
	case "created_at":
		axis = "n.created_at"
	case "modified_at", "captured_at":
	default:
		return page, download.ErrInvalid
	}
	mimes := []string{"image/png", "video/webm", "video/mp4"}
	switch q.Kind {
	case "all":
	case "photo":
		mimes = mimes[:1]
	case "video":
		mimes = mimes[1:]
	default:
		return page, download.ErrInvalid
	}
	args := []any{p.UserID, q.Drive, mimes, objectstore.Backend, q.Limit + 1}
	query := `WITH visible_drives AS MATERIALIZED (
		SELECT DISTINCT node.drive_id FROM (` + visibleRoots + `) grants
		JOIN oxi_go.nodes node ON node.id=grants.node_id
	) SELECT ` + metadataColumns + `,` + s.favoriteColumn("$1") + `,` + axis + metadataRelation + `
		JOIN visible_drives d ON d.drive_id=n.drive_id
		WHERE n.kind='file' AND NOT n.trashed AND NOT o.deleting AND v.backend=$4 AND v.mime=ANY($3::text[])
		AND ($2='' OR n.drive_id=nullif($2,'')::uuid)
		AND oxi_go.permission(n.id,$1,n.drive_id,false)>=1`
	if q.FavoriteOnly {
		query += ` AND ` + s.favoriteColumn("$1")
	}
	operator, direction := "<", " DESC"
	if q.Reverse {
		operator, direction = ">", " ASC"
	}
	if position.ID != "" {
		query += ` AND (` + axis + `,n.id)` + operator + `($6,$7)`
		args = append(args, position.At, position.ID)
	}
	query += ` ORDER BY ` + axis + direction + `,n.id` + direction + ` LIMIT $5`
	err = s.MediaTx(ctx, p, false, false, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout='2s'"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		type row struct {
			Item
			Date time.Time
		}
		pageRows, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
			var data row
			data.Item, err = scanFavorite(r, &data.Date)
			return data, err
		})
		if err != nil {
			return err
		}
		if len(pageRows) > q.Limit {
			pageRows = pageRows[:q.Limit]
			last := pageRows[len(pageRows)-1]
			position.At, position.ID = last.Date, last.ID
			raw, err := json.Marshal(position)
			if err != nil {
				return err
			}
			page.Next = base64.RawURLEncoding.EncodeToString(raw)
		}
		ids := make([]string, 0, len(pageRows))
		for _, item := range pageRows {
			ids = append(ids, item.ID)
		}
		resources, err := s.ChangesMetadata(ctx, tx, p, ids)
		if err != nil {
			return err
		}
		for _, item := range pageRows {
			// Retain the exact row used for sorting and choose the visible path
			// separately. The path helper cannot replace versioned row fields.
			entry := ChangedFile{Item: item.Item, ContentHash: item.SHA256, Path: resources[item.ID].Path}
			page.Items = append(page.Items, media.PhotoItem{Resource: entry, ResourceType: "file", SortDate: item.Date.UTC()})
		}
		return nil
	})
	return page, err
}
