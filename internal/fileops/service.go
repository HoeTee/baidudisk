// Package fileops defines the browser namespace and trash operations.
package fileops

import (
	"context"
	"errors"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

type Action string

const (
	Rename  Action = "rename"
	Move    Action = "move"
	Copy    Action = "copy"
	Trash   Action = "trash"
	Restore Action = "restore"
	Purge   Action = "purge"
	Empty   Action = "empty"
)

var (
	ErrCycle         = errors.New("a folder cannot contain itself")
	ErrRoot          = errors.New("the drive root cannot be changed")
	ErrTooLarge      = errors.New("operation exceeds the tree limit")
	ErrCrossDrive    = errors.New("moving this tree across drives requires access or trash reconciliation")
	ErrParentTrashed = errors.New("restore the parent folder first")
	ErrKeyConflict   = errors.New("operation key already has a different destination")
	ErrTrashChanged  = errors.New("the trash entry changed since it was listed")
)

type Command struct {
	Action      Action
	Kind        string
	ID          string
	Destination string
	Name        string
	Key         string
	TrashTag    string
}

type TrashQuery struct {
	Order, Cursor string
	Reverse       bool
	Limit         int
	Kinds         []string
}

type FolderCopy struct {
	RootID  string `json:"new_root_folder_id"`
	Folders int    `json:"folders_copied"`
	Files   int    `json:"files_copied"`
}

type Backend interface {
	Execute(context.Context, contract.Principal, Command) (any, error)
	ListFiles(context.Context, contract.Principal, string) (any, error)
	ListTrash(context.Context, contract.Principal, TrashQuery) (any, error)
}
