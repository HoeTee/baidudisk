// Package sharing defines owner links and scoped browser visitor credentials.
package sharing

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
)

const VisitorKind contract.PrincipalKind = "share_visitor"

// Mode is what a link lets its visitor do. A download link exposes the item
// for reading; an upload-only link is a collection box that only accepts
// files into the shared folder and shows nothing of what is already there.
const (
	ModeDownload   = "download"
	ModeUploadOnly = "upload_only"
)

var (
	ErrInvalid  = errors.New("invalid_request")
	ErrMissing  = errors.New("not_found")
	ErrExpired  = errors.New("Expired")
	ErrPassword = errors.New("password_required")
	ErrDenied   = errors.New("forbidden")
	ErrPolicy   = errors.New("public_link_policy")
	ErrConflict = errors.New("idempotency_conflict")
	ErrBusy     = errors.New("busy")
)

type Target struct {
	ID   string `json:"item_id"`
	Kind string `json:"item_type"`
}

func (t Target) Valid() bool {
	return operations.ValidID(t.ID) && (t.Kind == "file" || t.Kind == "folder")
}

type Link struct {
	Target
	ID            string     `json:"id"`
	Name          string     `json:"item_name"`
	Token         string     `json:"token,omitempty"`
	URL           string     `json:"url,omitempty"`
	HasPassword   bool       `json:"has_password"`
	Expires       *time.Time `json:"expires_at,omitempty"`
	Created       time.Time  `json:"created_at"`
	Creator       string     `json:"created_by,omitempty"`
	AccessCount   int64      `json:"access_count"`
	MaxDownloads  *uint32    `json:"max_downloads"`
	DownloadCount int64      `json:"download_count"`
	PreviewOnly   bool       `json:"preview_only"`
	Mode          string     `json:"mode,omitempty"`
}

// Field distinguishes omission from an explicit null, which clears a setting.
type Field[T any] struct {
	Present bool
	Value   *T
}

func (f *Field[T]) UnmarshalJSON(raw []byte) error {
	f.Present = true
	return json.Unmarshal(raw, &f.Value)
}

type Expiry struct{ time.Time }

func (e *Expiry) UnmarshalJSON(raw []byte) error {
	if epoch, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		e.Time = time.Unix(epoch, 0).UTC()
	} else if err := json.Unmarshal(raw, &e.Time); err != nil {
		return ErrInvalid
	}
	if e.Year() < 1 || e.Year() > 9999 {
		return ErrInvalid
	}
	return nil
}

type Settings struct {
	Password    Field[string] `json:"password"`
	Expiry      Field[Expiry] `json:"expires_at"`
	Max         Field[uint32] `json:"max_downloads"`
	PreviewOnly *bool         `json:"preview_only"`
	// Mode is empty when omitted, which keeps the link's current mode.
	Mode string `json:"mode,omitempty"`
}

type OwnerAction string

const (
	Create OwnerAction = "create"
	List   OwnerAction = "list"
	Read   OwnerAction = "read"
	Update OwnerAction = "update"
	Revoke OwnerAction = "revoke"
)

type OwnerRequest struct {
	Action OwnerAction
	Target
	Settings
	ID            string
	Label         *string
	Page, PerPage int
}

type Visit struct {
	BrowserID  string
	SessionIDs []string
}

type IntentTarget struct {
	FileID    contract.FileID `json:"file_id,omitempty"`
	ArchiveID string          `json:"archive_id,omitempty"`
}

func (t IntentTarget) Valid() bool {
	return t.ArchiveID == "" && operations.ValidID(string(t.FileID)) ||
		t.FileID == "" && operations.ValidID(t.ArchiveID)
}

type Intent struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Store interface {
	Owner(context.Context, contract.Principal, OwnerRequest) (any, error)
	Open(context.Context, string, Visit, *string) (Link, string, time.Time, error)
}

type MintIntent func(context.Context, Visit, string, string, IntentTarget) (Intent, error)

// MintUpload opens a chunked session for a visitor of an upload-only link.
// The input carries the file alone; the link decides the folder and the
// server fixes the conflict policy, so neither can be chosen by the caller.
type MintUpload func(context.Context, Visit, string, string, contract.CreateUpload) (contract.UploadStatus, bool, error)

// SaveInput names the destination folder and, for a shared folder, the
// entries to save. An empty selection saves the link's own item.
type SaveInput struct {
	TargetFolderID string   `json:"target_folder_id"`
	ItemIDs        []string `json:"item_ids"`
}

func (i SaveInput) Valid() bool {
	if !operations.ValidID(i.TargetFolderID) {
		return false
	}
	for _, id := range i.ItemIDs {
		if !operations.ValidID(id) {
			return false
		}
	}
	return true
}

type SavedItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// SaveResult lists what landed in the caller's folder, under the names the
// keep-both policy finally gave them.
type SaveResult struct {
	TargetFolderID string      `json:"target_folder_id"`
	TargetDriveID  string      `json:"target_drive_id"`
	SavedCount     int         `json:"saved_count"`
	Items          []SavedItem `json:"items"`
}

// SaveShare copies the item a signed-in caller unlocked through a public
// link into a folder of their own, without moving any bytes. The caller is
// the account that owns the copies; the visit proves the link was opened.
// created is false when an earlier request with the same key already saved
// the same selection.
type SaveShare func(context.Context, contract.Principal, Visit, string, string, SaveInput) (SaveResult, bool, error)

// StatusError is a package-local API error rendered by another package's
// handler, so sharing can answer an upload refusal without importing upload.
type StatusError interface {
	error
	ApiResponse() (status int, typ, message string)
}

// APIError is a sharing-owned refusal with its own HTTP shape.
type APIError struct {
	Status  int
	Type    string
	Message string
}

func (e *APIError) Error() string                      { return e.Type }
func (e *APIError) ApiResponse() (int, string, string) { return e.Status, e.Type, e.Message }

// Refusals of a save: the destination cannot hold the bytes, the shared tree
// is too large, the destination sits inside the folder being saved, or the
// key already saved a different selection.
var (
	ErrQuota        = &APIError{507, "quota_exceeded", "Saving would exceed the storage quota"}
	ErrLimit        = &APIError{422, "limit_exceeded", "The shared folder is too large to save"}
	ErrCycle        = &APIError{409, "folder_contains_itself", "The destination is inside the shared folder"}
	ErrSaveConflict = &APIError{409, "idempotency_conflict", "This key already saved a different selection"}
)

func NewToken() string {
	var raw [32]byte
	rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}
