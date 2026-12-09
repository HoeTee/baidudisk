package legacy

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"lukechampine.com/blake3"
)

func blobHash(data []byte) string {
	return fmt.Sprintf("%x", blake3.Sum256(data))
}

func store(t *testing.T, root string, plain, raw []byte) Piece {
	t.Helper()
	hash := blobHash(plain)
	shard := filepath.Join(root, ".blobs", hash[:2])
	if err := os.MkdirAll(shard, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shard, hash+".blob"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return Piece{Hash: hash, Size: int64(len(plain))}
}

func encryptFixture(t *testing.T, plain, key []byte) []byte {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	fp := sha256.Sum256(key)
	header := append([]byte("OXCPT\x00\x01"), fp[:8]...)
	nonce := bytes.Repeat([]byte{9}, gcm.NonceSize())
	return gcm.Seal(append(header, nonce...), nonce, plain, nil)
}

func TestObjectReaderRejectsUnverifiedSources(t *testing.T) {
	rootPath, spoolDir := t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	key := bytes.Repeat([]byte{3}, 32)
	first, second := []byte("first chunk"), []byte("second")
	firstPiece := store(t, rootPath, first, encryptFixture(t, first, key))
	secondRaw := encryptFixture(t, second, key)
	secondRaw[len(secondRaw)-1] ^= 0x80
	secondPiece := store(t, rootPath, second, secondRaw)
	full := append(bytes.Clone(first), second...)
	layout := Layout{Hash: blobHash(full), Size: int64(len(full)), Pieces: []Piece{firstPiece, secondPiece}}

	// A bad late chunk must not leave a downloadable prefix or plaintext spool.
	reader, err := NewReader(root, spoolDir, layout, [][]byte{key})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := reader.Open(context.Background(), layout.Ref())
	if stream != nil || !errors.Is(err, ErrIntegrity) {
		t.Fatalf("corrupt final tag: stream %v, error %v", stream, err)
	}
	if entries, err := os.ReadDir(spoolDir); err != nil || len(entries) != 0 {
		t.Fatalf("retained partial spool: %v, %v", entries, err)
	}

	whole := Layout{Hash: firstPiece.Hash, Size: firstPiece.Size}
	reader, err = NewReader(root, spoolDir, whole, [][]byte{bytes.Repeat([]byte{4}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	if stream, err := reader.Open(context.Background(), whole.Ref()); stream != nil || !errors.Is(err, ErrIntegrity) {
		t.Fatalf("wrong AES key: stream %v, error %v", stream, err)
	}
	missing := Layout{Hash: blobHash([]byte("missing")), Size: 7}
	reader, err = NewReader(root, spoolDir, missing, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stream, err := reader.Open(context.Background(), missing.Ref()); stream != nil || !errors.Is(err, ErrMissing) {
		t.Fatalf("missing blob: stream %v, error %v", stream, err)
	}
	layout.Size++
	if _, err := NewReader(root, spoolDir, layout, [][]byte{key}); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("inconsistent manifest size: %v", err)
	}
}

func TestObjectReaderSpansVerifiedChunks(t *testing.T) {
	rootPath, spoolDir := t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	key := bytes.Repeat([]byte{3}, 32)
	first, second := []byte("plaintext"), []byte("encrypted")
	pieces := []Piece{store(t, rootPath, first, first), store(t, rootPath, second, encryptFixture(t, second, key))}
	full := append(bytes.Clone(first), second...)
	layout := Layout{Hash: blobHash(full), Size: int64(len(full)), Pieces: pieces}
	reader, err := NewReader(root, spoolDir, layout, [][]byte{key})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		stream, err := reader.Open(context.Background(), layout.Ref())
		if err != nil {
			t.Fatal(err)
		}
		_, seekErr := stream.Seek(6, io.SeekStart)
		data, readErr := io.ReadAll(io.LimitReader(stream, 6))
		if err := errors.Join(seekErr, readErr, stream.Close()); err != nil || !bytes.Equal(data, full[6:12]) {
			t.Fatalf("span read %q: %v", data, err)
		}
	}
	if entries, err := os.ReadDir(spoolDir); err != nil || len(entries) != 0 {
		t.Fatalf("retained spool: %v, %v", entries, err)
	}
}
