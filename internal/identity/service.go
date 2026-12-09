package identity

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

var (
	ErrInvalid           = errors.New("invalid request")
	ErrSession           = errors.New("live session required")
	ErrDenied            = errors.New("request forbidden")
	ErrMissing           = errors.New("session not found")
	ErrCurrentPassword   = errors.New("current password is incorrect")
	ErrPasswordUnchanged = errors.New("new password must differ from the current password")
	ErrPasswordPending   = errors.New("password change required")
	ErrUsernameTaken     = errors.New("username is already taken")
	ErrUsernameClaimed   = errors.New("username is already claimed and cannot be changed")
	ErrBusy              = errors.New("password workers are busy")
)

type ProfilePatch struct {
	Username    *string                    `json:"username"`
	Given       *string                    `json:"given_name"`
	Family      *string                    `json:"family_name"`
	Locale      *string                    `json:"preferred_locale"`
	Notify      *bool                      `json:"notify_on_share"`
	Preferences map[string]json.RawMessage `json:"ui_preferences"`
}

type SessionFilter struct {
	User           string
	IncludeRevoked bool
	Limit          int
	Offset         int64
}

type SessionSummary struct {
	ID         string    `json:"id"`
	User       string    `json:"user_id"`
	Created    time.Time `json:"created_at"`
	Expires    time.Time `json:"expires_at"`
	LastSeen   time.Time `json:"last_seen_at"`
	CreatedIP  *string   `json:"created_ip"`
	LastSeenIP *string   `json:"last_seen_ip"`
	UserAgent  *string   `json:"user_agent"`
	Bound      bool      `json:"is_bound"`
	DPoPPrefix *string   `json:"dpop_jkt_prefix"`
	Revoked    bool      `json:"is_revoked"`
	Active     bool      `json:"is_active"`
	Online     bool      `json:"is_online"`
	Origin     string    `json:"origin"`
	Current    bool      `json:"is_current"`
}

type SessionsPage struct {
	Sessions []SessionSummary `json:"sessions"`
	Limit    int              `json:"limit"`
	Offset   int64            `json:"offset"`
}

type SessionView uint8

const (
	OwnSessions SessionView = iota
	AdminSessions
)

type Backend interface {
	UpdateProfile(context.Context, contract.Principal, ProfilePatch) (SelfUser, error)
	UpdateImage(context.Context, contract.Principal, *string) error
	ChangePassword(context.Context, contract.Principal, string, string) error
	ListSessions(context.Context, contract.Principal, SessionView, SessionFilter) (SessionsPage, error)
	RevokeSession(context.Context, contract.Principal, SessionView, contract.SessionID) error
}

type PublicUser struct {
	ID       string  `json:"id"`
	Username *string `json:"username"`
	Email    string  `json:"email"`
	Role     string  `json:"role"`
	External bool    `json:"is_external"`
	Given    *string `json:"given_name"`
	Family   *string `json:"family_name"`
	Image    *string `json:"image"`
}

type FullUser struct {
	User             PublicUser `json:"user"`
	Active           bool       `json:"active"`
	HasPassword      bool       `json:"has_password"`
	Used             int64      `json:"storage_used_bytes"`
	Quota            int64      `json:"storage_quota_bytes"`
	Locale           *string    `json:"preferred_locale"`
	Created          time.Time  `json:"created_at"`
	Updated          time.Time  `json:"updated_at"`
	OpaqueRegistered bool       `json:"opaque_registered"`
	OpaqueMigrated   bool       `json:"opaque_migrated"`
}

type SelfUser struct {
	Full            FullUser        `json:"full"`
	PasswordPending bool            `json:"force_password_change"`
	Preferences     json.RawMessage `json:"ui_preferences"`
	Notify          bool            `json:"notify_on_share"`
	CanEditImage    bool            `json:"can_edit_image"`
	DPoPBound       bool            `json:"is_dpop_bound"`
	Upgradable      bool            `json:"is_upgradable"`
	BrowserScopes   []string        `json:"browser_scopes,omitempty"`
}
