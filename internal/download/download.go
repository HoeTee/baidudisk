// Package download serves pinned originals and asynchronously prepared archives.
package download

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

type apiError struct {
	status       int
	key, message string
}

func (e *apiError) Error() string { return e.key }

var (
	ErrInvalid         = &apiError{400, "invalid_request", "Invalid download request"}
	ErrUnauthenticated = &apiError{401, "unauthenticated", "Sign in to download files"}
	ErrForbidden       = &apiError{403, "forbidden", "Download is forbidden"}
	ErrPasswordPending = &apiError{403, "PasswordChangeRequired", "Password change required"}
	ErrNotFound        = &apiError{404, "not_found", "Download was not found"}
	ErrConflict        = &apiError{409, "idempotency_conflict", "The key belongs to a different selection"}
	ErrNotReady        = &apiError{409, "archive_not_ready", "The archive is not ready"}
	ErrExpired         = &apiError{410, "archive_expired", "The archive has expired"}
	ErrLimit           = &apiError{413, "size_limit", "Archive selection exceeds a limit"}
	ErrBusy            = &apiError{429, "busy", "Download capacity is busy"}
	ErrUnavailable     = &apiError{503, "unavailable", "Download is temporarily unavailable"}
)

const sourceUnavailable = "archive_source_unavailable"

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// NewID creates a server-controlled identifier for an archive or read pin.
func NewID() string {
	var key [16]byte
	rand.Read(key[:])
	key[6] = key[6]&0x0f | 0x40
	key[8] = key[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", key[:4], key[4:6], key[6:8], key[8:10], key[10:])
}

// Authenticate resolves the live session and enforces CSRF for mutations.
type Authenticate func(r *http.Request, mutation bool) (contract.Principal, error)

type Original struct {
	Version contract.Version
	Name    string
	Release func(context.Context) error
}

// PinOriginal authorizes and captures metadata plus an immutable read pin in
// one snapshot. Release must be safe to retry and fence the exact generation.
type PinOriginal func(context.Context, contract.Principal, contract.FileID) (Original, error)

type Delivery struct {
	Version       contract.Version
	ArchiveID     string
	ArchiveDigest contract.SHA256
	Name          string
}

type DeliveryAdmission func(context.Context, contract.Principal, Delivery) error

// ArchiveStore owns the manifest and source-pin transactions. Only the process
// with the workspace lock calls Claim, Finish, CleanupCandidate or Cleaned.
type ArchiveStore interface {
	Create(context.Context, contract.Principal, Request, Limits) (Job, bool, error)
	Status(context.Context, contract.Principal, string) (Job, error)
	AuthorizeContent(context.Context, contract.Principal, string) (Job, error)
	Claim(context.Context) (Job, error)
	CheckSources(context.Context, Job) error
	Finish(context.Context, string, *Artifact) error
	CleanupCandidate(context.Context, []string) (string, error)
	Cleaned(context.Context, string) error
	Recover(context.Context) error
	ReconcilePath(context.Context, string) error
}

// ErrNoWork marks an empty durable queue or cleanup batch.
var ErrNoWork = errors.New("no archive work")

type Limits struct {
	MaxEntries, MaxNodes, MaxDepth                      int
	MaxInputBytes, MaxArtifactBytes, MaxWorkspaceBytes  int64
	MaxJobs, MaxRetained, MaxOriginals, MaxArchiveReads int
	TTL                                                 time.Duration
}

func DefaultLimits() Limits {
	return Limits{
		MaxEntries: 4096, MaxNodes: 8192, MaxDepth: 64,
		MaxInputBytes: 1 << 30, MaxArtifactBytes: (1 << 30) + (16 << 20),
		MaxWorkspaceBytes: 8 << 30, MaxJobs: 16, MaxRetained: 1024, MaxOriginals: 8, MaxArchiveReads: 32,
		TTL: time.Hour,
	}
}

func (l Limits) validate() error {
	if l.MaxEntries < 1 || l.MaxNodes < l.MaxEntries || l.MaxDepth < 1 ||
		l.MaxInputBytes < 0 || l.MaxInputBytes >= 1<<53 || l.MaxArtifactBytes < 22 ||
		l.MaxArtifactBytes >= 1<<53 || l.MaxWorkspaceBytes < l.MaxArtifactBytes ||
		l.MaxJobs < 1 || l.MaxRetained < l.MaxJobs || l.MaxOriginals < 1 || l.MaxArchiveReads < 1 || l.TTL < time.Microsecond {
		return errors.New("invalid download limits")
	}
	return nil
}

type Request struct {
	ID, Key     string
	Selection   contract.CreateArchive
	Fingerprint contract.SHA256
}

type Entry struct {
	Path    string           `json:"path"`
	Version contract.Version `json:"version"`
	SHA256  contract.SHA256  `json:"sha256"`
}

type Manifest struct {
	Format  int                 `json:"format"`
	Entries []Entry             `json:"entries"`
	Folders []contract.FolderID `json:"folders,omitempty"`
}

type Artifact struct {
	Size   int64
	Digest contract.SHA256
}

type Job struct {
	ID        string
	Principal contract.Principal
	State     contract.ArchiveState
	ExpiresAt time.Time
	// BuildFor is the remaining preparation time from the queue's clock.
	BuildFor time.Duration
	Manifest Manifest
	Artifact *Artifact
}

func (j Job) status() contract.ArchiveStatus {
	status := contract.ArchiveStatus{ID: j.ID, State: j.State, ExpiresAt: j.ExpiresAt.UTC()}
	if j.State == contract.ArchiveReady && j.Artifact != nil {
		status.SizeBytes = &j.Artifact.Size
		status.ETag = j.etag()
		status.DownloadURL = "/api/web/archives/" + j.ID + "/content"
	}
	if j.State == contract.ArchiveFailed {
		status.ErrorType = sourceUnavailable
	}
	return status
}

func (j Job) etag() string { return fmt.Sprintf("\"zip-%s-%x\"", j.ID, j.Artifact.Digest) }
