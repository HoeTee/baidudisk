package core

import (
	"context"
	"errors"
	"log/slog"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/fileops"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const deleteLevel = 3

func (s Store) Execute(ctx context.Context, p contract.Principal, c fileops.Command) (result any, err error) {
	if !validFileOp(c) {
		return nil, upload.ErrInvalid
	}
	if c.Action == fileops.Rename {
		c.Name, err = NormalizeName(c.Name)
		if err != nil {
			return nil, err
		}
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		// Take the exclusive fence directly, after the session. Subtree
		// moves, trash and restores change inherited authorization.
		if _, err := s.teamGate(ctx, tx, p, teamPolicy{write: true, files: true}); err != nil {
			return err
		}
		result, err = s.runFileOp(ctx, tx, p, c)
		return err
	})
	err = fileOpError(err)
	var public *upload.Error
	if errors.As(err, &public) && (public.Status == 401 || public.Status == 403 || public.Status == 404) {
		slog.Info("file operation rejected", "target", "audit", "event", "fileops.access_rejected",
			"reason", public.Type, "caller_id", p.UserID, "resource_id", c.ID, "destination_id", c.Destination, "operation", c.Action)
	}
	return result, err
}

func validFileOp(c fileops.Command) bool {
	switch c.Action {
	case fileops.Empty:
		return (c.ID == "" || operations.ValidID(c.ID)) && (c.Key == "" || operations.ValidID(c.Key))
	case fileops.Restore, fileops.Purge:
		return operations.ValidID(c.ID) && len(c.TrashTag) <= 128
	case fileops.Rename, fileops.Trash, fileops.Move, fileops.Copy:
		return operations.ValidID(c.ID) && (c.Kind == "file" || c.Kind == "folder") &&
			(c.Destination == "" || operations.ValidID(c.Destination)) &&
			(c.Key == "" || c.Action == fileops.Copy && operations.ValidID(c.Key))
	default:
		return false
	}
}

func fileOpError(err error) error {
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, ErrSession):
		return upload.ErrUnauthenticated
	case errors.Is(err, ErrScope), errors.Is(err, ErrDenied):
		return upload.ErrForbidden
	case errors.Is(err, identity.ErrPasswordPending):
		return upload.ErrPasswordPending
	case errors.Is(err, ErrMissing):
		return upload.ErrNotFound
	case errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "oxi_live_slot":
		return upload.ErrNameConflict
	default:
		return err
	}
}

func (s Store) runFileOp(ctx context.Context, tx pgx.Tx, p contract.Principal, c fileops.Command) (any, error) {
	switch c.Action {
	case fileops.Empty, fileops.Purge, fileops.Restore:
		return s.trashAction(ctx, tx, p, c)
	}
	level, original := writeLevel, false
	switch c.Action {
	case fileops.Trash:
		level = deleteLevel
	case fileops.Copy:
		level, original = readLevel, true
	}
	n, err := require(ctx, tx, p, c.ID, c.Kind, level, original)
	if err != nil {
		return nil, err
	}
	if n.parent == "" {
		return nil, fileops.ErrRoot
	}
	switch c.Action {
	case fileops.Trash:
		if _, err := require(ctx, tx, p, n.parent, "folder", writeLevel, false); err != nil {
			return nil, err
		}
		if err := lockFileOpNodes(ctx, tx, []string{n.parent, n.id}); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.nodes SET trashed=true, trashed_by=$2,
			trashed_at=statement_timestamp(), modified_at=statement_timestamp() WHERE id=$1`, n.id, p.UserID); err != nil {
			return nil, err
		}
		return nil, fileOpEvent(ctx, tx, p, operations.Trashed, n, n.parent, "", "")
	case fileops.Rename:
		if c.Name == n.name {
			return s.fileOpItem(ctx, tx, p, n)
		}
		if _, err := require(ctx, tx, p, n.parent, "folder", writeLevel, false); err != nil {
			return nil, err
		}
		if err := lockFileOpNodes(ctx, tx, []string{n.parent, n.id}); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.nodes SET name=$2,modified_at=statement_timestamp() WHERE id=$1`, n.id, c.Name); err != nil {
			return nil, err
		}
		n.name = c.Name
		if err := fileOpEvent(ctx, tx, p, operations.Renamed, n, n.parent, n.parent, ""); err != nil {
			return nil, err
		}
		return s.fileOpItem(ctx, tx, p, n)
	}
	if c.Action == fileops.Copy && n.kind == "file" && c.Destination == "" {
		c.Destination = n.parent
	}
	dest, err := fileOpDestination(ctx, tx, p, n.drive, c.Destination)
	if err != nil {
		return nil, err
	}
	if c.Action == fileops.Copy {
		return s.copyFileOp(ctx, tx, p, c, n, dest)
	}
	return s.moveFileOp(ctx, tx, p, n, dest)
}

func fileOpDestination(ctx context.Context, tx pgx.Tx, p contract.Principal, drive, id string) (node, error) {
	if id == "" {
		if err := tx.QueryRow(ctx, `SELECT root_id FROM oxi_go.drives WHERE id=$1`, drive).Scan(&id); err != nil {
			return node{}, err
		}
	}
	return require(ctx, tx, p, id, "folder", writeLevel, false)
}

func fileOpEvent(ctx context.Context, tx pgx.Tx, p contract.Principal, action operations.Action, n node, before, after, key string) error {
	if key == "" {
		key = NewID()
	}
	event := operations.Event{
		Action: action, DriveID: &n.drive,
		Target:      operations.Target{Kind: operations.TargetKind(n.kind), ID: n.id, Name: &n.name},
		OperationID: operations.OperationID(key),
	}
	if before != "" {
		event.ParentBeforeID = &before
	}
	if after != "" {
		event.ParentAfterID = &after
	}
	if n.kind == "file" {
		event.FileID, event.VersionID = &n.id, &n.version
	}
	return recordOperation(ctx, tx, p.UserID, event, event)
}
