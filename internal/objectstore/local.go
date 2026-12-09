package objectstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

const Backend = "local-v1"

type Local struct{ root *os.Root }

var _ contract.ObjectStore = (*Local)(nil)

func New(path string) (*Local, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	return &Local{root: root}, nil
}

func (s *Local) Close() error { return s.root.Close() }

func filename(ref contract.ObjectRef) (string, error) {
	if ref.Backend != Backend || !upload.IsUUID(ref.Key) {
		return "", errors.New("invalid local generation reference")
	}
	return ref.Key + ".object", nil
}

func (s *Local) Open(ctx context.Context, ref contract.ObjectRef) (contract.ReadSeekCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name, err := filename(ref)
	if err != nil {
		return nil, err
	}
	f, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, errors.Join(errors.New("invalid local object file"), err)
	}
	return f, nil
}

type contextualReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextualReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func verify(ctx context.Context, spec contract.ObjectSpec, in io.Reader, out io.Writer) error {
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, digest), io.LimitReader(contextualReader{ctx, in}, spec.SizeBytes+1))
	if err != nil {
		return err
	}
	var actual contract.SHA256
	copy(actual[:], digest.Sum(nil))
	if n != spec.SizeBytes || actual != spec.SHA256 {
		return errors.New("local object size or SHA-256 mismatch")
	}
	return nil
}

func (s *Local) Put(ctx context.Context, spec contract.ObjectSpec, in io.Reader) error {
	name, err := filename(spec.Ref)
	if err != nil {
		return err
	}
	if spec.SizeBytes < 0 || spec.SizeBytes > upload.MaxSafeSize {
		return errors.New("invalid local generation length")
	}
	var suffix [16]byte
	rand.Read(suffix[:])
	partial := ".pending-" + hex.EncodeToString(suffix[:])
	file, err := s.root.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer s.root.Remove(partial)
	if err = verify(ctx, spec, in, file); err != nil {
		return errors.Join(err, file.Close())
	}
	if err = errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = promote(s.root, partial, name); err == nil {
		return nil
	}
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	existing, err := s.Open(ctx, spec.Ref)
	if err != nil {
		return err
	}
	return errors.Join(verify(ctx, spec, existing, io.Discard), existing.Close(), syncDirectory(s.root))
}

func (s *Local) Delete(ctx context.Context, ref contract.ObjectRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name, err := filename(ref)
	if err != nil {
		return err
	}
	if err = retire(s.root, name); err != nil {
		return fmt.Errorf("delete generation: %w", err)
	}
	return nil
}
