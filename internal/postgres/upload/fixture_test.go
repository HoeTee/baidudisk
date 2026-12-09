package pgupload

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

//go:embed fixture_test.sql
var fixtureSQL string

type fixtureCore struct{}

func (fixtureCore) LockLiveSession(ctx context.Context, tx pgx.Tx, principal contract.Principal) (time.Time, error) {
	var expiry time.Time
	err := tx.QueryRow(ctx, `SELECT expires_at FROM u1_fixture.sessions WHERE id = $1 AND owner_id = $2
		AND NOT revoked AND expires_at > clock_timestamp() FOR SHARE`, principal.SessionID, principal.UserID).Scan(&expiry)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, upload.ErrUnauthenticated
	}
	if err != nil {
		return time.Time{}, err
	}
	_, err = tx.Exec(ctx, `SELECT id FROM u1_fixture.policy WHERE id = 1 FOR SHARE`)
	return expiry, err
}

func (fixtureCore) AuthorizeUpload(ctx context.Context, tx pgx.Tx, principal contract.Principal, d upload.Declaration) error {
	var allowed bool
	err := tx.QueryRow(ctx, `SELECT can_upload AND (NOT $3 OR can_replace) AND expires_at > clock_timestamp()
		FROM u1_fixture.grants WHERE folder_id = $1 AND owner_id = $2`,
		d.FolderID, principal.UserID, d.Conflict == contract.Replace).Scan(&allowed)
	if errors.Is(err, pgx.ErrNoRows) {
		return upload.ErrNotFound
	}
	if err == nil && !allowed {
		return upload.ErrForbidden
	}
	return err
}

func (fixtureCore) LockPublication(ctx context.Context, tx pgx.Tx, principal contract.Principal, d upload.Declaration) error {
	_, err := tx.Exec(ctx, `SELECT id FROM u1_fixture.quota WHERE (kind = 'drive' AND id = $1)
		OR (kind = 'user' AND id = $2) ORDER BY kind, id FOR UPDATE`, d.FolderID, principal.UserID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM u1_fixture.folders WHERE id = $1 FOR UPDATE`, d.FolderID); err != nil {
		return err
	}
	if d.Conflict == contract.Replace {
		_, err = tx.Exec(ctx, `SELECT id FROM u1_fixture.files WHERE id = $1 FOR UPDATE`, d.FileID)
	}
	return err
}

func (fixtureCore) ReserveUploadObject(ctx context.Context, tx pgx.Tx, a upload.Attempt) error {
	_, err := tx.Exec(ctx, `INSERT INTO u1_fixture.objects (backend,key,size,digest) VALUES ($1,$2,$3,$4)`,
		a.Object.Ref.Backend, a.Object.Ref.Key, a.Object.SizeBytes, a.Object.SHA256[:])
	return err
}

func (fixtureCore) ReleaseUploadObject(ctx context.Context, tx pgx.Tx, a upload.Attempt) error {
	_, err := tx.Exec(ctx, `UPDATE u1_fixture.objects SET preparing = false WHERE backend = $1 AND key = $2`,
		a.Object.Ref.Backend, a.Object.Ref.Key)
	return err
}

func (core fixtureCore) PublishUpload(ctx context.Context, tx pgx.Tx, p Publication) (contract.PublishedFile, contract.VersionID, error) {
	d := p.Declaration
	file := contract.PublishedFile{Name: d.Name, Size: d.SizeBytes, FolderID: d.FolderID, MIMEType: p.MIMEType}
	var oldSize int64
	if d.Conflict == contract.Replace {
		var current contract.VersionID
		err := tx.QueryRow(ctx, `SELECT f.id::text, f.created_at, v.id::text, v.size
			FROM u1_fixture.slots s JOIN u1_fixture.files f ON f.id = s.file_id JOIN u1_fixture.versions v ON v.id = f.current_version
			WHERE s.folder = $1 AND s.name = $2`, d.FolderID, d.Name).Scan(&file.ID, &file.CreatedAt, &current, &oldSize)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && (file.ID != d.FileID || current != d.BaseVersion) {
			return file, "", upload.ErrStaleVersion
		}
		if err != nil {
			return file, "", err
		}
	} else {
		for suffix := 2; ; suffix++ {
			var exists bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM u1_fixture.slots WHERE folder = $1 AND name = $2)`,
				d.FolderID, file.Name).Scan(&exists)
			if err != nil {
				return file, "", err
			}
			if !exists {
				break
			}
			if d.Conflict == contract.Fail {
				return file, "", upload.ErrNameConflict
			}
			ext := path.Ext(d.Name)
			file.Name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(d.Name, ext), suffix, ext)
		}
		err := tx.QueryRow(ctx, `INSERT INTO u1_fixture.files (id,folder) VALUES (gen_random_uuid(), $1)
			RETURNING id::text,created_at`, d.FolderID).Scan(&file.ID, &file.CreatedAt)
		if err != nil {
			return file, "", err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO u1_fixture.slots (folder,name,file_id) VALUES ($1,$2,$3)`, d.FolderID, file.Name, file.ID); err != nil {
			return file, "", err
		}
	}
	delta := d.SizeBytes - oldSize
	usage, err := tx.Exec(ctx, `UPDATE u1_fixture.quota SET usage = usage + $3 WHERE
		((kind = 'drive' AND id = $1) OR (kind = 'user' AND id = $2)) AND usage + $3 <= capacity`, d.FolderID, p.Principal.UserID, delta)
	if err != nil {
		return file, "", err
	}
	if usage.RowsAffected() != 2 {
		return file, "", upload.ErrQuota
	}
	var version contract.VersionID
	err = tx.QueryRow(ctx, `INSERT INTO u1_fixture.versions (id,file_id,backend,object_key,size,mime)
		VALUES (gen_random_uuid(),$1,$2,$3,$4,$5) RETURNING id::text,modified_at`, file.ID, p.Attempt.Object.Ref.Backend,
		p.Attempt.Object.Ref.Key, d.SizeBytes, p.MIMEType).Scan(&version, &file.ModifiedAt)
	if err != nil {
		return file, "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE u1_fixture.files SET current_version = $2 WHERE id = $1`, file.ID, version); err != nil {
		return file, "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO u1_fixture.usage_events VALUES ($1,$2)`, version, delta); err != nil {
		return file, "", err
	}
	// A genuine constraint failure after catalog and usage writes tests rollback as a unit.
	_, err = tx.Exec(ctx, `UPDATE u1_fixture.quota SET usage = -1 WHERE kind = 'drive' AND id = $1
		AND (SELECT denied_commit FROM u1_fixture.folders WHERE id = $1)`, d.FolderID)
	if err != nil {
		return file, "", err
	}
	return file, version, core.ReleaseUploadObject(ctx, tx, p.Attempt)
}

type fixtureDisk struct {
	root  string
	after func(context.Context, contract.ObjectSpec) error
}

func (d fixtureDisk) Put(ctx context.Context, spec contract.ObjectSpec, reader io.Reader) error {
	target, err := d.filename(spec.Ref)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(d.root, ".object-put-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	hash := sha256.New()
	count, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(reader, spec.SizeBytes+1))
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if count != spec.SizeBytes || contract.SHA256(hash.Sum(nil)) != spec.SHA256 {
		return upload.ErrDigest
	}
	if existing, err := os.ReadFile(target); err == nil {
		if int64(len(existing)) != count || sha256.Sum256(existing) != spec.SHA256 {
			return errors.New("fixture immutable object mismatch")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	} else if err := os.Link(file.Name(), target); err != nil {
		return err
	}
	if d.after != nil {
		return d.after(ctx, spec)
	}
	return nil
}

func (d fixtureDisk) filename(ref contract.ObjectRef) (string, error) {
	if ref.Backend != "fixture-local" || !upload.IsUUID(ref.Key) {
		return "", errors.New("invalid fixture generation")
	}
	return filepath.Join(d.root, ref.Key), nil
}

func (d fixtureDisk) Open(_ context.Context, ref contract.ObjectRef) (contract.ReadSeekCloser, error) {
	filename, err := d.filename(ref)
	if err != nil {
		return nil, err
	}
	return os.Open(filename)
}

func (d fixtureDisk) Delete(_ context.Context, ref contract.ObjectRef) error {
	filename, err := d.filename(ref)
	if err != nil {
		return err
	}
	if err := os.Remove(filename); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
