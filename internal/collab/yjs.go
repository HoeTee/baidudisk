package collab

import "github.com/reearth/ygo/crdt"

const rootText = "content"

// Yjs uses the same V1 update encoding as the pinned browser.
type Yjs struct{}

func (Yjs) Seed(text string) ([]byte, error) {
	doc := crdt.New()
	content := doc.GetText(rootText)
	doc.Transact(func(tx *crdt.Transaction) { content.Insert(tx, 0, text, nil) })
	return crdt.EncodeStateAsUpdateV1(doc, nil), nil
}

func (Yjs) Apply(snapshot, update []byte) ([]byte, string, error) {
	doc, err := yjsDocument(snapshot)
	if err != nil {
		return nil, "", err
	}
	if len(update) != 0 {
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return nil, "", err
		}
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil), doc.GetText(rootText).ToString(), nil
}

func (Yjs) Diff(snapshot, vector []byte) ([]byte, error) {
	doc, err := yjsDocument(snapshot)
	if err != nil {
		return nil, err
	}
	sv, err := crdt.DecodeStateVectorV1(vector)
	if err != nil {
		return nil, err
	}
	current := doc.StateVector()
	for client, clock := range sv {
		if current[client] < clock {
			return nil, ErrConflict
		}
	}
	return crdt.EncodeStateAsUpdateV1(doc, sv), nil
}

func yjsDocument(snapshot []byte) (*crdt.Doc, error) {
	doc := crdt.New(crdt.WithMaxPendingItems(256))
	doc.GetText(rootText)
	if err := crdt.ApplyUpdateV1(doc, snapshot, nil); err != nil {
		return nil, err
	}
	return doc, nil
}
