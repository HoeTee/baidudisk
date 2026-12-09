package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/url"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	pgoperations "github.com/AtalayaLabs/OxiCloud/internal/postgres/operations"
	pgsharing "github.com/AtalayaLabs/OxiCloud/internal/postgres/sharing"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/jackc/pgx/v5"
)

type ShareDelivery struct {
	Catalog SharingCatalog
	Jobs    pgdownload.Store
}

// CheckIntent rejects invalid explicit credentials before the transfer handler
// evaluates validators or returns HEAD. Admit rechecks it at the delivery edge.
func (s ShareDelivery) CheckIntent(ctx context.Context, p contract.Principal, target sharing.IntentTarget) error {
	id := sharing.RequestIntent(ctx)
	if id == "" {
		return nil
	}
	return pgx.BeginFunc(ctx, s.Catalog.Pool, func(tx pgx.Tx) error {
		if p.Kind != sharing.VisitorKind {
			binding, err := s.privateBinding(ctx, tx, p, target)
			if err != nil {
				return err
			}
			return checkPrivateBinding(ctx, tx, p, id, binding)
		}
		link, err := s.Catalog.Links.Live(ctx, tx, p, false)
		if err != nil {
			return publicArchiveError(err)
		}
		binding, _, err := s.resolve(ctx, tx, p, link, target)
		if err != nil {
			return publicArchiveError(err)
		}
		_, err = s.Catalog.Links.CheckIntent(ctx, tx, p, id, binding)
		return err
	})
}

// Mint authorizes the target and records a reusable, server-generated
// credential. It leaves the cap untouched until the qualifying content GET.
func (s ShareDelivery) Mint(ctx context.Context, visit sharing.Visit, token, key string, target sharing.IntentTarget) (result sharing.Intent, err error) {
	if !operations.ValidID(key) || !target.Valid() {
		return result, sharing.ErrInvalid
	}
	err = pgx.BeginFunc(ctx, s.Catalog.Pool, func(tx pgx.Tx) error {
		var session string
		err := tx.QueryRow(ctx, `SELECT v.id FROM oxi_go.public_visits v JOIN oxi_go.public_links l ON l.id=v.link_id
 WHERE l.token=$1 AND v.browser_id=$2 AND v.id=ANY($3::uuid[]) AND v.password_revision=l.password_revision`,
			token, visit.BrowserID, visit.SessionIDs).Scan(&session)
		if errors.Is(err, pgx.ErrNoRows) {
			return sharing.ErrMissing
		}
		if err != nil {
			return err
		}
		p := sharing.Principal(session)
		link, err := s.Catalog.Links.Live(ctx, tx, p, true)
		if err != nil {
			return err
		}
		if link.Token != token {
			return sharing.ErrMissing
		}
		binding, _, err := s.resolve(ctx, tx, p, link, target)
		if err != nil {
			switch {
			case errors.Is(err, download.ErrNotFound):
				return sharing.ErrMissing
			case errors.Is(err, download.ErrForbidden):
				return sharing.ErrDenied
			default:
				return err
			}
		}
		result, err = s.Catalog.Links.SaveIntent(ctx, tx, p, link, key, binding)
		if err != nil {
			return err
		}
		q := url.Values{"share": {link.ID}, "intent": {result.ID}}
		path := "/api/web/archives/" + target.ArchiveID + "/content"
		if target.FileID != "" {
			path = "/api/files/" + string(target.FileID)
			q.Set("original", "true")
		}
		result.URL = path + "?" + q.Encode()
		return nil
	})
	return
}

func (s ShareDelivery) Admit(ctx context.Context, p contract.Principal, delivery download.Delivery) error {
	if p.Kind != sharing.VisitorKind {
		return s.Catalog.Store.DeliveryAdmission(s.Jobs)(ctx, p, delivery)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, s.Catalog.Pool, func(tx pgx.Tx) error {
		link, err := s.Catalog.Links.Live(ctx, tx, p, true)
		if err != nil {
			return publicArchiveError(err)
		}
		binding, event, err := s.resolve(ctx, tx, p, link, sharing.IntentTarget{
			FileID: delivery.Version.FileID, ArchiveID: delivery.ArchiveID,
		})
		if err != nil {
			return publicArchiveError(err)
		}
		if binding.VersionID != nil && *binding.VersionID != string(delivery.Version.ID) ||
			binding.ArchiveID != nil && contract.SHA256(binding.ArchiveDigest) != delivery.ArchiveDigest {
			return download.ErrNotFound
		}
		operation, err := s.Catalog.Links.Charge(ctx, tx, p, link, sharing.RequestIntent(ctx), binding)
		if err != nil || operation == "" {
			return err
		}
		event.Actor = operations.Actor{Kind: operations.ShareActor, ID: link.ID}
		event.Action, event.OperationID = operations.DownloadStarted, operations.OperationID(operation)
		event.Target.Name = &delivery.Name
		data, err := json.Marshal(binding)
		if err != nil {
			return err
		}
		return pgoperations.Record(ctx, tx, operations.Append{Event: event, Fingerprint: sha256.Sum256(data)})
	})
}

func (s ShareDelivery) resolve(ctx context.Context, tx pgx.Tx, p contract.Principal, link pgsharing.LinkRow, target sharing.IntentTarget) (b pgsharing.Binding, event operations.Event, err error) {
	if !target.Valid() {
		return b, event, download.ErrNotFound
	}
	if link.PreviewOnly {
		return b, event, download.ErrForbidden
	}
	event.DriveID = &link.Drive
	if target.ArchiveID != "" {
		// AuthorizeDelivery rechecks the actual shared job through the same
		// catalog used by its worker and by status/content.
		if !s.Jobs.RequireStatusSources {
			return b, event, download.ErrNotFound
		}
		job, err := s.Jobs.AuthorizeDelivery(ctx, tx, p, target.ArchiveID)
		if err != nil {
			return b, event, err
		}
		if job.State != contract.ArchiveReady || job.Artifact == nil {
			return b, event, download.ErrNotReady
		}
		b.ArchiveID, b.ArchiveDigest = &job.ID, job.Artifact.Digest[:]
		event.Target = operations.Target{Kind: operations.ArchiveTarget, ID: job.ID}
		return b, event, nil
	}
	file := string(target.FileID)
	if err := sharedNodes(ctx, tx, link, []string{file}, "file", true); err != nil {
		return b, event, publicArchiveError(err)
	}
	if err := lockedFiles(ctx, tx, []string{file}); err != nil {
		return b, event, err
	}
	n, err := findNode(ctx, tx, file)
	if err != nil || n.version == "" {
		if err == nil {
			err = ErrMissing
		}
		return b, event, downloadError(err)
	}
	b.FileID, b.VersionID = &file, &n.version
	event.Target = operations.Target{Kind: operations.FileTarget, ID: file}
	event.FileID, event.VersionID = b.FileID, b.VersionID
	return b, event, nil
}
