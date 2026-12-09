// Package history exposes immutable file revisions under the file's live policy.
package history

import (
	"context"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
)

const (
	DefaultPageSize = 50
	MaxPageSize     = 100
)

// The head is the version named by the current node pointer. Every other
// revision of that file is retained. Pre-history rows may have unknown dates.
type Revision struct {
	ID        contract.VersionID `json:"version_id"`
	SizeBytes int64              `json:"size_bytes"`
	MIMEType  string             `json:"mime_type"`
	CreatedAt *time.Time         `json:"created_at"`
}

type Page struct {
	Current    Revision            `json:"current"`
	Retained   []Revision          `json:"retained"`
	NextCursor *contract.VersionID `json:"next_cursor"`
}

type PageQuery struct {
	After contract.VersionID
	Limit int
}

type RestoreCommand struct {
	FileID        contract.FileID
	SourceVersion contract.VersionID
	BaseVersion   contract.VersionID
}

// Restore creates another immutable revision, including when bytes match the
// head. A mismatched base fails with stale_version and leaves no changes.
type Restored struct {
	File          contract.PublishedFile `json:"file"`
	VersionID     contract.VersionID     `json:"version_id"`
	SourceVersion contract.VersionID     `json:"source_version"`
}

type Service interface {
	List(context.Context, contract.Principal, contract.FileID, PageQuery) (Page, error)
	Open(context.Context, contract.Principal, contract.FileID, contract.VersionID) (download.Original, error)
	Restore(context.Context, contract.Principal, RestoreCommand) (Restored, error)
}
