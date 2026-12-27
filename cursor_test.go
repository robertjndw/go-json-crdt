package crdt

import (
	"encoding/json"
	"errors"
	"math/rand"
	"slices"
	"testing"
)

func resolve(t *testing.T, doc *Document, a Anchor) int {
	t.Helper()
	offset, ok := ResolveAnchor(doc.Model().Index.Get(a.NodeID), a)
	if !ok {
		t.Fatalf("anchor %v not found", a)
	}
	return offset
}

func TestAnchorFollowsRemoteEdits(t *testing.T) {
	for name, tc := range map[string]struct {
		offset int
		bias   AnchorBias
		edit   func(d *Document, id ID) (*Patch, error)
		want   int
	}{
		"insert before":          {3, BiasLeft, func(d *Document, id ID) (*Patch, error) { return d.StrInsertAt(id, 1, "ü😀") }, 6},
		"insert after":           {3, BiasLeft, func(d *Document, id ID) (*Patch, error) { return d.StrInsertAt(id, 4, "xx") }, 3},
		"insert at, left":        {3, BiasLeft, func(d *Document, id ID) (*Patch, error) { return d.StrInsertAt(id, 3, "xx") }, 3},
		"insert at, right":       {3, BiasRight, func(d *Document, id ID) (*Patch, error) { return d.StrInsertAt(id, 3, "xx") }, 5},
		"delete anchored, left":  {3, BiasLeft, func(d *Document, id ID) (*Patch, error) { return d.StrDeleteRange(id, 2, 1) }, 2},
		"delete anchored, right": {3, BiasRight, func(d *Document, id ID) (*Patch, error) { return d.StrDeleteRange(id, 3, 1) }, 3},
		"delete around":          {3, BiasLeft, func(d *Document, id ID) (*Patch, error) { return d.StrDeleteRange(id, 1, 4) }, 1},
		"delete everything":      {3, BiasRight, func(d *Document, id ID) (*Patch, error) { return d.StrDeleteRange(id, 0, 6) }, 0},
		"start stays":            {0, BiasLeft, func(d *Document, id ID) (*Patch, error) { return d.StrInsertAt(id, 0, "xx") }, 0},
		"first char moves":       {0, BiasRight, func(d *Document, id ID) (*Patch, error) { return d.StrInsertAt(id, 0, "xx") }, 2},
		"end grows":              {6, BiasRight, func(d *Document, id ID) (*Patch, error) { return d.StrInsertAt(id, 6, "xx") }, 8},
		"last char stays":        {6, BiasLeft, func(d *Document, id ID) (*Patch, error) { return d.StrInsertAt(id, 6, "xx") }, 6},
	} {
		doc := NewDocument(MinSessionID)
		strID, _, _ := doc.SetRootStr()
		mustPatch(doc.StrInsertAt(strID, 0, "abcdef"))
		peer := doc.Fork(MinSessionID + 1)
		a, err := AnchorAt(doc.Model().Index.Get(strID), tc.offset, tc.bias)
		if err != nil {
			t.Fatal(err)
		}
		doc.ApplyPatch(mustPatch(tc.edit(peer, strID)))
		if got := resolve(t, doc, a); got != tc.want {
			t.Errorf("%s: got %d, want %d (%q)", name, got, tc.want, doc.View())
		}
	}
}

// Every anchor of a replica must keep separating the same characters, in the
// same way on all replicas, however the text is edited.
func TestAnchorsRandomized(t *testing.T) {
	for seed := int64(0); seed < 150; seed++ {
		rng := rand.New(rand.NewSource(seed))
		doc := NewDocument(MinSessionID)
		strID, _, _ := doc.SetRootStr()
		mustPatch(doc.StrInsertAt(strID, 0, "Grüße 😀 an alle"))
		peer := doc.Fork(MinSessionID + 1)
		str := func(d *Document) *StrNode { return d.Model().Index.Get(strID).(*StrNode) }

		type tracked struct {
			Anchor
			left, right []ID // live elements on either side when created
		}
		var anchors []tracked
		for step := 0; step < 40; step++ {
			live := liveIDs(str(doc))
			offset := rng.Intn(len(live) + 1)
			if a, err := AnchorAt(str(doc), offset, AnchorBias(rng.Intn(2))); err == nil {
				if got := resolve(t, doc, a); got != offset {
					t.Fatalf("seed %d: round trip %d -> %d", seed, offset, got)
				}
				anchors = append(anchors, tracked{a, live[:offset], live[offset:]})
			} else if !errors.Is(err, ErrSurrogateBoundary) {
				t.Fatal(err)
			}

			// Concurrent edits on both sides.
			var patches [2]*Patch
			for i, d := range []*Document{doc, peer} {
				at := rng.Intn(str(d).Len() + 1)
				n := rng.Intn(min(4, str(d).Len()-at) + 1)
				patches[i], _ = d.StrReplaceRange(strID, at, n, []string{"", "x", "ö😀"}[rng.Intn(3)])
			}
			for i, d := range []*Document{peer, doc} {
				if patches[i] != nil {
					d.ApplyPatch(patches[i])
				}
			}

			now := liveIDs(str(doc))
			for _, a := range anchors {
				at := resolve(t, doc, a.Anchor)
				if other := resolve(t, peer, a.Anchor); other != at {
					t.Fatalf("seed %d: replicas disagree: %d vs %d", seed, at, other)
				}
				for i, id := range now {
					if i < at && slices.Contains(a.right, id) || i >= at && slices.Contains(a.left, id) {
						t.Fatalf("seed %d: %v crossed anchor %v", seed, id, a.Anchor)
					}
				}
				// The neighbor it sticks to is still its neighbor.
				if i := slices.Index(now, a.ElemID); i >= 0 && at != i+1-int(a.Bias) {
					t.Fatalf("seed %d: anchor %v at %d, element at %d", seed, a.Anchor, at, i)
				}
			}
		}
	}
}

func liveIDs(n *StrNode) []ID {
	var ids []ID
	for _, c := range n.Chunks {
		for i := 0; !c.IsDeleted && i < c.Span; i++ {
			ids = append(ids, c.ID.Tick(uint64(i)))
		}
	}
	return ids
}

func TestAnchorErrors(t *testing.T) {
	doc := NewDocument(MinSessionID)
	objID, _, _ := doc.SetRootObj()
	strID, _, _ := doc.CreateStr()
	mustPatch(doc.StrInsertAt(strID, 0, "a😀"))
	str := doc.Model().Index.Get(strID)

	for name, tc := range map[string]struct {
		node   Node
		offset int
		want   error
	}{
		"inside emoji": {str, 2, ErrSurrogateBoundary},
		"past the end": {str, 4, ErrOffsetOutOfRange},
		"negative":     {str, -1, ErrOffsetOutOfRange},
		"wrong type":   {doc.Model().Index.Get(objID), 0, ErrWrongNodeType},
		"nil":          {nil, 0, ErrWrongNodeType},
	} {
		for _, bias := range []AnchorBias{BiasLeft, BiasRight} {
			if _, err := AnchorAt(tc.node, tc.offset, bias); !errors.Is(err, tc.want) {
				t.Errorf("%s: got %v", name, err)
			}
		}
	}
	unknown := Anchor{NodeID: strID, ElemID: NewID(MinSessionID+5, 99)}
	if _, ok := ResolveAnchor(str, unknown); ok {
		t.Error("an element that has not arrived cannot be resolved")
	}
	if _, ok := ResolveAnchor(str, Anchor{NodeID: objID, ElemID: objID}); ok {
		t.Error("anchor of another node")
	}
}

func TestSelection(t *testing.T) {
	doc := NewDocument(MinSessionID)
	strID, _, _ := doc.SetRootStr()
	mustPatch(doc.StrInsertAt(strID, 0, "one two three"))
	str := doc.Model().Index.Get(strID)

	forward, err := SelectionAt(str, 4, 7)
	if err != nil {
		t.Fatal(err)
	}
	backward, _ := SelectionAt(str, 7, 4)
	caret, _ := SelectionAt(str, 5, 5)

	mustPatch(doc.StrInsertAt(strID, 7, ">"))
	mustPatch(doc.StrInsertAt(strID, 4, "<<"))
	check := func(name string, s Selection, anchor, head int) {
		t.Helper()
		if a, h, ok := ResolveSelection(str, s); !ok || a != anchor || h != head {
			t.Errorf("%s: got %d-%d %v, want %d-%d", name, a, h, ok, anchor, head)
		}
	}
	check("forward", forward, 6, 9)
	check("backward", backward, 9, 6)
	check("caret", caret, 7, 7)

	for _, s := range []Selection{forward, backward, caret} {
		raw, _ := s.MarshalBinary()
		var fromBinary, fromJSON Selection
		if err := fromBinary.UnmarshalBinary(raw); err != nil || fromBinary != s {
			t.Errorf("binary: got %v, %v", fromBinary, err)
		}
		for i := range raw {
			if err := new(Selection).UnmarshalBinary(raw[:i]); err == nil {
				t.Errorf("truncated to %d bytes: no error", i)
			}
		}
		text, _ := json.Marshal(s)
		if err := json.Unmarshal(text, &fromJSON); err != nil || fromJSON != s {
			t.Errorf("json: got %v, %v from %s", fromJSON, err, text)
		}
	}

	mustPatch(doc.StrDeleteRange(strID, 3, 8))
	check("deleted", forward, 3, 3)
}

func TestAnchorInArray(t *testing.T) {
	doc := NewDocument(MinSessionID)
	arrID, _, _ := doc.SetRootArr()
	insert := func(i int, v any) {
		mustPatch(doc.Transaction(func(tx *Tx) error { return tx.ArrInsertAt(arrID, i, []ID{tx.Con(v)}) }))
	}
	insert(0, "a")
	insert(1, "b")
	a, err := AnchorAt(doc.Model().Index.Get(arrID), 1, BiasRight)
	if err != nil {
		t.Fatal(err)
	}
	insert(0, "x")
	if got := resolve(t, doc, a); got != 2 {
		t.Errorf("got %d", got)
	}
}
