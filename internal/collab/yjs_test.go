package collab

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestConcurrentEditsAndReplay(t *testing.T) {
	codec := Yjs{}
	seed, err := codec.Seed("Start 🐝")
	if err != nil {
		t.Fatal(err)
	}
	insertion := func(text string) (*crdt.Doc, []byte) {
		t.Helper()
		doc, err := yjsDocument(seed)
		if err != nil {
			t.Fatal(err)
		}
		root := doc.GetText(rootText)
		vector := doc.StateVector()
		doc.Transact(func(tx *crdt.Transaction) { root.Insert(tx, 0, text, nil) })
		return doc, crdt.EncodeStateAsUpdateV1(doc, vector)
	}
	left, a := insertion("left ")
	_, b := insertion("right ")
	snapshot, _, err := codec.Apply(seed, a)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, text, err := codec.Apply(snapshot, b)
	if err != nil || !strings.Contains(text, "left ") || !strings.Contains(text, "right ") || !strings.HasSuffix(text, "Start 🐝") {
		t.Fatalf("merged text = %q, error = %v", text, err)
	}
	replay, afterReplay, err := codec.Apply(snapshot, a)
	if err != nil || afterReplay != text || !bytes.Equal(replay, snapshot) {
		t.Fatalf("replay changed state: %q, %v", afterReplay, err)
	}
	vector := crdt.EncodeStateVectorV1(left)
	delta, err := codec.Diff(snapshot, vector)
	if err != nil {
		t.Fatal(err)
	}
	if err := crdt.ApplyUpdateV1(left, delta, nil); err != nil || left.GetText(rootText).ToString() != text {
		t.Fatalf("peer did not converge: %v", err)
	}
	replacement, err := codec.Seed("content from an independent version")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := codec.Diff(replacement, vector); !errors.Is(err, ErrConflict) {
		t.Fatalf("reconnect after unrelated replacement: %v", err)
	}
}
