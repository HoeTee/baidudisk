// Package operations defines the product operation log and its read contracts.
package operations

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type Action string
type ActorKind string
type TargetKind string
type OperationID string
type Fingerprint [32]byte

const (
	UserActor  ActorKind = "user"
	ShareActor ActorKind = "share"

	FileTarget    TargetKind = "file"
	FolderTarget  TargetKind = "folder"
	ArchiveTarget TargetKind = "archive"
	DriveTarget   TargetKind = "drive"
	GroupTarget   TargetKind = "group"
	UserTarget    TargetKind = "user"
	SettingTarget TargetKind = "setting"
	SessionTarget TargetKind = "session"
	JobTarget     TargetKind = "job_run"
	BannerTarget  TargetKind = "banner"

	GrantTarget TargetKind = "grant"
	ShareTarget TargetKind = "share"

	UploadCommitted        Action = "upload_committed"
	ContentReplaced        Action = "content_replaced"
	VersionRestored        Action = "version_restored"
	Moved                  Action = "moved"
	Renamed                Action = "renamed"
	Copied                 Action = "copied"
	Trashed                Action = "trashed"
	Restored               Action = "restored"
	Purged                 Action = "purged"
	DriveCreated           Action = "drive_created"
	DriveUpdated           Action = "drive_updated"
	DriveDeleted           Action = "drive_deleted"
	GroupCreated           Action = "group_created"
	GroupUpdated           Action = "group_updated"
	GroupDeleted           Action = "group_deleted"
	MembershipChanged      Action = "membership_changed"
	QuotaChanged           Action = "quota_changed"
	GrantChanged           Action = "grant_changed"
	GrantRevoked           Action = "grant_revoked"
	ShareCreated           Action = "share_created"
	ShareUpdated           Action = "share_updated"
	ShareRevoked           Action = "share_revoked"
	DownloadStarted        Action = "download_started"
	AccountCreated         Action = "account_created"
	AccountRegistered      Action = "account_registered"
	AccountActiveChanged   Action = "account_active_changed"
	AccountRoleChanged     Action = "account_role_changed"
	AccountPasswordReset   Action = "account_password_reset"
	AccountUpgraded        Action = "account_upgraded"
	OwnershipTransferred   Action = "ownership_transferred"
	RegistrationChanged    Action = "registration_changed"
	MailEligibilityChanged Action = "mail_eligibility_changed"
	SessionRevoked         Action = "session_revoked"
	JobTriggered           Action = "job_triggered"
	JobResumed             Action = "job_resumed"
	JobPaused              Action = "job_paused"
	JobCancelled           Action = "job_cancelled"
	BannerCreated          Action = "banner_created"
	BannerUpdated          Action = "banner_updated"
	BannerDeleted          Action = "banner_deleted"
	ThemeSelected          Action = "theme_selected"
)

type actionSpec struct {
	targets []TargetKind
	version bool
}

var actions = map[Action]actionSpec{
	UploadCommitted:        {[]TargetKind{FileTarget}, true},
	ContentReplaced:        {[]TargetKind{FileTarget}, true},
	VersionRestored:        {[]TargetKind{FileTarget}, true},
	Moved:                  {targets: []TargetKind{FileTarget, FolderTarget}},
	Renamed:                {targets: []TargetKind{FileTarget, FolderTarget}},
	Copied:                 {targets: []TargetKind{FileTarget, FolderTarget}},
	Trashed:                {targets: []TargetKind{FileTarget, FolderTarget}},
	Restored:               {targets: []TargetKind{FileTarget, FolderTarget}},
	Purged:                 {targets: []TargetKind{FileTarget, FolderTarget}},
	DriveCreated:           {targets: []TargetKind{DriveTarget}},
	DriveUpdated:           {targets: []TargetKind{DriveTarget}},
	DriveDeleted:           {targets: []TargetKind{DriveTarget}},
	GroupCreated:           {targets: []TargetKind{GroupTarget}},
	GroupUpdated:           {targets: []TargetKind{GroupTarget}},
	GroupDeleted:           {targets: []TargetKind{GroupTarget}},
	MembershipChanged:      {targets: []TargetKind{GroupTarget, GrantTarget}},
	QuotaChanged:           {targets: []TargetKind{DriveTarget, UserTarget}},
	GrantChanged:           {targets: []TargetKind{GrantTarget}},
	GrantRevoked:           {targets: []TargetKind{GrantTarget}},
	ShareCreated:           {targets: []TargetKind{ShareTarget}},
	ShareUpdated:           {targets: []TargetKind{ShareTarget}},
	ShareRevoked:           {targets: []TargetKind{ShareTarget}},
	DownloadStarted:        {targets: []TargetKind{FileTarget, ArchiveTarget}},
	AccountCreated:         {targets: []TargetKind{UserTarget}},
	AccountRegistered:      {targets: []TargetKind{UserTarget}},
	AccountActiveChanged:   {targets: []TargetKind{UserTarget}},
	AccountRoleChanged:     {targets: []TargetKind{UserTarget}},
	AccountPasswordReset:   {targets: []TargetKind{UserTarget}},
	AccountUpgraded:        {targets: []TargetKind{UserTarget}},
	OwnershipTransferred:   {targets: []TargetKind{UserTarget}},
	RegistrationChanged:    {targets: []TargetKind{SettingTarget}},
	MailEligibilityChanged: {targets: []TargetKind{UserTarget}},
	SessionRevoked:         {targets: []TargetKind{SessionTarget}},
	JobTriggered:           {targets: []TargetKind{JobTarget}},
	JobResumed:             {targets: []TargetKind{JobTarget}},
	JobPaused:              {targets: []TargetKind{JobTarget}},
	JobCancelled:           {targets: []TargetKind{JobTarget}},
	BannerCreated:          {targets: []TargetKind{BannerTarget}},
	BannerUpdated:          {targets: []TargetKind{BannerTarget}},
	BannerDeleted:          {targets: []TargetKind{BannerTarget}},
	ThemeSelected:          {targets: []TargetKind{SettingTarget}},
}

var (
	ErrInvalid         = errors.New("invalid operation request")
	ErrConflict        = errors.New("operation key reused with different semantics")
	ErrUnauthenticated = errors.New("operation reader requires authentication")
	ErrForbidden       = errors.New("operation reader forbidden")
	uuid               = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func ValidID(id string) bool {
	return uuid.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

type Actor struct {
	Kind ActorKind `json:"kind"`
	ID   string    `json:"id"`
	Name *string   `json:"name"`
}

type Target struct {
	Kind TargetKind `json:"kind"`
	ID   string     `json:"id"`
	Name *string    `json:"name"`
}

// Event stores catalog identities and optional display labels captured at the operation.
// A nil DriveID denotes a global operation or a multi-drive archive.
type Event struct {
	Actor          Actor       `json:"actor"`
	Action         Action      `json:"action"`
	DriveID        *string     `json:"drive_id"`
	Target         Target      `json:"target"`
	OperationID    OperationID `json:"operation_id"`
	ParentBeforeID *string     `json:"parent_before_id"`
	ParentAfterID  *string     `json:"parent_after_id"`
	FileID         *string     `json:"file_id"`
	VersionID      *string     `json:"version_id"`
}

type Append struct {
	Event
	Fingerprint Fingerprint `json:"-"` // Hash of normalized operation semantics.
}

func (e Append) Validate() error {
	spec, ok := actions[e.Action]
	if !ok || !validActorKind(e.Actor.Kind) || !ValidID(e.Actor.ID) || !ValidID(e.Target.ID) ||
		!ValidID(string(e.OperationID)) || e.Fingerprint == (Fingerprint{}) ||
		!validLabel(e.Actor.Name) || !validLabel(e.Target.Name) {
		return ErrInvalid
	}
	for _, id := range []*string{e.DriveID, e.ParentBeforeID, e.ParentAfterID, e.FileID, e.VersionID} {
		if id != nil && !ValidID(*id) {
			return ErrInvalid
		}
	}
	if !targetAllowed(spec, e.Target.Kind) || e.Actor.Kind == ShareActor && (e.Action != DownloadStarted || e.Actor.Name != nil) {
		return ErrInvalid
	}
	if e.Target.Kind == DriveTarget && (e.DriveID == nil || *e.DriveID != e.Target.ID) ||
		e.Target.Kind == FileTarget && (e.FileID == nil || *e.FileID != e.Target.ID) ||
		e.VersionID != nil && e.FileID == nil || (spec.version || e.Action == DownloadStarted && e.Target.Kind == FileTarget) && e.VersionID == nil {
		return ErrInvalid
	}
	switch e.Target.Kind {
	case FileTarget, FolderTarget, GrantTarget, ShareTarget:
		if e.DriveID == nil {
			return ErrInvalid
		}
	}
	if (e.ParentBeforeID != nil || e.ParentAfterID != nil) && e.Target.Kind != FileTarget && e.Target.Kind != FolderTarget {
		return ErrInvalid
	}
	if e.FileID != nil && e.Target.Kind != FileTarget && e.Target.Kind != ShareTarget && e.Target.Kind != GrantTarget {
		return ErrInvalid
	}
	return nil
}

func targetAllowed(spec actionSpec, target TargetKind) bool {
	for _, kind := range spec.targets {
		if kind == target {
			return true
		}
	}
	return false
}

func validActorKind(k ActorKind) bool { return k == UserActor || k == ShareActor }

func validLabel(value *string) bool {
	return value == nil || len(*value) <= 1024 && utf8.ValidString(*value) && !strings.ContainsRune(*value, 0)
}

// AdmitsDownload identifies the GET response path that can send original or ZIP bytes.
// Call it only after live authorization, opening the pinned object, and resolving HTTP preconditions.
func AdmitsDownload(method string, status int) bool {
	return method == "GET" && (status == 200 || status == 206)
}

type Record struct {
	Event
	ID         int64     `json:"event_id,string"`
	OccurredAt time.Time `json:"occurred_at"`
}

type Filter struct {
	ActorKind ActorKind `json:"actor_kind"`
	ActorID   string    `json:"actor_id"`
	Action    Action    `json:"action"`
	DriveID   string    `json:"drive_id"`
	From      time.Time `json:"from"`
	Until     time.Time `json:"until"`
}

func (f Filter) valid() bool {
	_, validAction := actions[f.Action]
	return (f.Action == "" || validAction) && (f.DriveID == "" || ValidID(f.DriveID)) &&
		(f.ActorKind == "" && f.ActorID == "" || validActorKind(f.ActorKind) && ValidID(f.ActorID)) &&
		(f.From.IsZero() || f.Until.IsZero() || f.From.Before(f.Until))
}

type Position struct {
	OccurredAt time.Time `json:"at"`
	ID         int64     `json:"id"`
}

type ReadQuery struct {
	Filter   Filter
	Snapshot string
	After    *Position
	Limit    int
}

const maxSnapshot = 8 * 1024

func (q ReadQuery) Validate() error {
	if !q.Filter.valid() || q.Limit < 1 || q.Limit > 1000 || len(q.Snapshot) > maxSnapshot ||
		q.After != nil && (q.Snapshot == "" || q.After.ID < 1 || q.After.OccurredAt.IsZero()) {
		return ErrInvalid
	}
	return nil
}

// Reader returns up to Limit+1 rows and the snapshot used to select them.
type Reader interface {
	Read(context.Context, ReadQuery) ([]Record, string, error)
}

type ChangeOrder string

const (
	ChangedAt ChangeOrder = "changed_at"
	Modifier  ChangeOrder = "modifier"
)

type ChangePosition struct {
	Position
	ModifierID string    `json:"modifier_id"`
	LaneLatest time.Time `json:"lane_latest"`
}

type ChangeQuery struct {
	From, Until time.Time
	PersonID    string
	Order       ChangeOrder
	After       *ChangePosition
	Limit       int
	PerLane     int
}

func (q ChangeQuery) Validate() error {
	if q.From.IsZero() || q.Until.IsZero() || !q.From.Before(q.Until) || q.Until.Sub(q.From) > 90*24*time.Hour ||
		q.Limit < 1 || q.Limit > 200 || q.Order != ChangedAt && q.Order != Modifier ||
		q.PerLane < 0 || q.PerLane > 50 || q.PerLane > 0 && q.Order != Modifier ||
		q.PersonID != "" && !ValidID(q.PersonID) {
		return ErrInvalid
	}
	if q.After != nil && (q.After.ID < 1 || q.After.OccurredAt.Before(q.From) || !q.After.OccurredAt.Before(q.Until) ||
		!ValidID(q.After.ModifierID) || q.PersonID != "" && q.PersonID != q.After.ModifierID ||
		q.Order == Modifier && (q.After.LaneLatest.Before(q.After.OccurredAt) || !q.After.LaneLatest.Before(q.Until))) {
		return ErrInvalid
	}
	return nil
}

type ChangeTouch struct {
	ChangePosition
	FileID    string
	LaneTotal *int64
}

type ChangePage struct {
	Items []ChangeTouch
	Next  *ChangePosition
}
