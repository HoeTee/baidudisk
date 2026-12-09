package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"
)

const (
	readLevel  = 1
	writeLevel = 2
)

var (
	ErrMissing = errors.New("resource not found")
	ErrDenied  = errors.New("operation forbidden")
)

type node struct {
	id, drive, parent, kind, name, owner, version string
}

const nodeColumns = `id,drive_id,coalesce(parent_id::text,''),kind,name,owner_id,coalesce(current_version::text,'')`

func findNode(ctx context.Context, tx pgx.Tx, id string) (n node, err error) {
	err = tx.QueryRow(ctx, `SELECT `+nodeColumns+` FROM oxi_go.nodes WHERE id=$1 AND NOT trashed`, id).Scan(&n.id, &n.drive, &n.parent, &n.kind, &n.name, &n.owner, &n.version)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrMissing
	}
	return
}

func permission(ctx context.Context, tx pgx.Tx, p contract.Principal, n node, download bool) (int, error) {
	var level int
	err := tx.QueryRow(ctx, `SELECT oxi_go.permission($1,$2,$3,$4)`, n.id, p.UserID, n.drive, download).Scan(&level)
	return level, err
}

func require(ctx context.Context, tx pgx.Tx, p contract.Principal, id, kind string, level int, download bool) (node, error) {
	n, err := findNode(ctx, tx, id)
	if err == nil && n.kind != kind {
		err = ErrMissing
	}
	if err == nil {
		var current int
		current, err = permission(ctx, tx, p, n, download)
		if err == nil && current < level {
			err = ErrDenied
			if current == 0 {
				err = ErrMissing
			}
		}
	}
	if errors.Is(err, ErrDenied) || errors.Is(err, ErrMissing) {
		reason := "resource_not_visible"
		if errors.Is(err, ErrDenied) {
			reason = "insufficient_grant"
		}
		slog.Info("resource authorization denied", "target", "audit", "event", "authz.denied", "reason", reason, "caller_id", p.UserID, "resource_id", id)
	}
	return n, err
}

func uploadError(err error) error {
	switch err {
	case ErrMissing:
		return upload.ErrNotFound
	case ErrDenied:
		return upload.ErrForbidden
	}
	return err
}

func (s Store) AuthorizeUpload(ctx context.Context, tx pgx.Tx, p contract.Principal, d upload.Declaration) error {
	folder, err := require(ctx, tx, p, string(d.FolderID), "folder", writeLevel, false)
	if err != nil {
		return uploadError(err)
	}
	if d.Conflict == contract.Replace {
		file, err := require(ctx, tx, p, string(d.FileID), "file", writeLevel, false)
		if err != nil {
			return uploadError(err)
		}
		if file.parent != folder.id || file.name != d.Name {
			return upload.ErrStaleVersion
		}
	}
	return nil
}

func (s Store) LockPublication(ctx context.Context, tx pgx.Tx, p contract.Principal, d upload.Declaration) error {
	folder, err := findNode(ctx, tx, string(d.FolderID))
	if err != nil {
		return uploadError(err)
	}
	owner := string(p.UserID)
	if d.Conflict == contract.Replace {
		file, err := findNode(ctx, tx, string(d.FileID))
		if err != nil {
			return uploadError(err)
		}
		owner = file.owner
	}
	for _, lock := range []struct{ query, id string }{
		{`SELECT id FROM oxi_go.drive_quota WHERE id=$1 FOR UPDATE`, folder.drive},
		{`SELECT id FROM oxi_go.user_quota WHERE id=$1 FOR UPDATE`, owner},
		{`SELECT id FROM oxi_go.nodes WHERE id=$1 FOR UPDATE`, folder.id},
	} {
		var locked string
		if err := tx.QueryRow(ctx, lock.query, lock.id).Scan(&locked); err != nil {
			return err
		}
	}
	if d.Conflict == contract.Replace {
		var locked string
		return tx.QueryRow(ctx, `SELECT id FROM oxi_go.nodes WHERE id=$1 FOR UPDATE`, d.FileID).Scan(&locked)
	}
	return nil
}

func NormalizeName(name string) (string, error) {
	name = norm.NFC.String(name)
	if name == "" || len(name) > 255 || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.IndexFunc(name, unicode.IsControl) >= 0 || !utf8.ValidString(name) {
		return "", upload.ErrInvalid
	}
	return name, nil
}

func uniqueName(ctx context.Context, tx pgx.Tx, parent, name string, conflict contract.ConflictPolicy) (string, error) {
	candidate := name
	ext := path.Ext(name)
	if ext == name {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	for index := 2; index <= 10000; index++ {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.nodes WHERE parent_id=$1 AND name=$2 AND NOT trashed)`, parent, candidate).Scan(&exists); err != nil {
			return "", err
		}
		if !exists {
			return candidate, nil
		}
		if conflict != contract.KeepBoth {
			return "", upload.ErrNameConflict
		}
		suffix := fmt.Sprintf(" (%d)", index)
		prefix := stem
		ending := ext
		if len(ending)+len(suffix) >= 255 {
			prefix, ending = name, ""
		}
		for len(prefix)+len(suffix)+len(ending) > 255 {
			_, size := utf8.DecodeLastRuneInString(prefix)
			prefix = prefix[:len(prefix)-size]
		}
		candidate = prefix + suffix + ending
	}
	return "", upload.ErrNameConflict
}

func (s Store) PublishUpload(ctx context.Context, tx pgx.Tx, p pgupload.Publication) (file contract.PublishedFile, version contract.VersionID, err error) {
	d := p.Declaration
	folder, err := findNode(ctx, tx, string(d.FolderID))
	if err != nil {
		return file, "", uploadError(err)
	}
	id, owner, name := NewID(), string(p.Principal.UserID), d.Name
	oldSize := int64(0)
	if d.Conflict == contract.Replace {
		current, err := findNode(ctx, tx, string(d.FileID))
		if err != nil {
			return file, "", uploadError(err)
		}
		if current.version != string(d.BaseVersion) || current.parent != folder.id || current.name != d.Name || current.kind != "file" {
			return file, "", upload.ErrStaleVersion
		}
		id, owner = current.id, current.owner
		if err := tx.QueryRow(ctx, `SELECT o.size FROM oxi_go.versions v JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key) WHERE v.id=$1`, current.version).Scan(&oldSize); err != nil {
			return file, "", err
		}
	} else {
		name, err = uniqueName(ctx, tx, folder.id, name, d.Conflict)
		if err != nil {
			return file, "", err
		}
	}
	delta := d.SizeBytes - oldSize
	for _, charge := range []struct{ query, id string }{
		{`UPDATE oxi_go.drive_quota SET used=used+$2 WHERE id=$1 AND used+$2 BETWEEN 0 AND quota`, folder.drive},
		{`UPDATE oxi_go.user_quota SET used=used+$2 WHERE id=$1 AND used+$2 BETWEEN 0 AND quota`, owner},
	} {
		rows, err := tx.Exec(ctx, charge.query, charge.id, delta)
		if err != nil {
			return file, "", err
		}
		if rows.RowsAffected() != 1 {
			return file, "", upload.ErrQuota
		}
	}
	ref := p.Attempt.Object.Ref
	if err = lockObject(ctx, tx, ref); err != nil {
		return file, "", err
	}
	var protected bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.object_pins WHERE kind='upload' AND holder=$1 AND backend=$2 AND object_key=$3)`, p.Attempt.Token, ref.Backend, ref.Key).Scan(&protected); err != nil {
		return file, "", err
	}
	if !protected {
		return file, "", upload.ErrUnavailable
	}
	version = contract.VersionID(NewID())
	file = contract.PublishedFile{ID: contract.FileID(id), FolderID: d.FolderID, Name: name, Size: d.SizeBytes, MIMEType: p.MIMEType}
	if d.Conflict == contract.Replace {
		err = tx.QueryRow(ctx, `UPDATE oxi_go.nodes SET current_version=$2,modified_at=clock_timestamp() WHERE id=$1 RETURNING created_at,modified_at`, id, version).Scan(&file.CreatedAt, &file.ModifiedAt)
	} else {
		err = tx.QueryRow(ctx, `INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id,current_version) VALUES($1,$2,$3,'file',$4,$5,$6) RETURNING created_at,modified_at`, id, folder.drive, folder.id, name, owner, version).Scan(&file.CreatedAt, &file.ModifiedAt)
	}
	if err != nil {
		return file, "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO oxi_go.versions(id,file_id,backend,object_key,mime) VALUES($1,$2,$3,$4,$5)`, version, id, ref.Backend, ref.Key, p.MIMEType); err != nil {
		return file, "", err
	}
	if err = s.ReleaseUploadObject(ctx, tx, p.Attempt); err != nil {
		return file, "", err
	}
	if s.BrowserIdentity && p.UploadID != "" {
		err = recordUpload(ctx, tx, p, folder.drive, file, version)
	}
	return file, version, err
}
