package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/collab"
	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

const ticketPrefix = "oxi.ticket."

type Authenticate func(*http.Request, bool) (contract.Principal, error)

type Service struct {
	Backend      Backend
	Hub          *Hub
	Authenticate Authenticate
	// Origin must use the same configured-origin trust model as browser CSRF.
	Origin func(*http.Request) bool
	// Collab, when set, adds scoped collaborative-editing frames to this socket.
	// It never widens the socket's authentication or existing topic gateway.
	Collab *collab.Service
	// Guard wraps the ticket mint only. The one-use ticket is redeemed at the
	// upgrade with the existing cookie, origin and scope checks.
	Guard func(http.Handler) http.Handler
}

func (s Service) Register(mux *http.ServeMux) {
	var ticket http.Handler = http.HandlerFunc(s.issue)
	if s.Guard != nil {
		ticket = s.Guard(ticket)
	}
	mux.Handle("POST /api/rt/ticket", ticket)
	mux.HandleFunc("GET /api/rt/ws", s.upgrade)
}

func (s Service) issue(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	p, err := s.Authenticate(r.WithContext(ctx), true)
	var ticket string
	if err == nil {
		ticket, err = s.Backend.Issue(ctx, p)
	}
	if err != nil {
		reject(w, r, p, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Ticket      string `json:"ticket"`
		Expires     int    `json:"expires_in_seconds"`
		Subprotocol string `json:"subprotocol"`
	}{ticket, int(TicketTTL.Seconds()), ticketPrefix + ticket})
}

var errOrigin = errors.New("realtime origin denied")
var errHandshake = errors.New("invalid websocket handshake")
var errBusy = errors.New("websocket capacity reached")

func (s Service) upgrade(w http.ResponseWriter, r *http.Request) {
	if s.Origin == nil || len(r.Header.Values("Origin")) != 1 || !s.Origin(r) {
		reject(w, r, contract.Principal{}, errOrigin)
		return
	}
	protocol, ticket, err := handshake(r)
	if err != nil {
		reject(w, r, contract.Principal{}, err)
		return
	}

	authCtx, authCancel := context.WithTimeout(r.Context(), 5*time.Second)
	p, err := s.Authenticate(r.WithContext(authCtx), false)
	if err == nil {
		err = s.Backend.Redeem(authCtx, p, ticket)
	}
	authCancel()
	if err != nil {
		reject(w, r, p, err)
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	peer := &peer{user: p.UserID, updates: make(chan Topic, queueSize), cancel: cancel}
	if !s.Hub.open(peer) {
		reject(w, r, p, errBusy)
		return
	}
	topics := make(map[Topic]struct{})
	defer s.Hub.close(peer, topics)

	sock, err := acceptSocket(w, r, protocol)
	if err != nil {
		return
	}
	defer sock.Close()
	s.serve(ctx, sock, p, peer, topics)
}

func handshake(r *http.Request) (protocol, ticket string, err error) {
	if r.Method != http.MethodGet || r.ProtoMajor != 1 || r.ProtoMinor < 1 || !headerToken(r, "Connection", "upgrade") ||
		!headerToken(r, "Upgrade", "websocket") || r.Header.Get("Sec-WebSocket-Version") != "13" ||
		!validSocketKey(r) || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return "", "", errHandshake
	}
	values := r.Header.Values("Sec-WebSocket-Protocol")
	if len(values) != 1 {
		return "", "", ErrTicket
	}
	protocol = strings.TrimSpace(values[0])
	ticket, ok := strings.CutPrefix(protocol, ticketPrefix)
	if !ok || !operations.ValidID(ticket) {
		return "", "", ErrTicket
	}
	return protocol, ticket, nil
}

func reject(w http.ResponseWriter, r *http.Request, p contract.Principal, err error) {
	status, key := 503, "unavailable"
	switch {
	case errors.Is(err, ErrTicketLimit):
		status, key = 429, "ticket_limit"
	case errors.Is(err, ErrTicket):
		status, key = 401, "invalid_ticket"
	case errors.Is(err, ErrSession), errors.Is(err, upload.ErrUnauthenticated):
		status, key = 401, "unauthenticated"
	case errors.Is(err, upload.ErrPasswordPending), errors.Is(err, identity.ErrPasswordPending):
		status, key = 403, "password_change_required"
	case errors.Is(err, errOrigin), errors.Is(err, upload.ErrForbidden):
		status, key = 403, "forbidden"
	case errors.Is(err, errHandshake):
		status, key = 400, "invalid_handshake"
	case errors.Is(err, errBusy):
		status, key = 503, "socket_limit"
	}
	if status != 503 || key == "socket_limit" {
		audit(p, key, "")
	} else {
		slog.Error("realtime request failed", "route", r.Pattern, "error", err)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error_type": key, "message": http.StatusText(status)})
}

func audit(p contract.Principal, reason, topic string) {
	slog.Info("realtime request rejected", "target", "audit", "event", "realtime.access_rejected", "reason", reason,
		"caller_id", p.UserID, "session_id", p.SessionID, "topic", topic)
}
