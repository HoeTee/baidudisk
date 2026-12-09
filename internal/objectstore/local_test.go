package objectstore

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

func TestLocalImmutableGeneration(t *testing.T) {
	root := t.TempDir()
	ctx := t.Context()
	store, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	original := []byte("original bytes\x00")
	spec := contract.ObjectSpec{
		Ref:       contract.ObjectRef{Backend: Backend, Key: "01234567-0123-4123-8123-0123456789ab"},
		SizeBytes: int64(len(original)), SHA256: sha256.Sum256(original),
	}
	if err = store.Put(ctx, spec, bytes.NewReader(append(bytes.Clone(original), 0))); err == nil {
		t.Fatal("oversized generation was accepted")
	}
	if _, err = store.Open(ctx, spec.Ref); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed write became visible: %v", err)
	}
	if err = store.Put(ctx, spec, bytes.NewReader(original)); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = New(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.Put(ctx, spec, bytes.NewReader(original)); err != nil {
		t.Fatal("same generation retry:", err)
	}
	replacement := bytes.Repeat([]byte{'z'}, len(original))
	other := spec
	other.SHA256 = sha256.Sum256(replacement)
	if err = store.Put(ctx, other, bytes.NewReader(replacement)); err == nil {
		t.Fatal("conflicting retry overwrote the generation")
	}
	originalStream, err := store.Open(ctx, spec.Ref)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := io.ReadAll(originalStream)
	if closeErr := originalStream.Close(); err != nil || closeErr != nil || !bytes.Equal(actual, original) {
		t.Fatalf("retained original = %q, read=%v close=%v", actual, err, closeErr)
	}
	for range 2 {
		if err = store.Delete(ctx, spec.Ref); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = store.Open(ctx, spec.Ref); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired generation still readable: %v", err)
	}
}
