package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"time"
)

var (
	ErrMissingGrant = errors.New("grant not found")
	ErrUnavailable  = errors.New("notification service unavailable")
)

type Filter struct {
	Unread        bool
	Before, After *time.Time
	Limit         int
}

type Item struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
	ReadAt    *time.Time      `json:"read_at"`
}

type Page struct {
	Items       []Item `json:"items"`
	UnreadCount int64  `json:"unread_count"`
}

type Outcome struct {
	Kind       string     `json:"kind"`
	Detail     string     `json:"detail,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	LastSentAt *time.Time `json:"last_sent_at,omitempty"`
}

type Backend interface {
	List(context.Context, contract.Principal, Filter) (Page, error)
	Unread(context.Context, contract.Principal) (int64, error)
	ReadOne(context.Context, contract.Principal, string) error
	ReadAll(context.Context, contract.Principal) (int64, error)
	Delete(context.Context, contract.Principal, string) error
	NotifyGrant(context.Context, contract.Principal, string) ([]Outcome, error)
}
