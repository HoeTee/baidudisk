package core

import (
	"context"
	"errors"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

var (
	_ pgupload.Authority = SharingCatalog{}
	_ pgupload.Catalog   = SharingCatalog{}
)

// LockLiveSession bounds an internal user's upload by its login session and
// a visitor's by its link visit. Every repository call re-enters here, so a
// revoked link or an expired visit stops an upload between two parts.
func (s SharingCatalog) LockLiveSession(ctx context.Context, tx pgx.Tx, p contract.Principal) (time.Time, error) {
	if p.Kind != sharing.VisitorKind {
		return s.Store.LockLiveSession(ctx, tx, p)
	}
	_, until, err := s.Links.LiveUpload(ctx, tx, p)
	return until, visitorUploadError(err)
}

// AuthorizeUpload keeps a visitor inside the one folder its link names and
// on the one conflict policy that cannot overwrite. Both are read from the
// persisted declaration, so a session cannot drift after it was opened.
func (s SharingCatalog) AuthorizeUpload(ctx context.Context, tx pgx.Tx, p contract.Principal, d upload.Declaration) error {
	if p.Kind != sharing.VisitorKind {
		return s.Store.AuthorizeUpload(ctx, tx, p, d)
	}
	link, _, err := s.Links.LiveUpload(ctx, tx, p)
	if err != nil {
		return visitorUploadError(err)
	}
	if contract.FolderID(link.Target.ID) != d.FolderID || d.Conflict != contract.KeepBoth {
		return upload.ErrForbidden
	}
	return nil
}

// LockPublication and PublishUpload charge the file to the link's creator.
// A visitor is not an account: the bytes land under the creator's ownership
// and quota, as if the creator had dropped the file into the folder.
func (s SharingCatalog) LockPublication(ctx context.Context, tx pgx.Tx, p contract.Principal, d upload.Declaration) error {
	if p.Kind != sharing.VisitorKind {
		return s.Store.LockPublication(ctx, tx, p, d)
	}
	creator, err := s.uploadCreator(ctx, tx, p)
	if err != nil {
		return err
	}
	return s.Store.LockPublication(ctx, tx, creator, d)
}

func (s SharingCatalog) PublishUpload(ctx context.Context, tx pgx.Tx, publication pgupload.Publication) (contract.PublishedFile, contract.VersionID, error) {
	if publication.Principal.Kind != sharing.VisitorKind {
		return s.Store.PublishUpload(ctx, tx, publication)
	}
	creator, err := s.uploadCreator(ctx, tx, publication.Principal)
	if err != nil {
		return contract.PublishedFile{}, "", err
	}
	publication.Principal = creator
	return s.Store.PublishUpload(ctx, tx, publication)
}

func (s SharingCatalog) uploadCreator(ctx context.Context, tx pgx.Tx, p contract.Principal) (contract.Principal, error) {
	link, _, err := s.Links.LiveUpload(ctx, tx, p)
	if err != nil {
		return contract.Principal{}, visitorUploadError(err)
	}
	return contract.Principal{UserID: contract.UserID(link.Creator), Kind: contract.InternalUser}, nil
}

// visitorUploadError maps the link store's sentinels onto the upload API's.
func visitorUploadError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, sharing.ErrDenied):
		return upload.ErrForbidden
	case errors.Is(err, sharing.ErrMissing):
		return upload.ErrNotFound
	}
	return err
}

// ShareUpload opens chunked sessions for the visitor of an upload-only link.
type ShareUpload struct {
	Catalog SharingCatalog
	Uploads *upload.Service
}

// Create resolves the visit holding the token and pins the destination to
// the link's folder with keep-both, then hands off to the ordinary upload
// service. The lookup only shapes the request: the repository re-verifies
// the link under the policy fence before any session row is written.
func (s ShareUpload) Create(ctx context.Context, visit sharing.Visit, token, key string, input contract.CreateUpload) (contract.UploadStatus, bool, error) {
	if !upload.IsUUID(key) || !operations.ValidID(visit.BrowserID) {
		return contract.UploadStatus{}, false, upload.ErrInvalid
	}
	var session, folder string
	err := s.Catalog.Pool.QueryRow(ctx, `SELECT v.id::text,l.item_id::text FROM oxi_go.public_visits v
 JOIN oxi_go.public_links l ON l.id=v.link_id
 WHERE l.token=$1 AND l.revoked_at IS NULL AND l.mode=$2 AND l.item_type='folder'
 AND v.browser_id=$3 AND v.id=ANY($4::uuid[]) AND v.password_revision=l.password_revision`,
		token, sharing.ModeUploadOnly, visit.BrowserID, visit.SessionIDs).Scan(&session, &folder)
	if errors.Is(err, pgx.ErrNoRows) {
		return contract.UploadStatus{}, false, sharing.ErrMissing
	}
	if err != nil {
		return contract.UploadStatus{}, false, err
	}
	input.FolderID, input.Conflict = contract.FolderID(folder), contract.KeepBoth
	input.FileID, input.BaseVersion = "", ""
	status, created, err := s.Uploads.Create(ctx, sharing.Principal(session), key, input)
	return status, created, err
}
