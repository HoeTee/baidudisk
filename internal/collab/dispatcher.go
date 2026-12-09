package collab

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/jackc/pgx/v5"
)

const (
	wireHeader       = 17
	updateFrame      = 1
	awarenessFrame   = 2
	syncFrame        = 3
	maxSubscriptions = 8
)

// Wire methods run only on the selected socket's dispatch goroutine.
type Wire interface {
	Reply(json.RawMessage, any, *RPCError) error
	Notify(string, any) error
	Binary([]byte) error
}

type RPCError struct {
	Code    int               `json:"code"`
	Message string            `json:"message"`
	Data    map[string]string `json:"data,omitempty"`
}

type Notice struct {
	file, epoch string
	payload     []byte
	kind        byte
	sender      contract.Principal
}

type subscription struct {
	epoch                     string
	synced, canWrite, changed bool
}

type Connection struct {
	service   *Service
	principal contract.Principal
	wire      Wire
	cancel    context.CancelFunc
	wake      chan Notice
	subs      map[string]subscription
}

func (s *Service) Connect(p contract.Principal, wire Wire, cancel context.CancelFunc) *Connection {
	return &Connection{service: s, principal: p, wire: wire, cancel: cancel, wake: make(chan Notice, 16), subs: make(map[string]subscription)}
}

func (c *Connection) Wake() <-chan Notice { return c.wake }

func (c *Connection) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	for file, sub := range c.subs {
		c.detach(file)
		c.finishDraft(ctx, file, sub)
	}
}

func (c *Connection) finishDraft(ctx context.Context, file string, sub subscription) {
	if !sub.changed {
		return
	}
	_, err := c.service.flush(ctx, c.principal, file, sub.epoch)
	if err != nil && !denied(err) && conflictReason(err) == "" {
		slog.Warn("collaboration close save failed", "file_id", file, "error", err)
	}
}

func (c *Connection) detach(file string) {
	delete(c.subs, file)
	s := c.service
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rooms[file], c)
	if len(s.rooms[file]) == 0 {
		delete(s.rooms, file)
	}
}

func (c *Connection) attach(file string, sub subscription) {
	c.subs[file] = sub
	s := c.service
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rooms[file] == nil {
		s.rooms[file] = make(map[*Connection]struct{})
	}
	s.rooms[file][c] = struct{}{}
}

func (c *Connection) broadcast(n Notice) {
	s := c.service
	s.mu.Lock()
	defer s.mu.Unlock()
	for peer := range s.rooms[n.file] {
		select {
		case peer.wake <- n:
		default:
			peer.cancel()
		}
	}
}

func (c *Connection) audited(file, reason string) {
	slog.Info("collaboration operation refused", "target", "audit", "event", "collab.operation_rejected",
		"reason", reason, "caller_id", c.principal.UserID, "file_id", file)
}

func (c *Connection) failure(id json.RawMessage, file string, code int, reason string) error {
	c.audited(file, reason)
	return c.wire.Reply(id, nil, &RPCError{Code: code, Message: reason, Data: map[string]string{"topic": "collab:" + file}})
}

func (c *Connection) writeDenied(file, reason string) error {
	c.audited(file, reason)
	return c.wire.Notify("rt.write_denied", map[string]any{"file_id": file, "code": -32007, "reason": reason})
}

func (c *Connection) evict(file, reason string) error {
	sub := c.subs[file]
	c.detach(file)
	c.audited(file, reason)
	if err := c.wire.Notify("rt.revoked", map[string]string{"topic": "collab:" + file, "reason": reason}); err != nil {
		return err
	}
	if sub.synced {
		// A remounted SharedWorker tab may have a file-frame handler
		// without an upstream topic entry. Apply the read-only gate
		// there as well, without relying on the topic eviction alone.
		return c.wire.Notify("rt.write_denied", map[string]any{"file_id": file, "code": -32007, "reason": reason})
	}
	return nil
}

func denied(err error) bool {
	return errors.Is(err, ErrMissing) || errors.Is(err, ErrDenied)
}

func conflictReason(err error) string {
	switch {
	case errors.Is(err, ErrConflict):
		return "external_write_conflict"
	case errors.Is(err, errExternalWrite):
		return "external_write"
	default:
		return ""
	}
}

func (c *Connection) canWrite(ctx context.Context, file string) (bool, error) {
	err := c.service.editor.File(ctx, c.principal, file, true, false, func(_ pgx.Tx, f File) error {
		if !editableText(f) {
			return ErrInvalid
		}
		return nil
	})
	if denied(err) {
		return false, nil
	}
	return err == nil, err
}

// HandleText claims only collaboration subscriptions and collaboration RPCs.
func (c *Connection) HandleText(ctx context.Context, id json.RawMessage, method, topic, file string) (bool, error) {
	switch method {
	case "rt.subscribe", "rt.unsubscribe":
		raw, ok := strings.CutPrefix(topic, "collab:")
		if !ok {
			return false, nil
		}
		file = raw
	case "rt.collab_capabilities", "rt.collab_flush":
	default:
		return false, nil
	}
	if !operations.ValidID(file) || file != strings.ToLower(file) {
		return true, c.failure(id, file, -32602, "invalid_params")
	}
	switch method {
	case "rt.subscribe":
		if _, ok := c.subs[file]; !ok && len(c.subs) >= maxSubscriptions {
			return true, c.failure(id, file, -32005, "topic_limit")
		}
		doc, err := c.service.open(ctx, c.principal, file)
		if denied(err) || errors.Is(err, ErrInvalid) {
			return true, c.failure(id, file, -32001, "no_read")
		}
		if err != nil {
			return true, err
		}
		canWrite, err := c.canWrite(ctx, file)
		if err != nil {
			return true, err
		}
		sub := c.subs[file]
		if sub.epoch != doc.ID {
			sub = subscription{epoch: doc.ID}
		}
		sub.canWrite = canWrite
		c.attach(file, sub)
		return true, c.wire.Reply(id, map[string]bool{"ok": true, "can_write": canWrite}, nil)
	case "rt.unsubscribe":
		sub := c.subs[file]
		c.detach(file)
		c.finishDraft(ctx, file, sub)
		return true, c.wire.Reply(id, map[string]bool{"ok": true}, nil)
	case "rt.collab_capabilities":
		canWrite, err := c.canWrite(ctx, file)
		if errors.Is(err, ErrInvalid) {
			err = nil
		}
		if err != nil {
			return true, err
		}
		return true, c.wire.Reply(id, map[string]bool{"can_write": canWrite}, nil)
	case "rt.collab_flush":
		sub, ok := c.subs[file]
		if !ok || !sub.synced {
			return true, c.failure(id, file, -32007, "no_edit")
		}
		flushed, err := c.service.flush(ctx, c.principal, file, sub.epoch)
		if reason := conflictReason(err); reason != "" {
			if err := c.evict(file, reason); err != nil {
				return true, err
			}
			return true, c.failure(id, file, -32603, reason)
		}
		if denied(err) {
			return true, c.failure(id, file, -32007, "no_edit")
		}
		if err != nil {
			return true, c.failure(id, file, -32603, "save_failed")
		}
		sub.changed = false
		c.subs[file] = sub
		return true, c.wire.Reply(id, map[string]bool{"flushed": flushed}, nil)
	}
	return false, nil
}

func encodeFrame(kind byte, id string, body []byte) []byte {
	raw := strings.ReplaceAll(id, "-", "")
	out := make([]byte, wireHeader+len(body))
	out[0] = kind
	_, _ = hex.Decode(out[1:wireHeader], []byte(raw))
	copy(out[wireHeader:], body)
	return out
}

func (c *Connection) HandleBinary(ctx context.Context, frame []byte) error {
	if len(frame) < wireHeader || len(frame)-wireHeader > c.service.maxPayload {
		return ErrInvalid
	}
	id := hex.EncodeToString(frame[1:wireHeader])
	file := id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
	sub, ok := c.subs[file]
	if !ok {
		switch frame[0] {
		case awarenessFrame:
			return nil
		case syncFrame:
			// SharedWorker can send SYNC after a mount followed by an
			// unsubscribe and remount. SYNC itself expresses interest
			// in the live document and goes through the same read gate.
			if len(c.subs) >= maxSubscriptions {
				return c.evict(file, "permission_lost")
			}
			doc, err := c.service.open(ctx, c.principal, file)
			if denied(err) || errors.Is(err, ErrInvalid) {
				return c.evict(file, "permission_lost")
			}
			if err != nil {
				return err
			}
			sub = subscription{epoch: doc.ID}
		case updateFrame:
			return c.writeDenied(file, "no_edit")
		default:
			return ErrInvalid
		}
	}
	payload := frame[wireHeader:]
	var err error
	switch frame[0] {
	case syncFrame:
		err = c.service.live(ctx, c.principal, file, sub.epoch, false, false, func(_ pgx.Tx, _ File, doc Document) error {
			diff, err := c.service.codec.Diff(doc.Snapshot, payload)
			if errors.Is(err, ErrConflict) {
				return err
			}
			if err != nil || len(diff) > c.service.maxPayload {
				return ErrInvalid
			}
			return c.wire.Binary(encodeFrame(syncFrame, file, diff))
		})
		if err == nil {
			sub.synced = true
			c.attach(file, sub)
		}
	case updateFrame:
		if !sub.synced {
			return c.writeDenied(file, "no_edit")
		}
		var changed bool
		changed, err = c.service.update(ctx, c.principal, file, sub.epoch, payload)
		if err == nil && changed {
			sub.canWrite, sub.changed = true, true
			c.subs[file] = sub
			c.broadcast(Notice{file: file, epoch: sub.epoch, kind: updateFrame, payload: append([]byte{}, payload...)})
		}
	case awarenessFrame:
		if len(payload) > 2048 {
			return ErrInvalid
		}
		err = c.service.live(ctx, c.principal, file, sub.epoch, false, false, func(_ pgx.Tx, _ File, _ Document) error { return nil })
		if err == nil {
			c.broadcast(Notice{file: file, epoch: sub.epoch, kind: awarenessFrame, payload: append([]byte{}, payload...), sender: c.principal})
		}
	default:
		return ErrInvalid
	}
	if reason := conflictReason(err); reason != "" {
		return c.evict(file, reason)
	}
	if denied(err) && frame[0] == updateFrame {
		return c.writeDenied(file, "no_edit")
	}
	if denied(err) {
		return c.evict(file, "permission_lost")
	}
	if errors.Is(err, ErrInvalid) && frame[0] == updateFrame {
		return c.writeDenied(file, "invalid_update")
	}
	return err
}

// Deliver reads committed document state under the recipient's current grant.
func (c *Connection) Deliver(ctx context.Context, n Notice) error {
	sub, ok := c.subs[n.file]
	if !ok || !sub.synced || sub.epoch != n.epoch {
		return nil
	}
	if n.kind == awarenessFrame {
		err := c.service.live(ctx, n.sender, n.file, n.epoch, false, false,
			func(_ pgx.Tx, _ File, _ Document) error { return nil })
		if err != nil {
			return nil
		}
	}
	err := c.service.live(ctx, c.principal, n.file, sub.epoch, false, false, func(_ pgx.Tx, _ File, _ Document) error {
		return c.wire.Binary(encodeFrame(n.kind, n.file, n.payload))
	})
	if denied(err) {
		return c.evict(n.file, "permission_lost")
	}
	if reason := conflictReason(err); reason != "" {
		return c.evict(n.file, reason)
	}
	return err
}

func (c *Connection) Refresh(ctx context.Context) error {
	for file, sub := range c.subs {
		err := c.service.live(ctx, c.principal, file, sub.epoch, false, false,
			func(_ pgx.Tx, _ File, _ Document) error { return nil })
		reason := conflictReason(err)
		switch {
		case reason != "":
			err = c.evict(file, reason)
		case denied(err):
			err = c.evict(file, "permission_lost")
		case err == nil && sub.canWrite:
			var canWrite bool
			canWrite, err = c.canWrite(ctx, file)
			if err == nil && !canWrite {
				sub.canWrite, sub.changed = false, false
				c.subs[file] = sub
				err = c.writeDenied(file, "no_edit")
			}
			if err == nil && sub.changed {
				_, saveErr := c.service.flush(ctx, c.principal, file, sub.epoch)
				saveConflict := conflictReason(saveErr)
				switch {
				case saveErr == nil:
					sub.changed = false
					c.subs[file] = sub
				case saveConflict != "":
					err = c.evict(file, saveConflict)
				case denied(saveErr):
					err = c.writeDenied(file, "no_edit")
				default:
					slog.Warn("collaboration autosave failed", "file_id", file, "error", saveErr)
				}
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}
