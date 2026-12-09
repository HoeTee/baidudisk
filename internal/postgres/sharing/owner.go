package sharing

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/jackc/pgx/v5"
)

func ownerDTO(link LinkRow) sharing.Link {
	link.URL = "/s/" + link.Token
	return link.Link
}

func (s Store) Owner(ctx context.Context, p contract.Principal, q sharing.OwnerRequest) (result any, err error) {
	write := q.Action == sharing.Create || q.Action == sharing.Update || q.Action == sharing.Revoke
	if !validOwnerRequest(q) {
		return nil, sharing.ErrInvalid
	}
	switch q.Mode {
	case "", sharing.ModeDownload, sharing.ModeUploadOnly:
	default:
		return nil, sharing.ErrInvalid
	}
	// Only a folder can collect uploads; a file link has nothing to drop into.
	if q.Mode == sharing.ModeUploadOnly && q.Action == sharing.Create && q.Kind != "folder" {
		return nil, sharing.ErrInvalid
	}
	var hash []byte
	if q.Action == sharing.Create || q.Action == sharing.Update {
		if q.Label != nil {
			label := strings.TrimSpace(*q.Label)
			q.Label = nil
			if label != "" {
				if len(label) > 1024 || strings.ContainsAny(label, "\x00\r\n") {
					return nil, sharing.ErrInvalid
				}
				q.Label = &label
			}
		}
		hash, err = newHash(q.Password.Value)
		if err != nil {
			return nil, err
		}
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Catalog.BeginShareOwner(ctx, tx, p, write); err != nil {
			return err
		}
		switch q.Action {
		case sharing.Create:
			result, err = s.create(ctx, tx, p, q, hash)
		case sharing.List:
			result, err = s.list(ctx, tx, p, q)
		case sharing.Read, sharing.Update, sharing.Revoke:
			result, err = s.change(ctx, tx, p, q, hash)
		}
		return err
	})
	return
}

func validOwnerRequest(q sharing.OwnerRequest) bool {
	if q.Max.Value != nil && *q.Max.Value == 0 {
		return false
	}
	switch q.Action {
	case sharing.Create:
		return q.Target.Valid()
	case sharing.List:
		return (q.Target == (sharing.Target{}) || q.Target.Valid()) &&
			q.Page >= 1 && q.Page <= 100_000 && q.PerPage >= 1 && q.PerPage <= 500
	case sharing.Read, sharing.Update, sharing.Revoke:
		return operations.ValidID(q.ID)
	}
	return false
}

func expiry(f sharing.Field[sharing.Expiry]) *time.Time {
	if f.Value == nil {
		return nil
	}
	return &f.Value.Time
}

func (s Store) create(ctx context.Context, tx pgx.Tx, p contract.Principal, q sharing.OwnerRequest, hash []byte) (sharing.Link, error) {
	name, drive, err := s.Catalog.ShareResource(ctx, tx, p.UserID, q.Target)
	if err != nil {
		return sharing.Link{}, err
	}
	link, err := scanLink(tx.QueryRow(ctx, `INSERT INTO oxi_go.public_links
 (id,item_id,item_type,token,creator_id,drive_id,password_hash,expires_at,preview_only,max_downloads,label,mode)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,coalesce($9,false),$10,$11,coalesce(nullif($12,''),'download')) RETURNING `+linkColumns,
		download.NewID(), q.Target.ID, q.Kind, sharing.NewToken(), p.UserID, drive, hash,
		expiry(q.Expiry), q.PreviewOnly, q.Max.Value, q.Label, q.Mode))
	if err != nil {
		return sharing.Link{}, err
	}
	link.Name = name
	if link.label != nil {
		link.Name = *link.label
	}
	return ownerDTO(link), s.checkChange(ctx, tx, p, link, operations.ShareCreated, true)
}

func (s Store) list(ctx context.Context, tx pgx.Tx, p contract.Principal, req sharing.OwnerRequest) ([]sharing.Link, error) {
	args := []any{p.UserID}
	query := `SELECT ` + linkColumns + ` FROM oxi_go.public_links WHERE creator_id=$1 AND revoked_at IS NULL`
	target := req.Target
	if target.Valid() {
		if _, _, err := s.Catalog.ShareResource(ctx, tx, p.UserID, target); err != nil {
			return nil, err
		}
		query += ` AND item_id=$2 AND item_type=$3`
		args = append(args, target.ID, target.Kind)
	}
	query += ` ORDER BY created_at DESC,id`
	if !target.Valid() {
		query += ` LIMIT $2 OFFSET $3`
		args = append(args, req.PerPage, (req.Page-1)*req.PerPage)
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	raw, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (LinkRow, error) { return scanLink(row) })
	if err != nil {
		return nil, err
	}
	result := make([]sharing.Link, 0, len(raw))
	for _, link := range raw {
		if err := s.resource(ctx, tx, &link); errors.Is(err, sharing.ErrMissing) {
			continue
		} else if err != nil {
			return nil, err
		}
		result = append(result, ownerDTO(link))
	}
	return result, nil
}

func (s Store) change(ctx context.Context, tx pgx.Tx, p contract.Principal, q sharing.OwnerRequest, hash []byte) (any, error) {
	link, err := scanLink(tx.QueryRow(ctx, `SELECT `+linkColumns+` FROM oxi_go.public_links
 WHERE id=$1 AND creator_id=$2 AND revoked_at IS NULL`, q.ID, p.UserID))
	if err != nil {
		return nil, err
	}
	if q.Action == sharing.Revoke {
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.public_links SET revoked_at=clock_timestamp() WHERE id=$1`, link.ID); err != nil {
			return nil, err
		}
		return nil, s.Catalog.RecordShareChange(ctx, tx, p, operations.ShareRevoked, link.ID, link.Drive)
	}
	if err := s.resource(ctx, tx, &link); err != nil {
		return nil, err
	}
	if q.Action == sharing.Read {
		return ownerDTO(link), nil
	}
	name := link.Name
	if q.Mode == sharing.ModeUploadOnly && link.Kind != "folder" {
		return nil, sharing.ErrInvalid
	}
	link, err = scanLink(tx.QueryRow(ctx, `UPDATE oxi_go.public_links SET
 password_hash=CASE WHEN $2 THEN $3 ELSE password_hash END,
 password_revision=password_revision+CASE WHEN $2 THEN 1 ELSE 0 END,
 expires_at=CASE WHEN $4 THEN $5 ELSE expires_at END,
 expiry_set_at=CASE WHEN $4 THEN clock_timestamp() ELSE expiry_set_at END,
 max_downloads=CASE WHEN $6 THEN $7 ELSE max_downloads END,preview_only=coalesce($8,preview_only),
 mode=CASE WHEN $9 THEN $10 ELSE mode END
 WHERE id=$1 RETURNING `+linkColumns, link.ID, q.Password.Present, hash, q.Expiry.Present,
		expiry(q.Expiry), q.Max.Present, q.Max.Value, q.PreviewOnly, q.Mode != "", q.Mode))
	if err != nil {
		return nil, err
	}
	link.Name = name
	return ownerDTO(link), s.checkChange(ctx, tx, p, link, operations.ShareUpdated, q.Expiry.Present)
}

func (s Store) checkChange(ctx context.Context, tx pgx.Tx, p contract.Principal, link LinkRow, action operations.Action, newExpiry bool) error {
	if newExpiry && link.expired {
		return sharing.ErrInvalid
	}
	if err := policy(ctx, tx, link); err != nil {
		return err
	}
	return s.Catalog.RecordShareChange(ctx, tx, p, action, link.ID, link.Drive)
}
