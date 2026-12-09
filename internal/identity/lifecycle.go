package identity

import (
	"context"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

type LifecycleAction string

const (
	CreateAccount     LifecycleAction = "account.created"
	RegisterAccount   LifecycleAction = "account.registered"
	SetAccountActive  LifecycleAction = "account.active_changed"
	SetAccountRole    LifecycleAction = "account.role_changed"
	ResetAccount      LifecycleAction = "account.password_reset"
	PromoteAccount    LifecycleAction = "account.admin_promoted"
	UpgradeAccount    LifecycleAction = "account.self_upgraded"
	TransferOwnership LifecycleAction = "account.ownership_transferred"
	DeleteAccount     LifecycleAction = "account.delete"
	SetRegistration   LifecycleAction = "registration.changed"
)

type AccountRole string

const (
	RoleUser  AccountRole = "user"
	RoleAdmin AccountRole = "admin"
	RoleOwner AccountRole = "owner"
)

func (r AccountRole) Rank() int {
	switch r {
	case RoleOwner:
		return 3
	case RoleAdmin:
		return 2
	case RoleUser:
		return 1
	default:
		return 0
	}
}

type CreateAccountInput struct {
	Username string      `json:"username"`
	Email    string      `json:"email"`
	Password string      `json:"password"`
	Role     AccountRole `json:"role"`
	Quota    *int64      `json:"quota_bytes"`
	External bool        `json:"is_external"`
	Active   *bool       `json:"active"`
}

type RegistrationInput struct {
	Email    string      `json:"email"`
	Username *string     `json:"username"`
	Password *string     `json:"password"`
	Role     AccountRole `json:"role"`
}

type LifecycleCommand struct {
	Action   LifecycleAction
	Target   contract.UserID
	Role     AccountRole
	Enabled  bool
	Password string
}

type LifecyclePublicUser struct {
	PublicUser
	Given  *string `json:"given_name,omitempty"`
	Family *string `json:"family_name,omitempty"`
	Online bool    `json:"is_online"`
}

type LifecycleFullUser struct {
	FullUser
	User            LifecyclePublicUser `json:"user"`
	Locale          *string             `json:"preferred_locale,omitempty"`
	EmailVerifiedAt *time.Time          `json:"email_verified_at,omitempty"`
	LastLoginAt     *time.Time          `json:"last_login_at"`
}

type LifecycleSelfUser struct {
	SelfUser
	Full LifecycleFullUser `json:"full"`
}

type LifecycleBackend interface {
	Create(context.Context, contract.Principal, CreateAccountInput) (LifecycleFullUser, error)
	RegisterLocal(context.Context, RegistrationInput) (LifecyclePublicUser, error)
	ChangeAccount(context.Context, contract.Principal, LifecycleCommand) (any, error)
}

type LifecycleError struct {
	Status  int
	Key     string
	Message string
	Reason  string
}

func (e *LifecycleError) Error() string { return e.Message }

func RegistrationDomainAllowed(domains []string, email string) bool {
	if len(domains) == 0 {
		return true
	}
	_, domain, found := strings.Cut(email, "@")
	if !found || domain == "" {
		return false
	}
	for _, allowed := range domains {
		if strings.EqualFold(strings.TrimSpace(domain), strings.TrimSpace(allowed)) {
			return true
		}
	}
	return false
}
