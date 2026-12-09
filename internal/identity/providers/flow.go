package providers

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/mail"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

type FlowKind string

const (
	AuthorizeFlow FlowKind = "oidc_authorize"
	ExchangeFlow  FlowKind = "oidc_exchange"
	MailFlow      FlowKind = "mail"
)

const (
	AuthorizeLifetime    = 5 * time.Minute
	ExchangeLifetime     = time.Minute
	DefaultMailLifetime  = 15 * time.Minute
	ExternalReadScope    = "external:ro"
	ExternalUpgradeScope = "external-upgrade:rw"
)

type Binding struct {
	User       contract.UserID
	Generation string
}

type Flow struct {
	Kind                             FlowKind
	Actor                            contract.Principal
	User                             contract.UserID
	Subject                          Subject
	BindingGeneration                string
	Issuer, Nonce, Verifier, Mailbox string
}

type Key [32]byte

func NewToken() string {
	var random [32]byte
	rand.Read(random[:])
	return hex.EncodeToString(random[:])
}

func TokenKey(value string) (Key, bool) {
	if len(value) != 64 {
		return Key{}, false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return Key{}, false
		}
	}
	return sha256.Sum256([]byte(value)), true
}

func Mailbox(raw string) string {
	addr, err := mail.ParseAddress(strings.TrimSpace(raw))
	if err != nil || addr.Address != strings.TrimSpace(raw) || len(addr.Address) > 254 {
		return ""
	}
	return strings.ToLower(addr.Address)
}
