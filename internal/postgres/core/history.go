package core

import (
	"context"
	"errors"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/history"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

const historySelect = `SELECT v.id,o.size,v.mime,v.created_at,v.backend,v.object_key,o.deleting
 FROM oxi_go.versions v JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key)`

type historyVersion struct {
	history.Revision
	object contract.ObjectRef
}

func scanHistoryVersion(row pgx.Row) (v historyVersion, err error) {
	var deleting bool
	err = row.Scan(&v.ID, &v.SizeBytes, &v.MIMEType, &v.CreatedAt, &v.object.Backend, &v.object.Key, &deleting)
	if err == nil && (deleting || v.SizeBytes < 0 || v.SizeBytes >= 1<<53) {
		return v, errors.New("invalid historical object metadata")
	}
	if v.CreatedAt != nil {
		utc := v.CreatedAt.UTC()
		v.CreatedAt = &utc
	}
	return
}

func revisionByID(ctx context.Context, tx pgx.Tx, file string, revision contract.VersionID) (historyVersion, error) {
	return scanHistoryVersion(tx.QueryRow(ctx, historySelect+` WHERE v.file_id=$1 AND v.id=$2`, file, revision))
}

func historySessionLive(ctx context.Context, tx pgx.Tx, expiry time.Time) error {
	var live bool
	if err := tx.QueryRow(ctx, `SELECT $1::timestamptz>clock_timestamp()`, expiry).Scan(&live); err != nil {
		return err
	}
	if !live {
		return download.ErrUnauthenticated
	}
	return nil
}

func (s Store) lockHistoryFile(ctx context.Context, tx pgx.Tx, p contract.Principal, file contract.FileID, original bool) (node, error) {
	if err := lockedFiles(ctx, tx, []string{string(file)}); err != nil {
		return node{}, err
	}
	// Recheck session and grant with statement time after waiting for the file.
	if err := s.BeginRead(ctx, tx, p); err != nil {
		return node{}, err
	}
	n, err := require(ctx, tx, p, string(file), "file", readLevel, original)
	return n, downloadError(err)
}

func (s Store) ListHistory(ctx context.Context, tx pgx.Tx, p contract.Principal, file contract.FileID, q history.PageQuery) (history.Page, error) {
	if q.Limit < 1 || q.Limit > history.MaxPageSize {
		return history.Page{}, download.ErrInvalid
	}
	if err := s.BeginRead(ctx, tx, p); err != nil {
		return history.Page{}, err
	}
	n, err := s.lockHistoryFile(ctx, tx, p, file, false)
	if err != nil {
		return history.Page{}, err
	}
	head, err := revisionByID(ctx, tx, n.id, contract.VersionID(n.version))
	if err != nil {
		return history.Page{}, err
	}
	page := history.Page{Current: head.Revision, Retained: make([]history.Revision, 0, q.Limit)}
	args := []any{n.id, n.version, q.Limit + 1}
	query := historySelect + ` WHERE v.file_id=$1 AND v.id<>$2`
	if q.After != "" {
		if _, err := revisionByID(ctx, tx, n.id, q.After); errors.Is(err, pgx.ErrNoRows) {
			return history.Page{}, download.ErrNotFound
		} else if err != nil {
			return history.Page{}, err
		}
		query += ` AND (coalesce(v.created_at, '-infinity'::timestamptz),v.id) <
 (SELECT coalesce(created_at, '-infinity'::timestamptz),id FROM oxi_go.versions WHERE file_id=$1 AND id=$4)`
		args = append(args, q.After)
	}
	query += ` ORDER BY coalesce(v.created_at, '-infinity'::timestamptz) DESC,v.id DESC LIMIT $3`
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return history.Page{}, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Retained) == q.Limit {
			cursor := page.Retained[q.Limit-1].ID
			page.NextCursor = &cursor
			break
		}
		v, err := scanHistoryVersion(rows)
		if err != nil {
			return history.Page{}, err
		}
		page.Retained = append(page.Retained, v.Revision)
	}
	rows.Close()
	return page, rows.Err()
}

func (s Store) CaptureHistoricalOriginal(ctx context.Context, tx pgx.Tx, p contract.Principal, file contract.FileID, revision contract.VersionID, pin string) (contract.Version, string, error) {
	n, err := s.lockHistoryFile(ctx, tx, p, file, true)
	if err != nil {
		return contract.Version{}, "", err
	}
	row, err := revisionByID(ctx, tx, n.id, revision)
	if errors.Is(err, pgx.ErrNoRows) {
		err = download.ErrNotFound
	}
	if err != nil {
		return contract.Version{}, "", err
	}
	v := contract.Version{ID: row.ID, FileID: file, SizeBytes: row.SizeBytes, MIMEType: row.MIMEType, Object: row.object}
	if err := addPin(ctx, tx, "original", pin, v.Object); err != nil {
		return contract.Version{}, "", err
	}
	// The registry row can block us too. An expired grant must roll back the pin.
	if err := s.BeginRead(ctx, tx, p); err != nil {
		return contract.Version{}, "", err
	}
	_, err = require(ctx, tx, p, n.id, "file", readLevel, true)
	return v, n.name, downloadError(err)
}

func (s Store) RestoreHistory(ctx context.Context, tx pgx.Tx, p contract.Principal, cmd history.RestoreCommand) (history.Restored, error) {
	expiry, err := s.LockLiveSession(ctx, tx, p)
	if err != nil {
		return history.Restored{}, err
	}
	n, err := require(ctx, tx, p, string(cmd.FileID), "file", writeLevel, false)
	if err != nil {
		return history.Restored{}, uploadError(err)
	}
	d := upload.Declaration{CreateUpload: contract.CreateUpload{FolderID: contract.FolderID(n.parent), FileID: cmd.FileID, BaseVersion: cmd.BaseVersion, Name: n.name, Conflict: contract.Replace}}
	if err := s.AuthorizeUpload(ctx, tx, p, d); err != nil {
		return history.Restored{}, err
	}
	if err := s.LockPublication(ctx, tx, p, d); err != nil {
		return history.Restored{}, err
	}
	n, err = require(ctx, tx, p, n.id, "file", writeLevel, false)
	if err != nil {
		return history.Restored{}, uploadError(err)
	}
	if err := s.AuthorizeUpload(ctx, tx, p, d); err != nil {
		return history.Restored{}, err
	}
	if err := historySessionLive(ctx, tx, expiry); err != nil {
		return history.Restored{}, err
	}
	if n.version != string(cmd.BaseVersion) || n.parent != string(d.FolderID) || n.name != d.Name {
		return history.Restored{}, upload.ErrStaleVersion
	}
	source, err := revisionByID(ctx, tx, n.id, cmd.SourceVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		err = upload.ErrNotFound
	}
	if err != nil {
		return history.Restored{}, err
	}
	// PublishUpload accepts a fenced generation through its existing preparation
	// contract. This pin is created and released in this transaction. The source
	// already has a durable version reference, so no upload or object write occurs.
	attempt := upload.Attempt{Token: NewID(), Object: contract.ObjectSpec{Ref: source.object, SizeBytes: source.SizeBytes}}
	if err := addPin(ctx, tx, "upload", attempt.Token, source.object); err != nil {
		return history.Restored{}, err
	}
	if err := s.AuthorizeUpload(ctx, tx, p, d); err != nil {
		return history.Restored{}, err
	}
	if err := historySessionLive(ctx, tx, expiry); err != nil {
		return history.Restored{}, err
	}
	d.SizeBytes = source.SizeBytes
	file, version, err := s.PublishUpload(ctx, tx, pgupload.Publication{Principal: p, Declaration: d, Attempt: attempt, MIMEType: source.MIMEType})
	if err == nil && s.BrowserIdentity {
		err = recordRestore(ctx, tx, p, n, cmd, file, version)
	}
	if err != nil {
		return history.Restored{}, err
	}
	file.CreatedAt, file.ModifiedAt = file.CreatedAt.UTC(), file.ModifiedAt.UTC()
	return history.Restored{File: file, VersionID: version, SourceVersion: cmd.SourceVersion}, nil
}
