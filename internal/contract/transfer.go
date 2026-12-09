package contract

import "time"

type ConflictPolicy string

const (
	Fail     ConflictPolicy = "fail"
	KeepBoth ConflictPolicy = "keep_both"
	Replace  ConflictPolicy = "replace"
)

type CreateUpload struct {
	FolderID    FolderID       `json:"folder_id"`
	Name        string         `json:"name"`
	SizeBytes   int64          `json:"size_bytes"`
	SHA256      SHA256         `json:"sha256"`
	Conflict    ConflictPolicy `json:"conflict"`
	FileID      FileID         `json:"file_id,omitempty"`
	BaseVersion VersionID      `json:"base_version,omitempty"`
}

type UploadState string

const (
	Uploading       UploadState = "uploading"
	Committing      UploadState = "committing"
	Committed       UploadState = "committed"
	UploadCancelled UploadState = "cancelled"
	UploadExpired   UploadState = "expired"
)

type Part struct {
	Index     int64  `json:"index"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    SHA256 `json:"sha256"`
}

type PartRange struct {
	First int64 `json:"first"`
	Last  int64 `json:"last"`
}

// PublishedFile is the immutable snapshot returned in the upload receipt.
type PublishedFile struct {
	ID         FileID    `json:"id"`
	Name       string    `json:"name"`
	FolderID   FolderID  `json:"folder_id"`
	Size       int64     `json:"size"`
	MIMEType   string    `json:"mime_type"`
	CreatedAt  time.Time `json:"created_at"`
	ModifiedAt time.Time `json:"modified_at"`
}

type UploadReceipt struct {
	File      PublishedFile `json:"file"`
	VersionID VersionID     `json:"version_id"`
	SizeBytes int64         `json:"size_bytes"`
	SHA256    SHA256        `json:"sha256"`
}

type UploadStatus struct {
	ID             string         `json:"id"`
	State          UploadState    `json:"state"`
	PartSize       int64          `json:"part_size"`
	SizeBytes      int64          `json:"size_bytes"`
	SHA256         SHA256         `json:"sha256"`
	ExpiresAt      time.Time      `json:"expires_at"`
	Parts          []Part         `json:"parts"`
	MissingRanges  []PartRange    `json:"missing_ranges"`
	ConfirmedBytes int64          `json:"confirmed_bytes"`
	Receipt        *UploadReceipt `json:"receipt,omitempty"`
}

type CreateArchive struct {
	FileIDs   []FileID   `json:"file_ids"`
	FolderIDs []FolderID `json:"folder_ids"`
}

type ArchiveState string

const (
	ArchiveQueued    ArchiveState = "queued"
	ArchivePreparing ArchiveState = "preparing"
	ArchiveReady     ArchiveState = "ready"
	ArchiveFailed    ArchiveState = "failed"
	ArchiveExpired   ArchiveState = "expired"
)

type ArchiveStatus struct {
	ID          string       `json:"id"`
	State       ArchiveState `json:"state"`
	ExpiresAt   time.Time    `json:"expires_at"`
	SizeBytes   *int64       `json:"size_bytes,omitempty"`
	ETag        string       `json:"etag,omitempty"`
	DownloadURL string       `json:"download_url,omitempty"`
	ErrorType   string       `json:"error_type,omitempty"`
}
