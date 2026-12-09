package collab

import (
	"context"
	"errors"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/jackc/pgx/v5"
)

var (
	ErrDenied   = errors.New("edit permission denied")
	ErrMissing  = errors.New("edit resource unavailable")
	ErrConflict = errors.New("file version changed")
	ErrInvalid  = errors.New("invalid editor data")
)

type File struct {
	contract.Version
	Name   string
	Owner  contract.UserID
	Digest contract.SHA256
}

type Stage struct {
	ID     string
	Object contract.ObjectSpec
}

// Editor is the shared original and conditional publication boundary.
type Editor interface {
	// File runs under the live session and policy fence. Publication obtains
	// the namespace and quota locks in the same order as resumable upload.
	File(context.Context, contract.Principal, string, bool, bool, func(pgx.Tx, File) error) error
	Read(context.Context, File, int64) ([]byte, error)
	Stage(context.Context, []byte) (Stage, error)
	Release(context.Context, Stage) error
	Publish(context.Context, pgx.Tx, contract.Principal, File, Stage, string) (contract.VersionID, error)
}
