package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/history"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	pgoperations "github.com/AtalayaLabs/OxiCloud/internal/postgres/operations"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/jackc/pgx/v5"
)

func recordOperation(ctx context.Context, tx pgx.Tx, actor contract.UserID, event operations.Event, semantics any) error {
	_, err := recordOperationID(ctx, tx, actor, event, semantics)
	return err
}

func recordOperationID(ctx context.Context, tx pgx.Tx, actor contract.UserID, event operations.Event, semantics any) (int64, error) {
	var name *string
	if err := tx.QueryRow(ctx, `SELECT username FROM oxi_go.users WHERE id=$1`, actor).Scan(&name); err != nil {
		return 0, err
	}
	payload, err := json.Marshal(semantics)
	if err != nil {
		return 0, err
	}
	event.Actor = operations.Actor{Kind: operations.UserActor, ID: string(actor), Name: name}
	return pgoperations.RecordID(ctx, tx, operations.Append{Event: event, Fingerprint: sha256.Sum256(payload)})
}

func (s Store) DeliveryAdmission(jobs pgdownload.Store) download.DeliveryAdmission {
	return func(ctx context.Context, p contract.Principal, delivery download.Delivery) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			if p.Kind == contract.ExternalUser && s.Providers != nil && delivery.ArchiveID == "" {
				if err := s.Providers().BeginExternalOriginal(ctx, tx, p, delivery.Version.FileID); err != nil {
					return err
				}
			} else if err := s.BeginRead(ctx, tx, p); err != nil {
				return err
			}
			event := operations.Event{
				Action: operations.DownloadStarted,
				Target: operations.Target{Name: &delivery.Name},
			}
			if delivery.ArchiveID == "" {
				fileID, version := string(delivery.Version.FileID), string(delivery.Version.ID)
				n, err := require(ctx, tx, p, fileID, "file", readLevel, true)
				if err != nil {
					return downloadError(err)
				}
				event.Target.Kind, event.Target.ID = operations.FileTarget, fileID
				event.DriveID, event.FileID, event.VersionID = &n.drive, &fileID, &version
				event.OperationID = operations.OperationID(NewID())
			} else {
				job, err := jobs.AuthorizeDelivery(ctx, tx, p, delivery.ArchiveID)
				if err != nil {
					return err
				}
				if job.State != contract.ArchiveReady || job.Artifact == nil || job.Artifact.Digest != delivery.ArchiveDigest {
					return download.ErrNotReady
				}
				ids := make([]contract.FileID, 0, len(job.Manifest.Entries))
				for _, entry := range job.Manifest.Entries {
					ids = append(ids, entry.Version.FileID)
				}
				if err := tx.QueryRow(ctx, `SELECT CASE WHEN count(DISTINCT drive_id)=1 THEN min(drive_id::text) END
				  FROM oxi_go.nodes WHERE id=ANY($1::uuid[])`, ids).Scan(&event.DriveID); err != nil {
					return err
				}
				event.Target.Kind, event.Target.ID = operations.ArchiveTarget, delivery.ArchiveID
				event.OperationID = operations.OperationID(delivery.ArchiveID)
			}
			if err := verifyDeliveryIntent(ctx, tx, p, delivery, &event); err != nil {
				return err
			}
			return recordOperation(ctx, tx, p.UserID, event, struct {
				Target  string
				Version *string
			}{event.Target.ID, event.VersionID})
		})
	}
}

func fileEvent(action operations.Action, drive string, file contract.PublishedFile, version contract.VersionID, operation string) operations.Event {
	id, parent, v := string(file.ID), string(file.FolderID), string(version)
	return operations.Event{
		Action: action, DriveID: &drive, OperationID: operations.OperationID(operation),
		Target: operations.Target{Kind: operations.FileTarget, ID: id, Name: &file.Name},
		FileID: &id, VersionID: &v, ParentAfterID: &parent,
	}
}

func recordUpload(ctx context.Context, tx pgx.Tx, p pgupload.Publication, drive string, file contract.PublishedFile, version contract.VersionID) error {
	action := operations.UploadCommitted
	if p.Declaration.Conflict == contract.Replace {
		action = operations.ContentReplaced
	}
	d := p.Declaration
	intent := struct {
		Folder   contract.FolderID
		File     contract.FileID
		Base     contract.VersionID
		Name     string
		Size     int64
		Conflict contract.ConflictPolicy
		MIME     string
	}{d.FolderID, d.FileID, d.BaseVersion, d.Name, d.SizeBytes, d.Conflict, p.MIMEType}
	return recordOperation(ctx, tx, p.Principal.UserID, fileEvent(action, drive, file, version, string(p.UploadID)), intent)
}

func recordRestore(ctx context.Context, tx pgx.Tx, p contract.Principal, n node, cmd history.RestoreCommand, file contract.PublishedFile, version contract.VersionID) error {
	return recordOperation(ctx, tx, p.UserID, fileEvent(operations.VersionRestored, n.drive, file, version, string(version)), cmd)
}

func RecordTeamOperation(ctx context.Context, tx pgx.Tx, change team.Change) error {
	return recordTeamOperation(ctx, tx, change, false)
}

func RecordTeamOperationWithNotifications(ctx context.Context, tx pgx.Tx, change team.Change) error {
	return recordTeamOperation(ctx, tx, change, true)
}

func recordTeamOperation(ctx context.Context, tx pgx.Tx, change team.Change, notify bool) error {
	event := operations.Event{
		OperationID: operations.OperationID(NewID()),
		Target:      operations.Target{Kind: operations.TargetKind(change.Resource.Type), ID: change.Resource.ID, Name: change.Name},
	}
	switch change.Operation {
	case team.DriveCreate:
		event.Action = operations.DriveCreated
	case team.UserQuota, team.DriveQuota:
		event.Action = operations.QuotaChanged
	case team.GroupCreate:
		event.Action = operations.GroupCreated
	case team.GroupRename:
		event.Action = operations.GroupUpdated
	case team.GroupAdd, team.GroupRemove, team.DriveMemberSet, team.DriveMemberRemove:
		event.Action = operations.MembershipChanged
	case team.GrantCreate, team.GrantSet:
		event.Action = operations.GrantChanged
	case team.GrantRemove:
		event.Action = operations.GrantRevoked
	default:
		return errors.New("unmapped team mutation")
	}
	if event.Target.Kind == operations.DriveTarget {
		event.DriveID = &change.Resource.ID
	}
	if change.GrantID != "" {
		event.Target = operations.Target{Kind: operations.GrantTarget, ID: change.GrantID}
		event.DriveID = &change.DriveID
		if change.Resource.Type == "file" {
			event.FileID = &change.Resource.ID
		}
	}
	id, err := recordOperationID(ctx, tx, change.Actor, event, change)
	if err != nil || !notify || change.Operation != team.GrantCreate {
		return err
	}
	return EnqueueGrantNotification(ctx, tx, id, change.GrantID)
}
