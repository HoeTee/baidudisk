package operationsadmin

import (
	"context"
	"errors"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/download"
	admin "github.com/AtalayaLabs/OxiCloud/internal/operationsadmin"
	"github.com/jackc/pgx/v5"
)

const bannerColumns = `id,severity,body,starts_at,expires_at,created_at,created_by`

func scanBanner(row pgx.Row) (b admin.Banner, err error) {
	err = row.Scan(&b.ID, &b.Severity, &b.Body, &b.StartsAt, &b.ExpiresAt, &b.CreatedAt, &b.CreatedBy)
	return
}

func (s Store) Banners(ctx context.Context, a *admin.Access) ([]admin.Banner, error) {
	result := []admin.Banner{}
	selectBanners := func(db interface {
		Query(context.Context, string, ...any) (pgx.Rows, error)
	}, condition string) error {
		rows, err := db.Query(ctx, `SELECT `+bannerColumns+` FROM oxi_go.operator_banners `+condition+` ORDER BY created_at,id`)
		if err != nil {
			return err
		}
		result, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (admin.Banner, error) { return scanBanner(row) })
		return err
	}
	if a == nil {
		err := selectBanners(s.Pool, `WHERE (starts_at IS NULL OR starts_at<=statement_timestamp()) AND
			(expires_at IS NULL OR expires_at>statement_timestamp())`)
		return result, err
	}
	err := s.authorized(ctx, *a, func(tx pgx.Tx) error { return selectBanners(tx, "") })
	return result, err
}

func (s Store) SaveBanner(ctx context.Context, a admin.Access, id string, input *admin.BannerInput) (b admin.Banner, err error) {
	err = s.authorized(ctx, a, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('operator_banners',0))`); err != nil {
			return err
		}
		if input != nil {
			var now time.Time
			if err := tx.QueryRow(ctx, "SELECT statement_timestamp()").Scan(&now); err != nil {
				return err
			}
			if !input.Valid(now) {
				return admin.ErrInvalid
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM oxi_go.operator_banners WHERE expires_at<=statement_timestamp() AND id<>coalesce(nullif($1,'')::uuid,
			'00000000-0000-0000-0000-000000000000')`, id); err != nil {
			return err
		}
		action := "banner_deleted"
		switch {
		case input == nil:
			tag, err := tx.Exec(ctx, `DELETE FROM oxi_go.operator_banners WHERE id=$1`, id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return admin.ErrMissing
			}
		case id == "":
			id, action = download.NewID(), "banner_created"
			b, err = scanBanner(tx.QueryRow(ctx, `INSERT INTO oxi_go.operator_banners(id,severity,body,starts_at,expires_at,created_by)
				SELECT $1,$2,$3,$4,$5,$6 WHERE (SELECT count(*) FROM oxi_go.operator_banners)<10 RETURNING `+bannerColumns,
				id, input.Severity, input.Body, input.StartsAt, input.ExpiresAt, a.Principal.UserID))
			if errors.Is(err, pgx.ErrNoRows) {
				return admin.ErrConflict
			}
		default:
			action = "banner_updated"
			b, err = scanBanner(tx.QueryRow(ctx, `UPDATE oxi_go.operator_banners SET severity=$2,body=$3,starts_at=$4,expires_at=$5
				WHERE id=$1 AND (severity,body,starts_at,expires_at) IS DISTINCT FROM ($2,$3,$4,$5)
				RETURNING `+bannerColumns, id, input.Severity, input.Body, input.StartsAt, input.ExpiresAt))
			if errors.Is(err, pgx.ErrNoRows) {
				b, err = scanBanner(tx.QueryRow(ctx, `SELECT `+bannerColumns+` FROM oxi_go.operator_banners WHERE id=$1`, id))
				if errors.Is(err, pgx.ErrNoRows) {
					return admin.ErrMissing
				}
				return err
			}
		}
		if err != nil {
			return err
		}
		return s.changed(ctx, tx, a, action, "banner", id, "server:status")
	})
	return
}

const selectTheme = `SELECT coalesce((SELECT theme_id FROM oxi_go.operator_appearance WHERE singleton),'')`

func (s Store) SelectedTheme(ctx context.Context, a *admin.Access) (id string, err error) {
	if a == nil {
		err = s.Pool.QueryRow(ctx, selectTheme).Scan(&id)
		return
	}
	err = s.authorized(ctx, *a, func(tx pgx.Tx) error { return tx.QueryRow(ctx, selectTheme).Scan(&id) })
	return
}

func (s Store) SetTheme(ctx context.Context, a admin.Access, id string) error {
	return s.authorized(ctx, a, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO oxi_go.operator_appearance(theme_id) VALUES ($1)
		  ON CONFLICT (singleton) DO UPDATE SET theme_id=excluded.theme_id WHERE operator_appearance.theme_id<>excluded.theme_id`, id)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.changed(ctx, tx, a, "theme_selected", "theme", id, "server:status")
	})
}
