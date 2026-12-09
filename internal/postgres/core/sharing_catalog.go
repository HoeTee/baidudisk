package core

import (
	"context"
	"errors"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	pgsharing "github.com/AtalayaLabs/OxiCloud/internal/postgres/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/jackc/pgx/v5"
)

type SharingCatalog struct {
	Store
	Links pgsharing.Store
}

func (s Store) Sharing() SharingCatalog {
	return SharingCatalog{Store: s, Links: pgsharing.Store{Pool: s.Pool, Catalog: s}}
}

func (s SharingCatalog) Archives() pgdownload.Store {
	return pgdownload.Store{Pool: s.Pool, Catalog: s, RequireStatusSources: true}
}

var (
	_ pgsharing.Catalog          = Store{}
	_ pgdownload.Catalog         = SharingCatalog{}
	_ pgdownload.OriginalCatalog = SharingCatalog{}
)

func (s Store) BeginShareOwner(ctx context.Context, tx pgx.Tx, p contract.Principal, write bool) error {
	_, err := s.teamGate(ctx, tx, p, teamPolicy{write: write, sharing: true})
	switch err {
	case ErrSession:
		return download.ErrUnauthenticated
	case ErrScope:
		return sharing.ErrDenied
	case identity.ErrPasswordPending:
		return download.ErrPasswordPending
	}
	return err
}

func (s Store) ShareResource(ctx context.Context, tx pgx.Tx, actor contract.UserID, target sharing.Target) (name, drive string, err error) {
	var active bool
	err = tx.QueryRow(ctx, `SELECT active AND NOT external FROM oxi_go.users WHERE id=$1`, actor).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !active {
		return "", "", sharing.ErrMissing
	}
	if err != nil {
		return "", "", err
	}
	n, err := require(ctx, tx, contract.Principal{UserID: actor}, target.ID, target.Kind, writeLevel, false)
	if errors.Is(err, ErrMissing) || errors.Is(err, ErrDenied) {
		return "", "", sharing.ErrMissing
	}
	return n.name, n.drive, err
}

func (s Store) RecordShareChange(ctx context.Context, tx pgx.Tx, p contract.Principal, action operations.Action, link, drive string) error {
	return recordOperation(ctx, tx, p.UserID, operations.Event{
		Action: action, DriveID: &drive, OperationID: operations.OperationID(NewID()),
		Target: operations.Target{Kind: operations.ShareTarget, ID: link},
	}, link)
}

func (s SharingCatalog) BeginRead(ctx context.Context, tx pgx.Tx, p contract.Principal) error {
	if p.Kind == contract.ExternalUser && s.Providers != nil {
		// CaptureOriginal checks the direct grant once the target is known.
		_, err := s.Providers().lockProviderActor(ctx, tx, p, true, false)
		if errors.Is(err, ErrSession) {
			return download.ErrUnauthenticated
		}
		return err
	}
	if p.Kind != sharing.VisitorKind {
		return s.Store.BeginRead(ctx, tx, p)
	}
	_, err := s.Links.Live(ctx, tx, p, false)
	return visitorTransferError(err)
}

func visitorTransferError(err error) error {
	if errors.Is(err, sharing.ErrMissing) {
		return download.ErrNotFound
	}
	return err
}

// sharedNodes checks the selection against the current live tree and against
// the issuer's current resource rights. The policy fence keeps moves, trash,
// drive policy changes and grant removal serialized with this decision.
func sharedNodes(ctx context.Context, tx pgx.Tx, link pgsharing.LinkRow, ids []string, kind string, original bool) error {
	if len(ids) == 0 {
		return nil
	}
	if original && link.PreviewOnly {
		return sharing.ErrDenied
	}
	var allowed bool
	err := tx.QueryRow(ctx, `WITH RECURSIVE selected AS (
 SELECT DISTINCT unnest($1::uuid[]) id
 ), tree AS (
 SELECT n.id AS target,n.id,n.parent_id,ARRAY[n.id] AS seen
 FROM selected s JOIN oxi_go.nodes n ON n.id=s.id
 WHERE n.drive_id=$2 AND n.kind=$3 AND NOT n.trashed
 UNION ALL
 SELECT t.target,n.id,n.parent_id,t.seen||n.id
 FROM tree t JOIN oxi_go.nodes n ON n.id=t.parent_id
 WHERE t.id<>$4 AND n.drive_id=$2 AND NOT n.trashed AND NOT n.id=ANY(t.seen)
 )
 SELECT NOT EXISTS (SELECT FROM selected s WHERE
   NOT EXISTS (SELECT FROM tree t WHERE t.target=s.id AND t.id=$4)
   OR coalesce(oxi_go.permission(s.id,$5,$2,$6),0)<1)`,
		ids, link.Drive, kind, link.Target.ID, link.Creator, original).Scan(&allowed)
	if err == nil && !allowed {
		return sharing.ErrMissing
	}
	return err
}

func (s SharingCatalog) shareTarget(ctx context.Context, tx pgx.Tx, p contract.Principal, id, kind string, original bool) (node, error) {
	link, err := s.Links.Live(ctx, tx, p, false)
	if err != nil {
		return node{}, err
	}
	if err := sharedNodes(ctx, tx, link, []string{id}, kind, original); err != nil {
		return node{}, err
	}
	n, err := findNode(ctx, tx, id)
	if errors.Is(err, ErrMissing) {
		err = sharing.ErrMissing
	}
	return n, err
}

func publicArchiveError(err error) error {
	if errors.Is(err, sharing.ErrDenied) {
		return download.ErrForbidden
	}
	return visitorTransferError(err)
}

func (s SharingCatalog) Roots(ctx context.Context, tx pgx.Tx, p contract.Principal, selection contract.CreateArchive) ([]download.Node, error) {
	if p.Kind != sharing.VisitorKind {
		return s.Store.Roots(ctx, tx, p, selection)
	}
	link, err := s.Links.Live(ctx, tx, p, false)
	if err != nil {
		return nil, publicArchiveError(err)
	}
	files := make([]string, 0, len(selection.FileIDs))
	folders := make([]string, 0, len(selection.FolderIDs))
	for _, id := range selection.FileIDs {
		files = append(files, string(id))
	}
	for _, id := range selection.FolderIDs {
		folders = append(folders, string(id))
	}
	if err := sharedNodes(ctx, tx, link, files, "file", true); err != nil {
		return nil, publicArchiveError(err)
	}
	if err := sharedNodes(ctx, tx, link, folders, "folder", true); err != nil {
		return nil, publicArchiveError(err)
	}
	rows, err := tx.Query(ctx, `SELECT id,name,kind FROM oxi_go.nodes
 WHERE id=ANY($1::uuid[]) OR id=ANY($2::uuid[]) ORDER BY id`, files, folders)
	return collectArchiveNodes(rows, err)
}

func (s SharingCatalog) Children(ctx context.Context, tx pgx.Tx, p contract.Principal, id contract.FolderID, limit int) ([]download.Node, error) {
	if p.Kind != sharing.VisitorKind {
		return s.Store.Children(ctx, tx, p, id, limit)
	}
	if _, err := s.shareTarget(ctx, tx, p, string(id), "folder", true); err != nil {
		return nil, publicArchiveError(err)
	}
	rows, err := tx.Query(ctx, `SELECT id,name,kind FROM oxi_go.nodes
 WHERE parent_id=$1 AND NOT trashed ORDER BY name LIMIT $2`, id, limit)
	return collectArchiveNodes(rows, err)
}

func collectArchiveNodes(rows pgx.Rows, err error) ([]download.Node, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (n download.Node, err error) {
		var id, kind string
		err = row.Scan(&id, &n.Name, &kind)
		if kind == "folder" {
			n.Folder = contract.FolderID(id)
		} else {
			n.File = contract.FileID(id)
		}
		return
	})
}

func (s SharingCatalog) CaptureSources(ctx context.Context, tx pgx.Tx, p contract.Principal, files []download.SelectedFile) ([]download.Entry, error) {
	if p.Kind != sharing.VisitorKind {
		return s.Store.CaptureSources(ctx, tx, p, files)
	}
	ids := make([]contract.FileID, len(files))
	lockIDs := make([]string, len(files))
	for i, file := range files {
		ids[i], lockIDs[i] = file.ID, string(file.ID)
	}
	if err := lockedFiles(ctx, tx, lockIDs); err != nil {
		return nil, err
	}
	if err := s.AuthorizeSources(ctx, tx, p, ids); err != nil {
		return nil, err
	}
	result := make([]download.Entry, 0, len(files))
	for _, file := range files {
		n, err := findNode(ctx, tx, string(file.ID))
		if err != nil {
			return nil, downloadError(err)
		}
		version, digest, err := currentVersion(ctx, tx, n)
		if err != nil {
			return nil, err
		}
		result = append(result, download.Entry{Path: file.Path, Version: version, SHA256: digest})
	}
	return result, nil
}

func (s SharingCatalog) AuthorizeSources(ctx context.Context, tx pgx.Tx, p contract.Principal, ids []contract.FileID) error {
	if p.Kind != sharing.VisitorKind {
		return s.Store.AuthorizeSources(ctx, tx, p, ids)
	}
	link, err := s.Links.Live(ctx, tx, p, false)
	if err != nil {
		return publicArchiveError(err)
	}
	files := make([]string, len(ids))
	for i, id := range ids {
		files[i] = string(id)
	}
	return publicArchiveError(sharedNodes(ctx, tx, link, files, "file", true))
}

func (s SharingCatalog) CaptureOriginal(ctx context.Context, tx pgx.Tx, p contract.Principal, id contract.FileID, pin string) (contract.Version, string, error) {
	if p.Kind == contract.ExternalUser && s.Providers != nil {
		if err := s.Providers().BeginExternalOriginal(ctx, tx, p, id); err != nil {
			return contract.Version{}, "", err
		}
		return s.Store.CaptureOriginal(ctx, tx, p, id, pin)
	}

	if p.Kind != sharing.VisitorKind {
		return s.Store.CaptureOriginal(ctx, tx, p, id, pin)
	}
	return s.captureShareFile(ctx, tx, p, id, pin, true)
}

type SharePreviewCatalog struct{ SharingCatalog }

func (s SharePreviewCatalog) CaptureOriginal(ctx context.Context, tx pgx.Tx, p contract.Principal, id contract.FileID, pin string) (contract.Version, string, error) {
	if p.Kind != sharing.VisitorKind {
		return s.Store.CapturePreview(ctx, tx, p, id, pin)
	}
	return s.captureShareFile(ctx, tx, p, id, pin, false)
}

func (s SharingCatalog) captureShareFile(ctx context.Context, tx pgx.Tx, p contract.Principal, id contract.FileID, pin string, original bool) (contract.Version, string, error) {
	if err := lockedFiles(ctx, tx, []string{string(id)}); err != nil {
		return contract.Version{}, "", err
	}
	n, err := s.shareTarget(ctx, tx, p, string(id), "file", original)
	if err != nil {
		return contract.Version{}, "", publicArchiveError(err)
	}
	v, _, err := currentVersion(ctx, tx, n)
	if err != nil {
		return v, "", err
	}
	if !original && v.Object.Backend != objectstore.Backend {
		return v, "", download.ErrNotFound
	}
	if intent := sharing.RequestIntent(ctx); original && intent != "" {
		file, version := string(v.FileID), string(v.ID)
		if _, err := s.Links.CheckIntent(ctx, tx, p, intent, pgsharing.Binding{FileID: &file, VersionID: &version}); err != nil {
			return v, "", err
		}
	}
	return v, n.name, addPin(ctx, tx, "original", pin, v.Object)
}
