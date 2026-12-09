package realtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	admin "github.com/AtalayaLabs/OxiCloud/internal/operationsadmin"
)

const (
	TicketTTL = 30 * time.Second
	maxTopics = 64
	queueSize = 32
)

var (
	ErrTicketLimit = errors.New("realtime ticket limit reached")
	ErrSession     = errors.New("realtime session unavailable")
	ErrTicket      = errors.New("realtime ticket unavailable")
)

type TopicKind string

const (
	Folder        TopicKind = "folder"
	Notifications TopicKind = "notifications"
	UserAuthz     TopicKind = "authz"
	ServerStatus  TopicKind = "server_status"
	Job           TopicKind = "job"
)

type Topic struct {
	Kind TopicKind
	ID   string
}

func ParseTopic(raw string) (Topic, bool) {
	if raw == "server:status" {
		return Topic{Kind: ServerStatus}, true
	}
	prefix, tail, ok := strings.Cut(raw, ":")
	if !ok {
		return Topic{}, false
	}
	switch prefix {
	case "job":
		switch tail {
		case admin.ConsistencyJob, admin.CollectorJob, admin.HistoryJob:
			return Topic{Job, tail}, true
		}
	case "folder":
		if operations.ValidID(tail) {
			return Topic{Folder, tail}, true
		}
	case "user":
		id, kind, ok := strings.Cut(tail, ":")
		if ok && operations.ValidID(id) && (kind == string(Notifications) || kind == string(UserAuthz)) {
			return Topic{TopicKind(kind), id}, true
		}
	}
	return Topic{}, false
}

func (t Topic) String() string {
	if t.Kind == ServerStatus {
		return "server:status"
	}
	if t.Kind == Folder {
		return "folder:" + t.ID
	}
	if t.Kind == Job {
		return "job:" + t.ID
	}
	return "user:" + t.ID + ":" + string(t.Kind)
}

type Backend interface {
	Issue(context.Context, contract.Principal) (string, error)
	Redeem(context.Context, contract.Principal, string) error
	// Check executes send under the same live session and policy gate.
	Check(context.Context, contract.Principal, []Topic, func([]bool) error) error
}

type peer struct {
	user    contract.UserID
	updates chan Topic
	cancel  context.CancelFunc
}

// Hub routes hints by exact topic. A slow reader disconnects and refetches
// on reconnect. The receiver always reauthorizes before writing a hint.
type Hub struct {
	mu      sync.Mutex
	offline bool
	rooms   map[Topic]map[*peer]struct{}
	peers   map[*peer]struct{}
	users   map[contract.UserID]int
}

func NewHub() *Hub {
	return &Hub{rooms: make(map[Topic]map[*peer]struct{}), peers: make(map[*peer]struct{}), users: make(map[contract.UserID]int)}
}

func (h *Hub) open(p *peer) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offline || len(h.peers) >= 20000 || h.users[p.user] >= 16 {
		return false
	}
	h.peers[p] = struct{}{}
	h.users[p.user]++
	return true
}

func (h *Hub) close(p *peer, topics map[Topic]struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for topic := range topics {
		h.removeLocked(p, topic)
	}
	delete(h.peers, p)
	h.users[p.user]--
	if h.users[p.user] == 0 {
		delete(h.users, p.user)
	}
}

func (h *Hub) add(p *peer, t Topic) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rooms[t] == nil {
		h.rooms[t] = make(map[*peer]struct{})
	}
	h.rooms[t][p] = struct{}{}
}
func (h *Hub) remove(p *peer, t Topic) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removeLocked(p, t)
}
func (h *Hub) removeLocked(p *peer, t Topic) {
	delete(h.rooms[t], p)
	if len(h.rooms[t]) == 0 {
		delete(h.rooms, t)
	}
}

func (h *Hub) Publish(topic string) {
	t, ok := ParseTopic(topic)
	if !ok || t.Kind == UserAuthz {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for p := range h.rooms[t] {
		select {
		case p.updates <- t:
		default:
			p.cancel()
		}
	}
}

// SetListening gates new peers and invalidates existing peers during a listener gap.
func (h *Hub) SetListening(ready bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.offline = !ready
	if h.offline {
		h.disconnectLocked()
	}
}

// DisconnectAll forces a refetch after an outbox listener interruption.
func (h *Hub) DisconnectAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.disconnectLocked()
}

func (h *Hub) disconnectLocked() {
	for p := range h.peers {
		p.cancel()
	}
}

func (h *Hub) PeerCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.peers)
}
