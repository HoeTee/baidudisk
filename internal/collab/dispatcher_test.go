package collab

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/jackc/pgx/v5"
)

type syncEditor struct {
	Editor
	calls []bool
}

func (e *syncEditor) File(_ context.Context, _ contract.Principal, file string, write, _ bool, run func(pgx.Tx, File) error) error {
	e.calls = append(e.calls, write)
	return run(nil, File{Name: "a.txt", Version: contract.Version{FileID: contract.FileID(file), ID: "v1"}})
}

type syncDocument struct{ Documents }

func (syncDocument) Get(context.Context, pgx.Tx, File, bool) (Document, error) {
	return Document{ID: "document-a", Snapshot: []byte{8}}, nil
}

type syncCodec struct{ Codec }

func (syncCodec) Diff(snapshot, _ []byte) ([]byte, error) { return snapshot, nil }

type syncWire struct {
	Wire
	reply  any
	notice string
	frame  []byte
}

func (w *syncWire) Reply(_ json.RawMessage, result any, _ *RPCError) error {
	w.reply = result
	return nil
}

func (w *syncWire) Notify(method string, _ any) error {
	w.notice = method
	return nil
}

func (w *syncWire) Binary(bytes []byte) error {
	w.frame = bytes
	return nil
}

func TestSyncCanReattachAfterUnsubscribe(t *testing.T) {
	ctx := context.Background()
	file := "10000000-0000-4000-8000-000000000001"
	editor, wire := &syncEditor{}, &syncWire{}
	service := New(editor, syncDocument{}, syncCodec{}, 1024)
	conn := service.Connect(contract.Principal{}, wire, func() {})
	defer conn.Close()
	// The SharedWorker can unsubscribe a transient mount, then send SYNC
	// from its replacement before sending another subscribe RPC.
	if err := conn.HandleBinary(ctx, encodeFrame(syncFrame, file, []byte{0})); err != nil || len(wire.frame) != wireHeader+1 {
		t.Fatalf("early SYNC did not return a document frame: %v", err)
	}
	if _, ok := service.rooms[file][conn]; !ok {
		t.Fatal("early SYNC did not rejoin the room")
	}
	if _, err := conn.HandleText(ctx, json.RawMessage("0"), "rt.unsubscribe", "collab:"+file, ""); err != nil {
		t.Fatal(err)
	}
	if err := conn.HandleBinary(ctx, encodeFrame(updateFrame, file, []byte{5})); err != nil || wire.notice != "rt.write_denied" {
		t.Fatalf("UPDATE after unsubscribe escaped the subscription gate: %v", err)
	}
	for _, write := range editor.calls {
		if write {
			t.Fatal("early frame entered the write transaction")
		}
	}
	handled, err := conn.HandleText(ctx, json.RawMessage("1"), "rt.subscribe", "collab:"+file, "")
	reply, ok := wire.reply.(map[string]bool)
	if err != nil || !handled || !ok || !reply["ok"] || !reply["can_write"] {
		t.Fatalf("subscribe did not acknowledge after early SYNC: %v, %v", wire.reply, err)
	}
}
