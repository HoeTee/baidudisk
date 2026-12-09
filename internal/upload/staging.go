package upload

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

type staging struct{ root string }

func openStaging(path string) (staging, error) {
	if path == "" {
		return staging{}, errors.New("upload staging path is required")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return staging{}, err
	}
	root := filepath.Join(path, "uploads-v1")
	if err := os.MkdirAll(filepath.Join(root, "locks"), 0o700); err != nil {
		return staging{}, err
	}
	if err := syncDirectory(path); err != nil {
		return staging{}, err
	}
	return staging{root}, nil
}

// A gate outlives SQL connections. A late local writer cannot race cleanup of
// its staging directory or its object preparation, even after losing a DB lease.
func (s staging) gate(ctx context.Context, key string, exclusive, wait bool) (*os.File, error) {
	stripe := sha256.Sum256([]byte(key))
	path := filepath.Join(s.root, "locks", fmt.Sprintf("%c-%02x", key[0], stripe[0]))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			file.Close()
			return nil, err
		}
		locked, err := tryFileLock(file, exclusive)
		if locked {
			return file, nil
		}
		if err != nil || !wait {
			file.Close()
			return nil, err
		}
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (s staging) partPath(id string, index int64) string {
	return filepath.Join(s.root, id, strconv.FormatInt(index, 10)+".part")
}

func (s staging) write(ctx context.Context, id string, part contract.Part, reader io.Reader) error {
	path := s.partPath(id, part.Index)
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := syncDirectory(s.root); err != nil {
		return err
	}
	temp := path + ".tmp"
	// The caller holds the part gate and has confirmed that no acknowledgment exists.
	// An interrupted write can leave either filename, so reuse only one allocation.
	for _, leftover := range []string{temp, path} {
		if err := os.Remove(leftover); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	file, err := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(temp)
	err = consume(ctx, file, reader, part)
	if err != nil {
		file.Close()
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	return promote(temp, path)
}

func (s staging) remove(id string) error {
	if !IsUUID(id) {
		return errors.New("invalid staging generation")
	}
	root, err := os.OpenRoot(s.root)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.RemoveAll(id); err != nil {
		return err
	}
	return syncDirectory(s.root)
}

type contextReader struct {
	context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.Context.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func consume(ctx context.Context, dst io.Writer, src io.Reader, part contract.Part) error {
	digest := sha256.New()
	reader := contextReader{ctx, src}
	if _, err := io.CopyN(io.MultiWriter(dst, digest), reader, part.SizeBytes); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrDigest
		}
		return err
	}
	var tail [1]byte
	n, err := io.ReadFull(reader, tail[:])
	if n != 0 || contract.SHA256(digest.Sum(nil)) != part.SHA256 {
		return ErrDigest
	}
	if err != io.EOF {
		return err
	}
	return nil
}

type prefix []byte

func (p *prefix) Write(bytes []byte) (int, error) {
	*p = append(*p, bytes[:min(len(bytes), 512-len(*p))]...)
	return len(bytes), nil
}

func (s staging) verify(ctx context.Context, session Session) (string, error) {
	digest := sha256.New()
	var sample prefix
	writer := io.MultiWriter(digest, &sample)
	for _, part := range session.Parts {
		file, err := os.Open(s.partPath(session.ID, part.Index))
		if err != nil {
			return "", err
		}
		if err := errors.Join(consume(ctx, writer, file, part), file.Close()); err != nil {
			return "", fmt.Errorf("read verified staging part %d: %v", part.Index, err)
		}
	}
	if contract.SHA256(digest.Sum(nil)) != session.SHA256 {
		return "", ErrDigest
	}
	return sniff(sample), nil
}

type manifestReader struct {
	staging
	session Session
	next    int
	file    *os.File
}

func (r *manifestReader) Read(p []byte) (int, error) {
	for {
		if r.file == nil {
			if r.next == len(r.session.Parts) {
				return 0, io.EOF
			}
			file, err := os.Open(r.partPath(r.session.ID, r.session.Parts[r.next].Index))
			if err != nil {
				return 0, err
			}
			r.file = file
			r.next++
		}
		n, err := r.file.Read(p)
		if err != io.EOF {
			return n, err
		}
		if err := r.Close(); n != 0 || err != nil {
			return n, err
		}
	}
}

func (r *manifestReader) Close() error {
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}
