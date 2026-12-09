package notifications

import (
	"context"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	inbox "github.com/AtalayaLabs/OxiCloud/internal/notifications"
	"github.com/jackc/pgx/v5"
)

func List(ctx context.Context, tx pgx.Tx, user contract.UserID, f inbox.Filter) (inbox.Page, error) {
	page := inbox.Page{Items: []inbox.Item{}}
	rows, err := tx.Query(ctx, `
 SELECT id,kind,payload,created_at,read_at,unread.total
 FROM (SELECT count(*) AS total FROM oxi_go.notifications WHERE user_id=$1 AND read_at IS NULL) unread
 LEFT JOIN LATERAL (
   SELECT id,kind,payload,created_at,read_at FROM oxi_go.notifications
   WHERE user_id=$1 AND (NOT $2 OR read_at IS NULL)
   AND ($3::timestamptz IS NULL OR created_at<$3)
   AND ($4::timestamptz IS NULL OR created_at>$4)
   ORDER BY created_at DESC LIMIT $5
 ) page ON true
 ORDER BY created_at DESC`, user, f.Unread, f.Before, f.After, f.Limit)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var item inbox.Item
		var id, kind *string
		var created *time.Time
		if err := rows.Scan(&id, &kind, &item.Payload, &created, &item.ReadAt, &page.UnreadCount); err != nil {
			return page, err
		}
		if id != nil {
			item.ID, item.Kind, item.CreatedAt = *id, *kind, created.UTC()
			if item.ReadAt != nil {
				utc := item.ReadAt.UTC()
				item.ReadAt = &utc
			}
			page.Items = append(page.Items, item)
		}
	}
	return page, rows.Err()
}

func Unread(ctx context.Context, tx pgx.Tx, user contract.UserID) (int64, error) {
	var n int64
	err := tx.QueryRow(ctx, `SELECT count(*) FROM oxi_go.notifications WHERE user_id=$1 AND read_at IS NULL`, user).Scan(&n)
	return n, err
}

func MarkRead(ctx context.Context, tx pgx.Tx, user contract.UserID, id *string) (int64, error) {
	tag, err := tx.Exec(ctx, `UPDATE oxi_go.notifications SET read_at=clock_timestamp()
 WHERE user_id=$1 AND read_at IS NULL AND ($2::uuid IS NULL OR id=$2)`, user, id)
	return tag.RowsAffected(), err
}

func Delete(ctx context.Context, tx pgx.Tx, user contract.UserID, id string) error {
	_, err := tx.Exec(ctx, `DELETE FROM oxi_go.notifications WHERE user_id=$1 AND id=$2`, user, id)
	return err
}
