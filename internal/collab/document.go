package collab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/jackc/pgx/v5"
)

type Document struct {
	ID       string
	Version  contract.VersionID
	Snapshot []byte
	Dirty    bool
}

type Documents interface {
	Get(context.Context, pgx.Tx, File, bool) (Document, error)
	Create(context.Context, pgx.Tx, File, []byte) (Document, error)
	Save(context.Context, pgx.Tx, Document) error
	Dirty(context.Context, pgx.Tx, contract.FileID, string) (bool, error)
}

// Codec uses Yjs V1 updates and state vectors. A snapshot is self-contained.
type Codec interface {
	Seed(text string) ([]byte, error)
	Apply(snapshot, update []byte) ([]byte, string, error)
	Diff(snapshot, vector []byte) ([]byte, error)
}

type Service struct {
	editor     Editor
	docs       Documents
	codec      Codec
	maxPayload int
	mu         sync.Mutex
	rooms      map[string]map[*Connection]struct{}
}

func New(editor Editor, docs Documents, codec Codec, maxFrame int) *Service {
	if editor == nil || docs == nil || codec == nil || maxFrame <= wireHeader {
		panic("collaboration requires an editor, document store, codec and frame capacity")
	}
	return &Service{editor: editor, docs: docs, codec: codec, maxPayload: maxFrame - wireHeader,
		rooms: make(map[string]map[*Connection]struct{})}
}

func editableText(f File) bool {
	switch strings.ToLower(path.Ext(f.Name)) {
	case ".md", ".markdown", ".txt":
		return true
	}
	return strings.HasPrefix(f.MIMEType, "text/") || f.MIMEType == "application/json"
}

func (s *Service) open(ctx context.Context, p contract.Principal, file string) (doc Document, err error) {
	err = s.editor.File(ctx, p, file, false, false, func(tx pgx.Tx, f File) error {
		if !editableText(f) {
			return ErrInvalid
		}
		doc, err = s.docs.Get(ctx, tx, f, false)
		if err != nil || doc.ID != "" {
			return err
		}
		body, err := s.editor.Read(ctx, f, int64(s.maxPayload))
		if err != nil {
			return err
		}
		if !utf8.Valid(body) {
			return ErrInvalid
		}
		snapshot, err := s.codec.Seed(string(body))
		if err != nil {
			return err
		}
		if len(snapshot) > s.maxPayload {
			return ErrInvalid
		}
		doc, err = s.docs.Create(ctx, tx, f, snapshot)
		return err
	})
	return
}

func (s *Service) live(ctx context.Context, p contract.Principal, file, epoch string, write, publish bool, fn func(pgx.Tx, File, Document) error) error {
	return s.editor.File(ctx, p, file, write, publish, func(tx pgx.Tx, f File) error {
		doc, err := s.docs.Get(ctx, tx, f, write)
		if err != nil {
			return err
		}
		if !editableText(f) || epoch == "" || doc.ID != epoch {
			dirty, err := s.docs.Dirty(ctx, tx, f.FileID, epoch)
			if err != nil {
				return err
			}
			if dirty {
				return ErrConflict
			}
			return errExternalWrite
		}
		return fn(tx, f, doc)
	})
}

func (s *Service) update(ctx context.Context, p contract.Principal, file, epoch string, payload []byte) (bool, error) {
	changed := false
	err := s.live(ctx, p, file, epoch, true, false, func(tx pgx.Tx, f File, doc Document) error {
		snapshot, body, err := s.codec.Apply(doc.Snapshot, payload)
		if err != nil || len(snapshot) > s.maxPayload || len(body) > s.maxPayload {
			return ErrInvalid
		}
		if bytes.Equal(snapshot, doc.Snapshot) {
			return nil
		}
		changed = true
		doc.Snapshot, doc.Dirty = snapshot, sha256.Sum256([]byte(body)) != f.Digest
		return s.docs.Save(ctx, tx, doc)
	})
	return changed, err
}

func ReleaseStage(editor Editor, stage Stage) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := editor.Release(ctx, stage); err != nil {
		slog.Warn("editor stage release failed", "stage_id", stage.ID, "error", err)
	}
}

func (s *Service) flush(ctx context.Context, p contract.Principal, file, epoch string) (bool, error) {
	// Do not hold SQL namespace or grant locks while staging immutable bytes.
	// Retry if another editor changes the snapshot before the publish fence.
	for range 3 {
		var snapshot []byte
		var body string
		err := s.live(ctx, p, file, epoch, true, false, func(_ pgx.Tx, _ File, doc Document) error {
			if !doc.Dirty {
				return nil
			}
			snapshot = doc.Snapshot
			var err error
			_, body, err = s.codec.Apply(snapshot, nil)
			return err
		})
		if err != nil || snapshot == nil {
			return false, err
		}
		stage, err := s.editor.Stage(ctx, []byte(body))
		if err != nil {
			return false, err
		}
		flushed := false
		err = s.live(ctx, p, file, epoch, true, true, func(tx pgx.Tx, f File, doc Document) error {
			if !doc.Dirty {
				return nil
			}
			if !bytes.Equal(snapshot, doc.Snapshot) {
				return errSnapshotChanged
			}
			head, err := s.editor.Publish(ctx, tx, p, f, stage, "collab")
			if err != nil {
				return err
			}
			doc.Version, doc.Dirty = head, false
			flushed = true
			return s.docs.Save(ctx, tx, doc)
		})
		if err != nil || !flushed {
			ReleaseStage(s.editor, stage)
		}
		if !errors.Is(err, errSnapshotChanged) {
			return flushed && err == nil, err
		}
	}
	return false, errSnapshotChanged
}

var errSnapshotChanged = errors.New("document changed during save")
var errExternalWrite = errors.New("document replaced")
