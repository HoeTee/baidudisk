package contract

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
)

type SHA256 [sha256.Size]byte

var ErrInvalidSHA256 = errors.New("SHA-256 must be 64 lowercase hex digits")

func (digest SHA256) MarshalText() ([]byte, error) {
	return []byte(hex.EncodeToString(digest[:])), nil
}

func (digest *SHA256) UnmarshalText(text []byte) error {
	if len(text) != hex.EncodedLen(sha256.Size) {
		return ErrInvalidSHA256
	}
	for _, c := range text {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ErrInvalidSHA256
		}
	}
	_, err := hex.Decode(digest[:], text)
	return err
}

type ObjectRef struct {
	Backend string
	Key     string
}

type ObjectSpec struct {
	Ref       ObjectRef
	SizeBytes int64
	SHA256    SHA256
}

// ObjectReader opens a fresh stream over a pinned immutable generation.
type ObjectReader interface {
	Open(context.Context, ObjectRef) (ReadSeekCloser, error)
}

// ObjectStore works with immutable, caller-reserved generations. The
// registry must fence a generation before Delete.
type ObjectStore interface {
	ObjectReader
	Put(context.Context, ObjectSpec, io.Reader) error
	Delete(context.Context, ObjectRef) error
}

type ReadSeekCloser interface {
	io.Reader
	io.Seeker
	io.Closer
}
