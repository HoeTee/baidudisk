package team

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

type Operation string

const (
	Users             Operation = "users.list"
	UserDetail        Operation = "users.detail"
	UserProfile       Operation = "users.profile"
	Directory         Operation = "users.search"
	UserQuota         Operation = "users.quota"
	Groups            Operation = "groups.list"
	GroupSearch       Operation = "groups.search"
	GroupCreate       Operation = "groups.create"
	GroupDetail       Operation = "groups.detail"
	GroupRename       Operation = "groups.rename"
	GroupMembers      Operation = "groups.members"
	GroupAdd          Operation = "groups.add_member"
	GroupRemove       Operation = "groups.remove_member"
	GroupDelete       Operation = "groups.delete"
	Drives            Operation = "drives.list_all"
	DriveCreate       Operation = "drives.create"
	DriveMembers      Operation = "drives.members"
	DriveMemberSet    Operation = "drives.set_member"
	DriveMemberRemove Operation = "drives.remove_member"
	DriveQuota        Operation = "drives.quota"
	DriveDelete       Operation = "drives.delete"
	DrivePolicySet    Operation = "drives.policies"
	PolicyDefaults    Operation = "drives.policy_defaults"
	PolicyDefaultsSet Operation = "drives.policy_defaults_set"
	PolicyDrift       Operation = "drives.policy_drift"
	GrantList         Operation = "grants.list"
	GrantIncoming     Operation = "grants.incoming"
	GrantOutgoing     Operation = "grants.outgoing"
	GrantCreate       Operation = "grants.create"
	GrantSet          Operation = "grants.set_role"
	GrantRemove       Operation = "grants.revoke"
	HandoffPreview    Operation = "users.handoff_preview"
	HandoffExecute    Operation = "users.handoff_execute"
)

// InternalGroupID names the built-in virtual group. It has no row and
// cannot be deleted, renamed or edited.
const InternalGroupID = "00000000-0000-0000-0000-000000000001"

type Subject struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type Resource struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type Expiry struct{ *time.Time }

func (e Expiry) MarshalJSON() ([]byte, error) { return json.Marshal(e.Time) }

func (e *Expiry) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		e.Time = nil
		return nil
	}
	if seconds, err := strconv.ParseInt(string(b), 10, 64); err == nil {
		date := time.Unix(seconds, 0).UTC()
		if date.Year() < 1 || date.Year() > 9999 {
			return errors.New("expiry out of range")
		}
		e.Time = &date
		return nil
	}
	var date time.Time
	if err := json.Unmarshal(b, &date); err != nil {
		return err
	}
	e.Time = &date
	return nil
}

type GrantInput struct {
	Subject  Subject  `json:"subject"`
	Resource Resource `json:"resource"`
	Role     string   `json:"role"`
	Expiry   Expiry   `json:"expires_at"`
}

type Grant struct {
	ID        string     `json:"id"`
	Subject   Subject    `json:"subject"`
	Resource  Resource   `json:"resource"`
	Role      string     `json:"role"`
	ExpiresAt *time.Time `json:"expires_at"`
	GrantedAt time.Time  `json:"granted_at"`
	GrantedBy string     `json:"granted_by"`
}

type DriveInput struct {
	Kind  string  `json:"kind"`
	Name  string  `json:"name"`
	Owner Subject `json:"owner"`
	Quota *int64  `json:"quota_bytes"`
}

type GroupInput struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

// HandoffInput is the body of the two offboarding handoff routes. The
// recipient is optional on a preview, which then reports the source assets
// alone. A key is required to execute, so a retried request returns the first
// result instead of moving the tree twice.
type HandoffInput struct {
	TargetUserID            string
	IdempotencyKey          string
	TransferSoleOwnerDrives bool
	BatchSize               int
}

const (
	// DefaultHandoffBatchSize is the number of top-level items one move
	// statement carries; a statement always moves whole subtrees.
	DefaultHandoffBatchSize = 200
	MaxHandoffBatchSize     = 1000
	MaxHandoffKeyLength     = 255
)

// HandoffDrive names a shared drive the departing user is the only effective
// owner of: without a handoff it would be left without an active owner.
type HandoffDrive struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// HandoffSummary is what a handoff would move. The totals cover the whole
// personal drive, trashed items included, because the trash moves with it and
// still counts against quota; the trashed counts are that subset.
type HandoffSummary struct {
	SourceUserID          string         `json:"source_user_id"`
	PersonalDriveID       string         `json:"personal_drive_id"`
	FileCount             int64          `json:"file_count"`
	FolderCount           int64          `json:"folder_count"`
	TotalBytes            int64          `json:"total_bytes"`
	TrashedFileCount      int64          `json:"trashed_file_count"`
	TrashedFolderCount    int64          `json:"trashed_folder_count"`
	TrashedBytes          int64          `json:"trashed_bytes"`
	SoleOwnerSharedDrives []HandoffDrive `json:"sole_owner_shared_drives"`
	// TargetUserID, TargetRemainingBytes and QuotaSufficient are null until a
	// recipient is named. The remaining figure is the smaller headroom of the
	// recipient's drive envelope and personal counter, both of which an
	// upload is charged against.
	TargetUserID         *string `json:"target_user_id"`
	TargetRemainingBytes *int64  `json:"target_remaining_bytes"`
	QuotaSufficient      *bool   `json:"quota_sufficient"`
}

// HandoffResult is the durable record of one handoff. Replayed is set when
// the same key returned a stored result instead of running again.
type HandoffResult struct {
	ID                string         `json:"id"`
	SourceUserID      string         `json:"source_user_id"`
	TargetUserID      string         `json:"target_user_id"`
	HandoffFolderID   string         `json:"handoff_folder_id"`
	HandoffFolderName string         `json:"handoff_folder_name"`
	Status            string         `json:"status"`
	TransferredFiles  int64          `json:"transferred_files"`
	TransferredBytes  int64          `json:"transferred_bytes"`
	TransferredDrives int            `json:"transferred_drives"`
	SharedDrives      []HandoffDrive `json:"shared_drives"`
	Replayed          bool           `json:"replayed"`
	CreatedAt         time.Time      `json:"created_at"`
}

type Page struct {
	Query         string
	Limit, Offset int
	IncludeSelf   bool
}

// ResourceQuery is the cursor-paged contract shared by the two grant
// listings. Limit is already clamped to [1, MaxResourceLimit].
type ResourceQuery struct {
	Order         string
	Cursor        string
	Limit         int
	Reverse       bool
	ResourceTypes []string
}

const (
	DefaultResourceLimit = 50
	MaxResourceLimit     = 200
	maxCursorLength      = 2048
)

// ResourceKinds are the resource types a grant listing can address.
var ResourceKinds = []string{"file", "folder", "drive"}

// Resource cursor orders. The two listings accept disjoint sets apart from
// name and type, so each pins its own allowlist.
var (
	IncomingOrders = []string{"granted_at", "granted_by", "name", "type"}
	OutgoingOrders = []string{"first_shared_at", "name", "type", "subject", "role"}
)

// Drive policy knobs, in report order.
var PolicyKnobs = []string{
	"forbid_sharing", "forbid_external_sharing", "forbid_public_links", "forbid_cross_drive_move",
	"forbid_owner_role_change", "include_in_photo_index", "include_in_music_index", "read_only",
	"max_public_link_days", "require_public_link_password",
}

const (
	DayCapKnob = "max_public_link_days"
	maxDayCap  = 1<<32 - 1
)

// Drive kinds a policy default can be set for.
var DriveKinds = []string{"personal", "shared"}

// PolicyBag is a policy JSON object keyed by knob name.
type PolicyBag map[string]json.RawMessage

// DrivePolicies is the typed view of a policy bag. Every knob is always on
// the wire; an unset day cap is null.
type DrivePolicies struct {
	ForbidSharing             bool `json:"forbid_sharing"`
	ForbidExternalSharing     bool `json:"forbid_external_sharing"`
	ForbidPublicLinks         bool `json:"forbid_public_links"`
	ForbidCrossDriveMove      bool `json:"forbid_cross_drive_move"`
	ForbidOwnerRoleChange     bool `json:"forbid_owner_role_change"`
	IncludeInPhotoIndex       bool `json:"include_in_photo_index"`
	IncludeInMusicIndex       bool `json:"include_in_music_index"`
	ReadOnly                  bool `json:"read_only"`
	MaxPublicLinkDays         *int `json:"max_public_link_days"`
	RequirePublicLinkPassword bool `json:"require_public_link_password"`
}

// WeakerDrive is one drive whose effective policy is laxer than its kind's
// default on the listed knobs.
type WeakerDrive struct {
	ID    string   `json:"id"`
	Name  *string  `json:"name"`
	Kind  string   `json:"kind"`
	Knobs []string `json:"knobs"`
}

type PolicyKnobImpact struct {
	Knob      string `json:"knob"`
	Follows   int    `json:"follows"`
	Overrides int    `json:"overrides"`
}

// PolicyDefaultsImpact is what replacing a kind's default would do.
type PolicyDefaultsImpact struct {
	ByKnob                  []PolicyKnobImpact `json:"by_knob"`
	DrivesAffected          int                `json:"drives_affected"`
	DrivesWeakerThanDefault int                `json:"drives_weaker_than_default"`
	WeakerDrives            []WeakerDrive      `json:"weaker_drives"`
}

// PolicyDriveState is one drive as the policy reports read it: the knobs it
// overrides explicitly and the policy in force on it.
type PolicyDriveState struct {
	ID        string
	Name      string
	Overrides PolicyBag
	Effective DrivePolicies
}

type IncomingResource struct {
	ResourceType string          `json:"resource_type"`
	Resource     json.RawMessage `json:"resource"`
	GrantedAt    time.Time       `json:"granted_at"`
	GrantedBy    string          `json:"granted_by"`
	Permissions  []string        `json:"permissions"`
}

type OutgoingGrant struct {
	GrantID        string     `json:"grant_id"`
	SubjectType    string     `json:"subject_type"`
	SubjectID      string     `json:"subject_id"`
	SubjectDisplay string     `json:"subject_display"`
	Role           string     `json:"role"`
	GrantedAt      time.Time  `json:"granted_at"`
	ExpiresAt      *time.Time `json:"expires_at"`
	HasPassword    bool       `json:"has_password"`
	IsExternal     bool       `json:"is_external"`
}

type OutgoingResource struct {
	ResourceType  string          `json:"resource_type"`
	Resource      json.RawMessage `json:"resource"`
	FirstSharedAt time.Time       `json:"first_shared_at"`
	Grants        []OutgoingGrant `json:"grants"`
}

type ResourcePage[T any] struct {
	Items []T     `json:"items"`
	Next  *string `json:"next_cursor"`
}

// Permissions expands a role level into its permission bundle, sorted by name.
func Permissions(level int) []string {
	switch level {
	case 3:
		return []string{"comment", "create", "delete", "manage", "read", "share", "update"}
	case 2:
		return []string{"comment", "create", "read", "update"}
	case 1:
		return []string{"read"}
	}
	return []string{}
}

// ParsePolicyBag decodes a policy request body. Unknown knobs and wrongly
// typed values are refused rather than dropped: a knob stored where it does
// nothing is a setting an admin believes they made. A null value is kept as
// the caller's "remove this override".
func ParsePolicyBag(data []byte) (PolicyBag, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil || object == nil {
		return nil, ErrInvalid
	}
	return object, ValidatePolicyBag(object)
}

// ValidatePolicyBag refuses an unknown knob or a value of the wrong type.
func ValidatePolicyBag(bag PolicyBag) error {
	for knob, value := range bag {
		if !slices.Contains(PolicyKnobs, knob) {
			return &Error{Status: 400, Code: "unknown_policy", Message: "Unknown policy knob: " + knob}
		}
		if err := validKnobValue(knob, value); err != nil {
			return err
		}
	}
	return nil
}

// DecodePolicyBag is the lenient read of a stored bag.
func DecodePolicyBag(data []byte) PolicyBag {
	var bag PolicyBag
	_ = json.Unmarshal(data, &bag)
	return bag
}

// ValidateDriveKind refuses a kind no drive can have.
func ValidateDriveKind(kind string) error {
	if !slices.Contains(DriveKinds, kind) {
		return &Error{Status: 400, Code: "invalid_drive_kind", Message: "Unknown drive kind"}
	}
	return nil
}

func validKnobValue(knob string, value json.RawMessage) error {
	invalid := &Error{Status: 400, Code: "invalid_policy", Message: "Policy knob has an unsupported value: " + knob}
	if knob != DayCapKnob {
		switch string(value) {
		case "null", "true", "false":
			return nil
		}
		return invalid
	}
	if string(value) == "null" {
		return nil
	}
	if _, ok := dayCap(value); !ok {
		return invalid
	}
	return nil
}

// KnobAppliesToKind reports whether a knob can mean anything for a drive
// kind. Personal-drive membership is fixed by a guard that runs before any
// policy is read, so locking its Owner roster changes nothing.
func KnobAppliesToKind(knob, kind string) bool {
	return knob != "forbid_owner_role_change" || kind != "personal"
}

// Defaultable reports whether a knob may sit in a kind's default bag.
// read_only is the operational state of one drive, never a standing posture.
func Defaultable(knob string) bool { return knob != "read_only" }

// ValidateDefaults refuses a default bag that could not take effect on a kind.
func ValidateDefaults(kind string, bag PolicyBag) error {
	if err := ValidateDriveKind(kind); err != nil {
		return err
	}
	if err := ValidatePolicyBag(bag); err != nil {
		return err
	}
	for knob, value := range bag {
		switch {
		case !Defaultable(knob):
			return &Error{Status: 400, Code: "invalid_policy", Message: "Policy cannot be a default: " + knob}
		case !KnobAppliesToKind(knob, kind):
			return &Error{Status: 400, Code: "invalid_policy", Message: "Policy does not apply to " + kind + " drives: " + knob}
		case string(value) == "null":
			return &Error{Status: 400, Code: "invalid_policy", Message: "A default cannot be null: " + knob}
		}
	}
	return nil
}

// ReadPolicies is the lenient typed read of a stored bag: an unknown knob or
// a wrong type reads as unset rather than failing the read.
func ReadPolicies(bag PolicyBag) (p DrivePolicies) {
	for _, knob := range PolicyKnobs {
		if value, ok := bag[knob]; ok {
			applyKnob(&p, knob, value)
		}
	}
	return p
}

// ResolvePolicies lays the explicit overrides of a drive on top of a default.
func ResolvePolicies(def DrivePolicies, overrides PolicyBag) DrivePolicies {
	p := def
	for _, knob := range PolicyKnobs {
		if value, ok := overrides[knob]; ok {
			applyKnob(&p, knob, value)
		}
	}
	return p
}

func applyKnob(p *DrivePolicies, knob string, value json.RawMessage) {
	flag := string(value) == "true"
	days, number := dayCap(value)
	switch knob {
	case "forbid_sharing":
		p.ForbidSharing = flag
	case "forbid_external_sharing":
		p.ForbidExternalSharing = flag
	case "forbid_public_links":
		p.ForbidPublicLinks = flag
	case "forbid_cross_drive_move":
		p.ForbidCrossDriveMove = flag
	case "forbid_owner_role_change":
		p.ForbidOwnerRoleChange = flag
	case "include_in_photo_index":
		p.IncludeInPhotoIndex = flag
	case "include_in_music_index":
		p.IncludeInMusicIndex = flag
	case "read_only":
		p.ReadOnly = flag
	case "require_public_link_password":
		p.RequirePublicLinkPassword = flag
	case DayCapKnob:
		p.MaxPublicLinkDays = nil
		if number {
			p.MaxPublicLinkDays = &days
		}
	}
}

// dayCap reads a day cap literal. It parses the raw JSON text, so a quoted
// number, a fraction or an exponent is refused rather than coerced.
func dayCap(value json.RawMessage) (days int, number bool) {
	parsed, err := strconv.ParseInt(string(value), 10, 64)
	if err != nil || parsed < 1 || parsed > maxDayCap {
		return 0, false
	}
	return int(parsed), true
}

// KnobValue reads one knob as a bool, or as *int for the day cap where nil
// means no cap.
func (p DrivePolicies) KnobValue(knob string) any {
	switch knob {
	case DayCapKnob:
		return p.MaxPublicLinkDays
	case "forbid_sharing":
		return p.ForbidSharing
	case "forbid_external_sharing":
		return p.ForbidExternalSharing
	case "forbid_public_links":
		return p.ForbidPublicLinks
	case "forbid_cross_drive_move":
		return p.ForbidCrossDriveMove
	case "forbid_owner_role_change":
		return p.ForbidOwnerRoleChange
	case "include_in_photo_index":
		return p.IncludeInPhotoIndex
	case "include_in_music_index":
		return p.IncludeInMusicIndex
	case "read_only":
		return p.ReadOnly
	case "require_public_link_password":
		return p.RequirePublicLinkPassword
	}
	return nil
}

// Equal reports whether two typed bags agree on every knob.
func (p DrivePolicies) Equal(other DrivePolicies) bool {
	for _, knob := range PolicyKnobs {
		if !sameKnobValue(p.KnobValue(knob), other.KnobValue(knob)) {
			return false
		}
	}
	return true
}

func sameKnobValue(a, b any) bool {
	capA, aCap := a.(*int)
	capB, bCap := b.(*int)
	if !aCap && !bCap {
		return a == b
	}
	if capA == nil || capB == nil {
		return capA == nil && capB == nil
	}
	return *capA == *capB
}

// atLeastAsStrict reports whether effective is not laxer than target on one
// knob. The direction is not uniform: true is stricter for the forbid_*
// family, false is stricter for the opt-in index flags, and a smaller day
// cap is stricter than a larger one or none at all.
func atLeastAsStrict(effective, target DrivePolicies, knob string) bool {
	switch knob {
	case "include_in_photo_index", "include_in_music_index":
		return !effective.KnobValue(knob).(bool) || target.KnobValue(knob).(bool)
	case DayCapKnob:
		cap, targetCap := effective.MaxPublicLinkDays, target.MaxPublicLinkDays
		switch {
		case targetCap == nil:
			return true
		case cap == nil:
			return false
		}
		return *cap <= *targetCap
	}
	return effective.KnobValue(knob).(bool) || !target.KnobValue(knob).(bool)
}

// WeakerKnobs lists the knobs a drive kind may default where effective is
// less restrictive than target. Empty means compliant.
func WeakerKnobs(effective, target DrivePolicies, kind string) []string {
	var weaker []string
	for _, knob := range PolicyKnobs {
		if KnobAppliesToKind(knob, kind) && Defaultable(knob) && !atLeastAsStrict(effective, target, knob) {
			weaker = append(weaker, knob)
		}
	}
	return weaker
}

// Drift names the drives of a kind whose policy in force is laxer than target.
func Drift(kind string, target DrivePolicies, drives []PolicyDriveState) []WeakerDrive {
	var weaker []WeakerDrive
	for _, drive := range drives {
		if knobs := WeakerKnobs(drive.Effective, target, kind); len(knobs) > 0 {
			weaker = append(weaker, WeakerDrive{ID: drive.ID, Name: &drive.Name, Kind: kind, Knobs: knobs})
		}
	}
	return weaker
}

// PreviewDefaults computes what replacing the kind's default with candidate
// would do, without writing it. It resolves from each drive's explicit
// overrides alone, which is what the stored default would resolve to.
func PreviewDefaults(kind string, candidate, current DrivePolicies, drives []PolicyDriveState) PolicyDefaultsImpact {
	impact := PolicyDefaultsImpact{ByKnob: []PolicyKnobImpact{}, WeakerDrives: []WeakerDrive{}}
	for _, knob := range PolicyKnobs {
		if !Defaultable(knob) || !KnobAppliesToKind(knob, kind) {
			continue
		}
		entry := PolicyKnobImpact{Knob: knob}
		for _, drive := range drives {
			if _, overridden := drive.Overrides[knob]; overridden {
				entry.Overrides++
			} else if !sameKnobValue(current.KnobValue(knob), candidate.KnobValue(knob)) {
				entry.Follows++
			}
		}
		impact.ByKnob = append(impact.ByKnob, entry)
	}
	after := make([]PolicyDriveState, len(drives))
	for i, drive := range drives {
		if !ResolvePolicies(current, drive.Overrides).Equal(ResolvePolicies(candidate, drive.Overrides)) {
			impact.DrivesAffected++
		}
		drive.Effective = ResolvePolicies(candidate, drive.Overrides)
		after[i] = drive
	}
	impact.WeakerDrives = Drift(kind, candidate, after)
	impact.DrivesWeakerThanDefault = len(impact.WeakerDrives)
	return impact
}

type Request struct {
	Operation    Operation
	ID           string
	Kind         string
	AdminDrive   bool
	MemberCreate bool
	Page         Page
	Resources    ResourceQuery
	Group        GroupInput
	Drive        DriveInput
	Grant        GrantInput
	Policies     PolicyBag
	// Remove lists the knobs a policy patch sent as null, which drops the
	// drive's override instead of storing a null.
	Remove  []string
	DryRun  bool
	Quota   *int64
	Changed bool
	GrantID string
	DriveID string
	Handoff HandoffInput
}

// Change is emitted inside the mutation transaction for an optional operation recorder.
type Change struct {
	Operation Operation
	Actor     contract.UserID
	Session   contract.SessionID
	Resource  Resource
	Subject   Subject
	Role      string
	Quota     *int64
	GrantID   string
	DriveID   string
	Expiry    *time.Time
	Name      *string
}

type Backend interface {
	Execute(context.Context, contract.Principal, Request) (any, error)
}

type Error struct {
	Status        int
	Code, Message string
}

func (e *Error) Error() string { return e.Code }

var (
	ErrInvalid     = &Error{400, "invalid_request", "Invalid request"}
	ErrDenied      = &Error{403, "forbidden", "Request forbidden"}
	ErrMissing     = &Error{404, "not_found", "Resource not found"}
	ErrLastOwner   = &Error{400, "last_owner", "A shared drive must retain a permanent active owner"}
	ErrPersonal    = &Error{405, "method_not_allowed", "Personal drive membership is fixed"}
	ErrUndeletable = &Error{405, "method_not_allowed", "The default Personal drive cannot be deleted"}
	ErrNotEmpty    = &Error{409, "drive_not_empty", "Drive is not empty. Move or trash its contents before deleting"}
	ErrVirtual     = &Error{400, "virtual_group", "The built-in virtual group cannot be deleted"}
	// ErrHandoffDrive: an external account owns no personal drive.
	ErrHandoffDrive = &Error{409, "handoff_no_personal_drive", "The user has no personal drive to hand off"}
	// ErrHandoffTarget: the recipient must be another active internal user.
	ErrHandoffTarget = &Error{409, "handoff_target_unavailable", "The handoff recipient must be a different active internal user"}
	// ErrHandoffEmpty: nothing would move and no drive would change hands.
	ErrHandoffEmpty = &Error{409, "handoff_empty", "The user has no assets to hand off"}
	// ErrHandoffKey: the key was already recorded for another source or recipient.
	ErrHandoffKey = &Error{409, "idempotency_key_conflict", "The idempotency key was already used for a different handoff"}
)
