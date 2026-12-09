// Package legacy reads immutable captures of the Rust local blob store.
package legacy

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"lukechampine.com/blake3"
)

const (
	LocalBackend   = "rust-local"
	MaxObjectBytes = 1 << 30
	MaxPieceBytes  = 64 << 20
	MaxPieces      = 16384
	headerBytes    = 15
	aeadBytes      = 28
)

var (
	ErrMissing     = errors.New("legacy source missing")
	ErrIntegrity   = errors.New("legacy integrity check failed")
	ErrLimit       = errors.New("legacy probe limit exceeded")
	ErrUnsupported = errors.New("legacy mode unsupported")
)

type Piece struct {
	Hash string `json:"hash"`
	Size int64  `json:"size"`
}

type Layout struct {
	Hash   string  `json:"hash"`
	Size   int64   `json:"size"`
	Pieces []Piece `json:"pieces,omitempty"` // nil selects the whole blob
}

func (l Layout) Ref() contract.ObjectRef {
	return contract.ObjectRef{Backend: LocalBackend, Key: l.Hash}
}

func validHash(hash string) bool {
	if len(hash) != 64 || strings.ToLower(hash) != hash {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

func (l Layout) validate() error {
	if !validHash(l.Hash) || l.Size < 0 {
		return fmt.Errorf("%w: invalid file identity or size", ErrIntegrity)
	}
	if l.Size > MaxObjectBytes || len(l.Pieces) > MaxPieces {
		return ErrLimit
	}
	if l.Pieces == nil {
		if l.Size > MaxPieceBytes {
			return ErrLimit
		}
		return nil
	}
	if len(l.Pieces) == 0 && l.Size != 0 {
		return fmt.Errorf("%w: empty manifest for a nonempty file", ErrIntegrity)
	}
	var total int64
	for _, piece := range l.Pieces {
		if !validHash(piece.Hash) || piece.Size <= 0 || piece.Size > l.Size-total {
			return fmt.Errorf("%w: invalid manifest piece", ErrIntegrity)
		}
		if piece.Size > MaxPieceBytes {
			return ErrLimit
		}
		total += piece.Size
	}
	if total != l.Size {
		return fmt.Errorf("%w: manifest length differs from file length", ErrIntegrity)
	}
	return nil
}

type key struct {
	fp   [8]byte
	aead cipher.AEAD
}

// Reader binds one catalog layout to an externally pinned, quiesced object
// capture. spoolDir is private workspace on a different tree from the capture.
type Reader struct {
	root     *os.Root
	spoolDir string
	layout   Layout
	keys     []key
}

var _ contract.ObjectReader = (*Reader)(nil)

// keyring uses Rust's oldest-to-newest order. A nil final key represents none.
func NewReader(root *os.Root, spoolDir string, layout Layout, keyring [][]byte) (*Reader, error) {
	if err := layout.validate(); err != nil {
		return nil, err
	}
	if len(keyring) > 16 {
		return nil, ErrLimit
	}
	layout.Pieces = append(layout.Pieces[:0:0], layout.Pieces...)
	reader := &Reader{root: root, spoolDir: spoolDir, layout: layout}
	seen := make(map[[8]byte]bool)
	for _, raw := range keyring {
		if len(raw) == 0 {
			if seen[[8]byte{}] {
				return nil, fmt.Errorf("%w: duplicate none key", ErrIntegrity)
			}
			seen[[8]byte{}] = true
			reader.keys = append(reader.keys, key{})
			continue
		}
		if len(raw) != 32 {
			return nil, fmt.Errorf("%w: key is not AES-256", ErrIntegrity)
		}
		digest := sha256.Sum256(raw)
		fp := [8]byte(digest[:8])
		if fp == [8]byte{} || seen[fp] {
			return nil, fmt.Errorf("%w: ambiguous key fingerprint", ErrIntegrity)
		}
		seen[fp] = true
		block, err := aes.NewCipher(raw)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		reader.keys = append(reader.keys, key{fp: fp, aead: aead})
	}
	return reader, nil
}

type spool struct{ *os.File }

func (s spool) Close() error {
	return errors.Join(s.File.Close(), os.Remove(s.Name()))
}

func (r *Reader) Open(ctx context.Context, ref contract.ObjectRef) (stream contract.ReadSeekCloser, err error) {
	if ref != r.layout.Ref() {
		return nil, ErrMissing
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(r.spoolDir, "verified-legacy-*")
	if err != nil {
		return nil, fmt.Errorf("create private spool: %w", err)
	}
	s := spool{file}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.Close())
		}
	}()
	pieces := r.layout.Pieces
	if pieces == nil {
		pieces = []Piece{{Hash: r.layout.Hash, Size: r.layout.Size}}
	}
	hash := blake3.New(32, nil)
	out := io.MultiWriter(s, hash)
	for _, piece := range pieces {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, err := r.readPiece(piece)
		if err != nil {
			return nil, err
		}
		if _, err := out.Write(data); err != nil {
			return nil, fmt.Errorf("write private spool: %w", err)
		}
	}
	if hex.EncodeToString(hash.Sum(nil)) != r.layout.Hash {
		return nil, fmt.Errorf("%w: assembled BLAKE3 mismatch", ErrIntegrity)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := s.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return s, nil
}

func (r *Reader) readPiece(piece Piece) ([]byte, error) {
	path := filepath.Join(".blobs", piece.Hash[:2], piece.Hash+".blob")
	info, err := r.root.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrMissing, piece.Hash)
	}
	if err != nil {
		return nil, fmt.Errorf("stat legacy blob %s: %w", piece.Hash, err)
	}
	if !info.Mode().IsRegular() || info.Size() > piece.Size+headerBytes+aeadBytes {
		return nil, fmt.Errorf("%w: invalid blob type or length for %s", ErrIntegrity, piece.Hash)
	}
	file, err := r.root.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrMissing, piece.Hash)
	}
	if err != nil {
		return nil, fmt.Errorf("open legacy blob %s: %w", piece.Hash, err)
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, piece.Size+headerBytes+aeadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read legacy blob %s: %w", piece.Hash, err)
	}
	plain, err := r.decode(raw, piece)
	if err != nil {
		return nil, fmt.Errorf("legacy blob %s: %w", piece.Hash, err)
	}
	if !matches(plain, piece) {
		return nil, fmt.Errorf("%w: length or BLAKE3 mismatch for %s", ErrIntegrity, piece.Hash)
	}
	return plain, nil
}

func matches(data []byte, piece Piece) bool {
	return int64(len(data)) == piece.Size && fmt.Sprintf("%x", blake3.Sum256(data)) == piece.Hash
}

func decrypt(k key, raw []byte) ([]byte, error) {
	if len(raw) < aeadBytes {
		return nil, ErrIntegrity
	}
	nonce := k.aead.NonceSize()
	return k.aead.Open(nil, raw[:nonce], raw[nonce:], nil)
}

func (r *Reader) decode(raw []byte, piece Piece) ([]byte, error) {
	if bytes.HasPrefix(raw, []byte("OXCPT")) {
		if len(raw) < headerBytes || raw[5] != 0 || raw[6] != 1 {
			return nil, fmt.Errorf("%w: invalid OXCPT v1 header", ErrIntegrity)
		}
		fp := [8]byte(raw[7:headerBytes])
		if fp == [8]byte{} {
			return raw[headerBytes:], nil
		}
		for _, k := range r.keys {
			if k.fp == fp {
				plain, err := decrypt(k, raw[headerBytes:])
				if err != nil {
					return nil, fmt.Errorf("%w: OXCPT authentication failed", ErrIntegrity)
				}
				return plain, nil
			}
		}
		return nil, fmt.Errorf("%w: OXCPT key fingerprint %x unavailable", ErrIntegrity, fp)
	}
	if n := len(r.keys); n > 0 && r.keys[n-1].aead != nil {
		if plain, err := decrypt(r.keys[n-1], raw); err == nil {
			return plain, nil
		}
		for _, k := range r.keys[:n-1] {
			if k.aead != nil {
				if plain, err := decrypt(k, raw); err == nil {
					return plain, nil
				}
			}
		}
		// The Rust BLAKE3 rescue accepts raw data only after all keys fail.
		// The common length and hash check above enforces this on every path.
	}
	return raw, nil
}
