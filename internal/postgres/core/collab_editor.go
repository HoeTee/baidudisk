package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/collab"
	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/AtalayaLabs/OxiCloud/internal/realtime"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
	"github.com/jackc/pgx/v5"
)

type EditorStore struct {
	Store   Store
	Objects contract.ObjectStore
	Backend string
}

var _ collab.Editor = EditorStore{}

func editorDeclaration(n node) upload.Declaration {
	return upload.Declaration{CreateUpload: contract.CreateUpload{
		FileID: contract.FileID(n.id), FolderID: contract.FolderID(n.parent),
		BaseVersion: contract.VersionID(n.version), Name: n.name, Conflict: contract.Replace,
	}}
}

func (s EditorStore) File(ctx context.Context, p contract.Principal, id string, write, publish bool, run func(pgx.Tx, collab.File) error) error {
	err := (RealtimeStore{Store: s.Store}).WithCollabFile(ctx, p, id, write, func(tx pgx.Tx) error {
		level := readLevel
		if write {
			level = writeLevel
		}
		n, err := require(ctx, tx, p, id, "file", level, false)
		if err != nil {
			return err
		}
		if publish {
			if !write {
				return collab.ErrDenied
			}
			err = s.Store.LockPublication(ctx, tx, p, editorDeclaration(n))
		} else {
			err = lockedFiles(ctx, tx, []string{id})
		}
		if err != nil {
			return err
		}
		// A move while waiting can change every earlier publication lock.
		current, err := require(ctx, tx, p, id, "file", level, false)
		if err != nil {
			return err
		}
		if publish && (n.drive != current.drive || n.parent != current.parent || n.owner != current.owner) {
			return collab.ErrConflict
		}
		f := collab.File{Version: contract.Version{ID: contract.VersionID(current.version), FileID: contract.FileID(id)}, Name: current.name, Owner: contract.UserID(current.owner)}
		var digest []byte
		err = tx.QueryRow(ctx, `SELECT v.backend,v.object_key,v.mime,o.size,o.sha256
FROM oxi_go.versions v JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key)
WHERE v.file_id=$1 AND v.id=$2 AND NOT o.deleting`, id, current.version).
			Scan(&f.Object.Backend, &f.Object.Key, &f.MIMEType, &f.SizeBytes, &digest)
		if err != nil {
			return err
		}
		if len(digest) != len(f.Digest) {
			return errors.New("invalid original digest")
		}
		copy(f.Digest[:], digest)
		if err := s.checkEditExpiry(ctx, tx, p); err != nil {
			return err
		}
		return run(tx, f)
	})
	switch {
	case errors.Is(err, ErrMissing), errors.Is(err, upload.ErrNotFound):
		return collab.ErrMissing
	case errors.Is(err, ErrDenied), errors.Is(err, upload.ErrForbidden), errors.Is(err, realtime.ErrSession):
		return collab.ErrDenied
	case errors.Is(err, upload.ErrStaleVersion):
		return collab.ErrConflict
	}
	return err
}

func (s EditorStore) checkEditExpiry(ctx context.Context, tx pgx.Tx, p contract.Principal) error {
	var live bool
	err := tx.QueryRow(ctx, `SELECT LEAST(expires_at,access_expires_at)>clock_timestamp() FROM oxi_go.sessions WHERE id=$1`, p.SessionID).Scan(&live)
	if err == nil && !live {
		return collab.ErrDenied
	}
	return err
}

func (s EditorStore) Read(ctx context.Context, file collab.File, limit int64) ([]byte, error) {
	if file.SizeBytes < 0 || file.SizeBytes > limit {
		return nil, collab.ErrInvalid
	}
	stream, err := s.Objects.Open(ctx, file.Object)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	body, err := io.ReadAll(io.LimitReader(stream, file.SizeBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) != file.SizeBytes || sha256.Sum256(body) != file.Digest {
		return nil, errors.New("original failed size or digest verification")
	}
	return body, nil
}

func stageAttempt(stage collab.Stage) upload.Attempt {
	return upload.Attempt{Token: stage.ID, Object: stage.Object}
}

func (s EditorStore) Stage(ctx context.Context, body []byte) (stage collab.Stage, err error) {
	stage.ID = NewID()
	stage.Object = contract.ObjectSpec{Ref: contract.ObjectRef{Backend: s.Backend, Key: stage.ID}, SizeBytes: int64(len(body)), SHA256: sha256.Sum256(body)}
	err = pgx.BeginFunc(ctx, s.Store.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.edit_stages(id,expires_at) VALUES($1,clock_timestamp()+interval '10 minutes')`, stage.ID); err != nil {
			return err
		}
		return s.Store.ReserveUploadObject(ctx, tx, stageAttempt(stage))
	})
	if err != nil {
		return stage, err
	}
	err = pgx.BeginFunc(ctx, s.Store.Pool, func(tx pgx.Tx) error {
		if err := lockEditStage(ctx, tx, stage.ID); err != nil {
			return err
		}
		return s.Objects.Put(ctx, stage.Object, bytes.NewReader(body))
	})
	if err != nil {
		s.releaseStage(stage)
	}
	return stage, err
}

func lockEditStage(ctx context.Context, tx pgx.Tx, id string) error {
	var locked string
	return tx.QueryRow(ctx, `SELECT id FROM oxi_go.edit_stages WHERE id=$1 AND expires_at>clock_timestamp() FOR UPDATE`, id).Scan(&locked)
}

func (s EditorStore) releaseStage(stage collab.Stage) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.Release(ctx, stage)
}

func (s EditorStore) Release(ctx context.Context, stage collab.Stage) error {
	return pgx.BeginFunc(ctx, s.Store.Pool, func(tx pgx.Tx) error {
		return s.releaseEditStage(ctx, tx, stage)
	})
}

func (s EditorStore) releaseEditStage(ctx context.Context, tx pgx.Tx, stage collab.Stage) error {
	if _, err := tx.Exec(ctx, `DELETE FROM oxi_go.edit_stages WHERE id=$1`, stage.ID); err != nil {
		return err
	}
	return s.Store.ReleaseUploadObject(ctx, tx, stageAttempt(stage))
}

// SweepExpiredEdits releases abandoned registry pins after a process failure.
func (s EditorStore) SweepExpiredEdits(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.Store.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id::text FROM oxi_go.edit_stages WHERE expires_at<=clock_timestamp()
ORDER BY expires_at LIMIT 32 FOR UPDATE SKIP LOCKED`)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := s.releaseEditStage(ctx, tx, collab.Stage{ID: id}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s EditorStore) Publish(ctx context.Context, tx pgx.Tx, p contract.Principal, base collab.File, stage collab.Stage, source string) (contract.VersionID, error) {
	current, err := require(ctx, tx, p, string(base.FileID), "file", writeLevel, false)
	if err != nil {
		return "", err
	}
	if current.version != string(base.ID) {
		return "", collab.ErrConflict
	}
	if err := lockEditStage(ctx, tx, stage.ID); err != nil {
		return "", err
	}
	if err := s.checkEditExpiry(ctx, tx, p); err != nil {
		return "", err
	}
	decl := editorDeclaration(current)
	decl.SizeBytes = stage.Object.SizeBytes
	file, version, err := s.Store.PublishUpload(ctx, tx, pgupload.Publication{Principal: p, Declaration: decl, Attempt: stageAttempt(stage), MIMEType: base.MIMEType})
	if err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM oxi_go.edit_stages WHERE id=$1`, stage.ID); err != nil {
		return "", err
	}
	err = recordOperation(ctx, tx, p.UserID, fileEvent(operations.ContentReplaced, current.drive, file, version, stage.ID),
		struct{ Source, Base string }{source, current.version})
	return version, err
}
