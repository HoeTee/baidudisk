package upload

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"golang.org/x/text/unicode/norm"
)

type Error struct {
	Status  int
	Type    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// ApiResponse lets the sharing handler render an upload refusal without an
// import cycle, since upload itself names the visitor principal kind.
func (e *Error) ApiResponse() (int, string, string) { return e.Status, e.Type, e.Message }

var (
	ErrInvalid         = &Error{400, "invalid_request", "Invalid upload request"}
	ErrUnauthenticated = &Error{401, "unauthenticated", "A live session is required"}
	ErrForbidden       = &Error{403, "forbidden", "Upload is not permitted"}
	ErrPasswordPending = &Error{403, "PasswordChangeRequired", "Password change required"}
	ErrNotFound        = &Error{404, "not_found", "Upload or destination not found"}
	ErrNameConflict    = &Error{409, "name_conflict", "An entry already uses this name"}
	ErrKeyConflict     = &Error{409, "idempotency_conflict", "This key already identifies a different upload"}
	ErrPartConflict    = &Error{409, "part_conflict", "This part already contains different bytes"}
	ErrMissingParts    = &Error{409, "parts_missing", "Upload parts are missing"}
	ErrCancelled       = &Error{409, "upload_cancelled", "The upload was cancelled"}
	ErrExpired         = &Error{410, "upload_expired", "The upload expired"}
	ErrStaleVersion    = &Error{412, "stale_version", "The file has changed since replacement was requested"}
	ErrSize            = &Error{413, "size_limit", "The upload exceeds a configured limit"}
	ErrDigest          = &Error{422, "digest_mismatch", "The byte count or SHA-256 does not match"}
	ErrBusy            = &Error{429, "busy", "Upload workers are busy"}
	ErrUnavailable     = &Error{503, "unavailable", "Upload is temporarily unavailable"}
	ErrQuota           = &Error{507, "quota_exceeded", "The upload would exceed quota"}
	ErrStagingFull     = &Error{507, "staging_full", "Upload staging is full"}
)

// ErrUncertainCommit marks a completion whose transaction outcome needs a receipt lookup.
var ErrUncertainCommit = errors.New("uncertain upload commit")

const MaxSafeSize = 1<<53 - 1

type Declaration struct {
	contract.CreateUpload
	PartSize int64
}

func (d Declaration) PartCount() int64 {
	if d.SizeBytes == 0 {
		return 0
	}
	return 1 + (d.SizeBytes-1)/d.PartSize
}

func (d Declaration) PartLength(index int64) (int64, error) {
	if index < 0 || index >= d.PartCount() {
		return 0, ErrInvalid
	}
	return min(d.PartSize, d.SizeBytes-index*d.PartSize), nil
}

type Session struct {
	ID      string
	State   contract.UploadState
	Expires time.Time
	Declaration
	Parts   []contract.Part
	Receipt *contract.UploadReceipt
}

func (s Session) Status() contract.UploadStatus {
	status := contract.UploadStatus{
		ID: s.ID, State: s.State, PartSize: s.PartSize, SizeBytes: s.SizeBytes,
		SHA256: s.SHA256, ExpiresAt: s.Expires.UTC(), Receipt: s.Receipt,
		Parts: append([]contract.Part{}, s.Parts...), MissingRanges: []contract.PartRange{},
	}
	next := int64(0)
	for _, part := range s.Parts {
		if part.Index > next {
			status.MissingRanges = append(status.MissingRanges, contract.PartRange{First: next, Last: part.Index - 1})
		}
		status.ConfirmedBytes += part.SizeBytes
		next = part.Index + 1
	}
	if count := s.PartCount(); next < count {
		status.MissingRanges = append(status.MissingRanges, contract.PartRange{First: next, Last: count - 1})
	}
	return status
}

type Attempt struct {
	Token  string
	Object contract.ObjectSpec
}

type Completion struct {
	Session
	Attempt *Attempt
}

type CreateRequest struct {
	ID, Key string
	Declaration
	TTL          time.Duration
	WithinLimits bool
}

type Repository interface {
	Create(context.Context, contract.Principal, CreateRequest) (Session, bool, error)
	Status(context.Context, contract.Principal, string) (Session, error)
	InspectPart(context.Context, contract.Principal, string, int64) (int64, *contract.Part, error)
	AcknowledgePart(context.Context, contract.Principal, string, contract.Part) error
	Claim(context.Context, contract.Principal, string, string, time.Duration) (Completion, error)
	Finalize(context.Context, contract.Principal, Completion, string) (contract.UploadReceipt, error)
	Abandon(context.Context, string, string) error
	Cancel(context.Context, contract.Principal, string) (Session, error)
	CleanupCandidates(context.Context, int) ([]string, error)
	PrepareCleanup(context.Context, string) (bool, error)
	ReleaseStaging(context.Context, string) error
}

func validateDeclaration(input contract.CreateUpload, partSize int64) (Declaration, error) {
	if !IsUUID(string(input.FolderID)) || input.SizeBytes < 0 || !utf8.ValidString(input.Name) {
		return Declaration{}, ErrInvalid
	}
	input.Name = norm.NFC.String(input.Name)
	if len(input.Name) == 0 || len(input.Name) > 255 || input.Name == "." || input.Name == ".." ||
		strings.ContainsAny(input.Name, "/\\") || strings.IndexFunc(input.Name, unicode.IsControl) >= 0 {
		return Declaration{}, ErrInvalid
	}
	switch input.Conflict {
	case contract.Replace:
		if !IsUUID(string(input.FileID)) || !IsUUID(string(input.BaseVersion)) {
			return Declaration{}, ErrInvalid
		}
	case contract.Fail, contract.KeepBoth:
		if input.FileID != "" || input.BaseVersion != "" {
			return Declaration{}, ErrInvalid
		}
	default:
		return Declaration{}, ErrInvalid
	}
	declaration := Declaration{CreateUpload: input, PartSize: partSize}
	if input.SizeBytes > MaxSafeSize {
		return Declaration{}, ErrSize
	}
	return declaration, nil
}

func IsUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, c := range []byte(value) {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func newID() string {
	var bytes [16]byte
	rand.Read(bytes[:])
	bytes[6] = bytes[6]&0x0f | 0x40
	bytes[8] = bytes[8]&0x3f | 0x80
	encoded := hex.EncodeToString(bytes[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:]
}

func requirePrincipal(principal contract.Principal) error {
	if !IsUUID(string(principal.UserID)) || !IsUUID(string(principal.SessionID)) {
		return ErrUnauthenticated
	}
	// A share visitor continues only the sessions its own visit opened: the
	// repository scopes every session lookup by owner_id, which for a visitor
	// is the visit id, and re-verifies the link under the policy fence.
	if principal.Kind != contract.InternalUser && principal.Kind != sharing.VisitorKind {
		return ErrForbidden
	}
	return nil
}

func publicError(err error) *Error {
	var api *Error
	if errors.As(err, &api) {
		return api
	}
	return ErrUnavailable
}

func denial(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound
}
