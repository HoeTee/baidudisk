package realtime

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/collab"
	"github.com/AtalayaLabs/OxiCloud/internal/contract"
)

type request struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		Topic string `json:"topic"`
		File  string `json:"file_id"`
	} `json:"params"`
}

// collabWire adapts the socket's serialized dispatch loop to collab's Wire
// contract. Every write happens on the same goroutine that owns the socket.
type collabWire struct{ sock *socket }

func (w collabWire) Reply(id json.RawMessage, result any, failure *collab.RPCError) error {
	return w.sock.json(struct {
		Version string           `json:"jsonrpc"`
		ID      json.RawMessage  `json:"id"`
		Result  any              `json:"result,omitempty"`
		Error   *collab.RPCError `json:"error,omitempty"`
	}{"2.0", id, result, failure})
}

func (w collabWire) Notify(method string, payload any) error { return w.sock.notify(method, payload) }

func (w collabWire) Binary(body []byte) error { return w.sock.writeFrame(binaryFrame, body) }

type rpcError struct {
	Code    int               `json:"code"`
	Message string            `json:"message"`
	Data    map[string]string `json:"data,omitempty"`
}

func (s *socket) reply(id json.RawMessage, result map[string]bool, failure *rpcError) error {
	return s.json(struct {
		Version string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  map[string]bool `json:"result,omitempty"`
		Error   *rpcError       `json:"error,omitempty"`
	}{"2.0", id, result, failure})
}

func (s *socket) notify(method string, params any) error {
	return s.json(struct {
		Version string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{"2.0", method, params})
}

func (s *socket) json(value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.writeFrame(textFrame, body)
}

func (s *socket) finish(code uint16) {
	var body [2]byte
	binary.BigEndian.PutUint16(body[:], code)
	_ = s.writeFrame(closeFrame, body[:])
}

func (s Service) serve(ctx context.Context, sock *socket, p contract.Principal, peer *peer, topics map[Topic]struct{}) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var edit *collab.Connection
	var editWake <-chan collab.Notice
	if s.Collab != nil {
		edit = s.Collab.Connect(p, collabWire{sock}, cancel)
		defer edit.Close()
		editWake = edit.Wake()
	}
	frames := make(chan frame)
	readDone := make(chan error, 1)
	go func() {
		readDone <- sock.readFrames(func(f frame) bool {
			select {
			case frames <- f:
				return true
			case <-ctx.Done():
				return false
			}
		})
	}()

	check := func(ts []Topic, send func([]bool) error) error {
		liveCtx, liveCancel := context.WithTimeout(ctx, 2*time.Second)
		defer liveCancel()
		return s.Backend.Check(liveCtx, p, ts, send)
	}
	private := Topic{Notifications, string(p.UserID)}
	authz := Topic{UserAuthz, string(p.UserID)}
	attach := func(topic Topic) {
		topics[topic] = struct{}{}
		s.Hub.add(peer, topic)
	}
	remove := func(topic Topic) {
		delete(topics, topic)
		s.Hub.remove(peer, topic)
	}
	if err := check([]Topic{private, authz}, func(allowed []bool) error {
		if allowed[0] {
			attach(private)
		}
		if allowed[1] {
			attach(authz)
		}
		return nil
	}); err != nil {
		sock.finish(1008)
		return
	}

	checks := time.NewTicker(5 * time.Second)
	defer checks.Stop()
	heartbeats := time.NewTicker(25 * time.Second)
	defer heartbeats.Stop()
	revoke := func(topic Topic) error {
		remove(topic)
		audit(p, "permission_lost", topic.String())
		return sock.notify("rt.revoked", map[string]string{"topic": topic.String(), "reason": "permission_lost"})
	}
	refresh := func(hint *Topic) error {
		current := make([]Topic, 0, len(topics))
		for t := range topics {
			if hint == nil || *hint == t {
				current = append(current, t)
			}
		}
		return check(current, func(allowed []bool) error {
			for i, t := range current {
				if !allowed[i] {
					if err := revoke(t); err != nil {
						return err
					}
					continue
				}
				if hint != nil && *hint == t {
					event := "folder_invalidated"
					switch t.Kind {
					case Notifications:
						event = "notification_received"
					case ServerStatus:
						event = "server_status_changed"
					case Job:
						event = "job_run_progress"
					}
					if err := sock.notify("rt.event", struct {
						Topic string   `json:"topic"`
						Event string   `json:"event"`
						Data  struct{} `json:"data"`
					}{Topic: t.String(), Event: event}); err != nil {
						return err
					}
				}
			}
			return nil
		})
	}

	for {
		var err error
		select {
		case <-ctx.Done():
			sock.finish(1012)
			return
		case err = <-readDone:
			switch {
			case errors.Is(err, errTooLarge):
				sock.finish(1009)
			case errors.Is(err, errProtocol):
				sock.finish(1002)
			}
			return
		case t := <-peer.updates:
			if _, ok := topics[t]; ok {
				err = refresh(&t)
			}
		case n := <-editWake:
			live, done := context.WithTimeout(ctx, 8*time.Second)
			err = edit.Deliver(live, n)
			done()
		case <-checks.C:
			err = refresh(nil)
			if err == nil && edit != nil {
				live, done := context.WithTimeout(ctx, 8*time.Second)
				err = edit.Refresh(live)
				done()
			}
		case <-heartbeats.C:
			err = sock.writeFrame(pingFrame, nil)
		case f := <-frames:
			switch f.opcode {
			case closeFrame:
				_ = sock.writeFrame(closeFrame, f.body)
				return
			case pingFrame:
				err = sock.writeFrame(pongFrame, f.body)
			case binaryFrame:
				if edit != nil {
					live, done := context.WithTimeout(ctx, 8*time.Second)
					err = edit.HandleBinary(live, f.body)
					done()
					if errors.Is(err, collab.ErrInvalid) {
						sock.finish(1003)
						return
					}
					break
				}
				audit(p, "binary_frame_unavailable", "")
				sock.finish(1003)
				return
			case textFrame:
				var req request
				if json.Unmarshal(f.body, &req) != nil || req.Version != "2.0" || !validID(req.ID) {
					err = sock.reply(nil, nil, &rpcError{Code: -32600, Message: "invalid_request"})
					break
				}
				if edit != nil {
					live, done := context.WithTimeout(ctx, 8*time.Second)
					handled, editErr := edit.HandleText(live, req.ID, req.Method, req.Params.Topic, req.Params.File)
					done()
					if handled {
						err = editErr
						break
					}
				}
				topic, ok := ParseTopic(req.Params.Topic)
				requested := []Topic{}
				if ok {
					requested = append(requested, topic)
				}
				err = check(requested, func(allowed []bool) error {
					failure := func(code int, reason string) error {
						raw := topic.String()
						if !ok {
							raw = ""
						}
						audit(p, reason, raw)
						return sock.reply(req.ID, nil, &rpcError{code, reason, map[string]string{"topic": raw}})
					}
					switch req.Method {
					case "rt.ping":
						return sock.reply(req.ID, map[string]bool{"pong": true}, nil)
					case "rt.subscribe":
						if !ok {
							return failure(-32602, "unknown_topic")
						}
						if !allowed[0] {
							return failure(-32001, "no_read")
						}
						if _, exists := topics[topic]; !exists && len(topics) >= maxTopics {
							return failure(-32002, "topic_limit")
						}
						attach(topic)
					case "rt.unsubscribe":
						if !ok {
							return failure(-32602, "unknown_topic")
						}
						remove(topic)
					default:
						return failure(-32601, "method_unavailable")
					}
					return sock.reply(req.ID, map[string]bool{"ok": true}, nil)
				})
			}
		}
		if err != nil {
			if errors.Is(err, ErrSession) {
				audit(p, "session_not_live", "")
				sock.finish(1008)
			} else {
				sock.finish(1011)
			}
			return
		}
	}
}

func validID(id json.RawMessage) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	switch id[0] {
	case '"', 'n':
		return true
	default:
		var v int64
		return json.Unmarshal(id, &v) == nil
	}
}
