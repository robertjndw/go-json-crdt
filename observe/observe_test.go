package observe

import (
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	crdt "github.com/robertjndw/go-json-crdt"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func pathStrings(paths []Path) []string {
	out := []string{}
	for _, p := range paths {
		out = append(out, p.String())
	}
	slices.Sort(out)
	return out
}

// replay applies an event to a plain JSON value, like a UI would.
func replay(v any, path Path, e Event) any {
	if len(path) > 0 {
		seg := path[0]
		if obj, ok := v.(map[string]any); ok {
			child, exists := obj[seg.Key]
			if !exists {
				child = crdt.Undefined{}
			}
			if child = replay(child, path[1:], e); crdt.IsUndefined(child) {
				delete(obj, seg.Key)
			} else {
				obj[seg.Key] = child
			}
			return obj
		}
		list := v.([]any)
		for len(list) <= seg.Index {
			list = append(list, nil)
		}
		list[seg.Index] = replay(list[seg.Index], path[1:], e)
		return list
	}
	switch e.Kind {
	case TextSplice:
		units := utf16.Encode([]rune(v.(string)))
		return string(utf16.Decode(slices.Replace(units, e.Offset, e.Offset+e.DeleteLen, utf16.Encode([]rune(e.Text))...)))
	case BinSplice:
		return slices.Replace(v.([]byte), e.Offset, e.Offset+e.DeleteLen, e.Bytes...)
	case ArrSplice:
		return slices.Replace(v.([]any), e.Offset, e.Offset+e.DeleteLen, e.Items...)
	default:
		return e.New
	}
}

// walk lists all paths of all nodes top-down, as a reference for PathIndex.
func walk(m *crdt.Model, id crdt.ID, path Path, out map[crdt.ID][]string) {
	out[id] = append(out[id], path.String())
	node := m.Index.Get(id)
	if id.IsZero() {
		node = m.Root
	}
	switch n := node.(type) {
	case *crdt.ValNode:
		if !n.Value.IsZero() {
			walk(m, n.Value, path, out)
		}
	case *crdt.ObjNode:
		for k, child := range n.Map {
			walk(m, child, path.with(Key(k)), out)
		}
	case *crdt.VecNode:
		for i, child := range n.Map {
			walk(m, child, path.with(Index(i)), out)
		}
	case *crdt.ArrNode:
		i := 0
		for _, c := range n.Chunks {
			for _, child := range c.Data {
				walk(m, child, path.with(Index(i)), out)
				i++
			}
		}
	}
}

// randomPatch edits a random node of doc, or links new and existing nodes.
func randomPatch(rng *rand.Rand, doc *crdt.Document) *crdt.Patch {
	m := doc.Model()
	var ids []crdt.ID
	for id := range m.Index.Nodes() {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, crdt.ID.Compare)
	pick := func() crdt.ID {
		if len(ids) == 0 {
			return crdt.ZeroID
		}
		return ids[rng.Intn(len(ids))]
	}
	return must(doc.Transaction(func(tx *crdt.Tx) error {
		value := func() crdt.ID {
			switch rng.Intn(9) {
			case 0:
				return tx.JSON(map[string]any{"a": 1, "b": []any{"x", map[string]any{"c": true}}})
			case 1, 2:
				id := tx.Str()
				tx.InsStr(id, id, "aß😀c")
				return id
			case 3:
				id := tx.Val()
				tx.SetVal(id, tx.Con("in val"))
				return id
			case 4:
				id := tx.Vec()
				tx.SetVec(id, []crdt.VecEntry{{Index: 1, Value: tx.Con("v")}})
				return id
			case 5:
				id := tx.Bin()
				tx.InsBin(id, id, []byte{1, 2, 3})
				return id
			case 6:
				return pick()
			case 7:
				return tx.Con(crdt.Undefined{})
			default:
				return tx.Con(rng.Intn(100))
			}
		}
		for n := 1 + rng.Intn(4); n > 0; n-- {
			id := pick()
			switch node := m.Index.Get(id).(type) {
			case nil:
				tx.Root(map[string]any{"a": []any{}, "b": 1})
			case *crdt.ConNode:
				if rng.Intn(40) == 0 {
					tx.SetVal(crdt.ZeroID, value())
				}
			case *crdt.ValNode:
				tx.SetVal(id, value())
			case *crdt.ObjNode:
				tx.SetObj(id, []crdt.ObjEntry{{Key: string(rune('a' + rng.Intn(4))), Value: value()}})
			case *crdt.VecNode:
				tx.SetVec(id, []crdt.VecEntry{{Index: rng.Intn(3), Value: value()}})
			case *crdt.StrNode:
				// Offsets relate to the state before the transaction; collisions with
				// surrogate pairs and with earlier edits are simply skipped.
				at := rng.Intn(node.Len() + 1)
				_ = tx.StrReplaceRange(id, at, rng.Intn(min(4, node.Len()-at)+1), []string{"", "xy", "ü😀"}[rng.Intn(3)])
				if rng.Intn(10) == 0 && len(node.Chunks) > 0 { // cut a pair in half on purpose
					c := node.Chunks[rng.Intn(len(node.Chunks))]
					tx.InsStr(id, c.ID.Tick(uint64(rng.Intn(c.Span))), "|")
				}
			case *crdt.BinNode:
				_ = tx.BinInsertAt(id, 0, []byte{9})
				_ = tx.BinDeleteRange(id, 1, rng.Intn(2))
			case *crdt.ArrNode:
				switch size := len(node.View(m.Index).([]any)); {
				case size > 0 && rng.Intn(3) == 0:
					_ = tx.ArrDeleteRange(id, rng.Intn(size), 1)
				case size > 0 && rng.Intn(3) == 0:
					for _, c := range node.Chunks {
						if !c.IsDeleted {
							tx.UpdArr(id, c.ID.Tick(uint64(rng.Intn(c.Span))), value())
							break
						}
					}
				default:
					_ = tx.ArrInsertAt(id, rng.Intn(size+1), []crdt.ID{value(), value()})
				}
			}
		}
		return nil
	}))
}

func TestRandomEdits(t *testing.T) {
	counts := map[EventKind]int{}
	entangled := 0
seeds:
	for seed := int64(0); seed < 400; seed++ {
		rng := rand.New(rand.NewSource(seed))
		server := crdt.NewModel(crdt.MinSessionID)
		index := NewPathIndex(server)
		peers := []*crdt.Document{crdt.NewDocument(crdt.MinSessionID + 1), crdt.NewDocument(crdt.MinSessionID + 2)}

		for round := 0; round < 12; round++ {
			// The peers edit concurrently, so the patches meet a changed document.
			var patches []*crdt.Patch
			for _, i := range []int{0, 0, 1, 1} {
				if p := randomPatch(rng, peers[i]); p != nil {
					patches = append(patches, p)
				}
			}
			for _, p := range patches {
				shadow := server.View()
				affected, err := index.InspectPatch(p)
				if errors.Is(err, ErrTooComplex) {
					entangled++
					continue seeds
				}
				must(affected, err)
				events := must(index.Apply(p))
				for _, e := range events {
					counts[e.Kind]++
					if !slices.ContainsFunc(affected, e.Path.HasPrefix) {
						t.Fatalf("seed %d: change at %v was not announced: %v", seed, e.Path, affected)
					}
					shadow = replay(shadow, e.Path, e)
				}
				if want := server.View(); !sameJSON(shadow, want) {
					t.Fatalf("seed %d: events lead to\n%v, want\n%v\nevents %+v", seed, shadow, want, events)
				}
			}
			for _, p := range patches {
				peers[0].ApplyPatch(p)
				peers[1].ApplyPatch(p)
			}

			want := map[crdt.ID][]string{}
			walk(server, crdt.ZeroID, Path{}, want)
			rebuilt := NewPathIndex(server)
			for id := range server.Index.Nodes() {
				slices.Sort(want[id])
				for name, x := range map[string]*PathIndex{"incremental": index, "rebuilt": rebuilt} {
					if got := pathStrings(must(x.Paths(id))); !slices.Equal(got, want[id]) {
						t.Fatalf("seed %d: %s paths of %v: got %v, want %v", seed, name, id, got, want[id])
					}
				}
			}
		}
	}
	if entangled > 40 {
		t.Errorf("%d runs were cut short by ErrTooComplex", entangled)
	}
	for kind := Set; kind <= ArrSplice; kind++ {
		if counts[kind] < 100 {
			t.Errorf("only %d events of kind %d; the test lost its bite", counts[kind], kind)
		}
	}
}

// sameJSON ignores the difference between nil and empty byte slices.
func sameJSON(a, b any) bool {
	return fmt.Sprintf("%#v", normalize(a)) == fmt.Sprintf("%#v", normalize(b))
}

func normalize(v any) any {
	switch v := v.(type) {
	case []byte:
		return string(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = normalize(v[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k := range v {
			out[k] = normalize(v[k])
		}
		return out
	}
	return v
}

// caseDocument resembles a medical case: nested objects with text fields.
func caseDocument() (doc *crdt.Document, id func(path ...string) crdt.ID) {
	doc = crdt.NewDocument(crdt.MinSessionID)
	must(doc.Transaction(func(tx *crdt.Tx) error {
		tx.SetVal(crdt.ZeroID, tx.JSONWithOptions(map[string]any{
			"diagnosis": "flu",
			"anamnesis": map[string]any{"q1": map[string]any{"text": "since when?"}, "q2": map[string]any{"text": "fever?"}},
			"items":     []any{map[string]any{"n": 1.0}, map[string]any{"n": 2.0}},
		}, crdt.JSONOptions{Kind: func(path []any, v any) crdt.NodeKind { return crdt.KindStr }}))
		return nil
	}))
	return doc, func(path ...string) crdt.ID {
		id := doc.Model().Root.Value
		for _, key := range path {
			id = doc.Model().Index.Get(id).(*crdt.ObjNode).Map[key]
		}
		return id
	}
}

func inspect(t *testing.T, doc, author *crdt.Document, fn func(tx *crdt.Tx) error) []string {
	t.Helper()
	p := must(author.BuildPatch(fn))
	return pathStrings(must(NewPathIndex(doc.Model()).InspectPatch(p)))
}

func TestInspectPatch(t *testing.T) {
	doc, id := caseDocument()
	peer := doc.Fork(crdt.MinSessionID + 1)

	for name, tc := range map[string]struct {
		edit func(tx *crdt.Tx) error
		want []string
	}{
		"nested text": {
			func(tx *crdt.Tx) error { return tx.StrInsertAt(id("anamnesis", "q1", "text"), 0, "x") },
			[]string{"/anamnesis/q1/text"},
		},
		"key and text": {
			func(tx *crdt.Tx) error {
				return errors.Join(tx.StrDeleteRange(id("diagnosis"), 0, 1), tx.ObjDelete(id("anamnesis"), "q2"))
			},
			[]string{"/anamnesis/q2", "/diagnosis"},
		},
		"new subtree in one patch": {
			func(tx *crdt.Tx) error {
				q, text := tx.Obj(), tx.Str()
				tx.InsStr(text, text, "new")
				tx.SetObj(q, []crdt.ObjEntry{{Key: "text", Value: text}}) // linked bottom-up
				tx.SetObj(id("anamnesis"), []crdt.ObjEntry{{Key: "q3", Value: q}})
				return nil
			},
			[]string{"/anamnesis/q3", "/anamnesis/q3/text"},
		},
		"new array element": {
			func(tx *crdt.Tx) error {
				return tx.ArrInsertAt(id("items"), 1, []crdt.ID{tx.JSON(map[string]any{"n": 5})})
			},
			[]string{"/items", "/items/-", "/items/-/n"},
		},
		"invisible node": {
			func(tx *crdt.Tx) error { tx.JSON(map[string]any{"a": 1}); return nil },
			[]string{},
		},
		"whole document": {
			func(tx *crdt.Tx) error { tx.Root("gone"); return nil },
			[]string{""},
		},
	} {
		if got := inspect(t, doc, peer, tc.edit); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

// A reference may precede the node it refers to. Creating the node later is what
// makes the value appear, so a lock has to see it.
func TestInspectPatchDanglingReference(t *testing.T) {
	doc, id := caseDocument()
	index := NewPathIndex(doc.Model())
	future := crdt.NewID(crdt.MinSessionID+1, 1000)
	link := crdt.NewPatch(crdt.NewID(crdt.MinSessionID+1, 500), []crdt.Operation{
		crdt.InsObjOp(id(), []crdt.ObjEntry{{Key: "diagnosis", Value: future}}),
	})
	must(index.Apply(link))

	create := crdt.NewPatch(future, []crdt.Operation{crdt.NewConOp("smuggled")})
	if got := pathStrings(must(index.InspectPatch(create))); !slices.Equal(got, []string{"/diagnosis"}) {
		t.Errorf("got %v", got)
	}
	events := must(index.Apply(create))
	if len(events) != 1 || events[0].Path.String() != "/diagnosis" || events[0].New != "smuggled" {
		t.Errorf("got %+v", events)
	}
}

func TestOrphanedEditsAreInvisible(t *testing.T) {
	doc, id := caseDocument()
	peer := doc.Fork(crdt.MinSessionID + 1)
	text := id("anamnesis", "q1", "text")
	index := NewPathIndex(doc.Model())

	late := must(peer.StrInsertAt(text, 0, "too late "))
	replace := must(doc.BuildPatch(func(tx *crdt.Tx) error { return tx.ObjSet(id(), "anamnesis", "replaced") }))
	events := must(index.Apply(replace))
	if len(events) != 1 || events[0].Path.String() != "/anamnesis" || events[0].New != "replaced" {
		t.Errorf("got %+v", events)
	}
	if paths := must(index.Paths(text)); len(paths) != 0 {
		t.Errorf("orphan still at %v", paths)
	}
	if paths := must(index.InspectPatch(late)); len(paths) != 0 {
		t.Errorf("inspect: got %v", paths)
	}
	if events := must(index.Apply(late)); len(events) != 0 {
		t.Errorf("events: got %+v", events)
	}
}

func TestTextSpliceCoordinates(t *testing.T) {
	doc, id := caseDocument()
	text := id("anamnesis", "q1", "text")
	peer := doc.Fork(crdt.MinSessionID + 1)
	index := NewPathIndex(doc.Model())

	// Made without knowledge of the emoji that is inserted before it.
	remote := must(peer.StrReplaceRange(text, 6, 4, "wann")) // "since [when]?"
	must(index.Apply(must(doc.BuildPatch(func(tx *crdt.Tx) error { return tx.StrInsertAt(text, 0, "😀 ") }))))

	events := must(index.Apply(remote))
	if len(events) != 1 {
		t.Fatalf("got %+v", events)
	}
	e := events[0]
	if e.Kind != TextSplice || e.NodeID != text || e.Path.String() != "/anamnesis/q1/text" || e.Offset != 9 || e.DeleteLen != 4 || e.Text != "wann" {
		t.Errorf("got %+v", e)
	}
}

// Removing what separates the halves of an emoji changes the text around it.
func TestTextSpliceReunitesSurrogatePair(t *testing.T) {
	doc := crdt.NewDocument(crdt.MinSessionID)
	strID, _, _ := doc.SetRootStr()
	hi := must(doc.StrInsertAt(strID, 0, "a😀b")).ID.Tick(1)
	index := NewPathIndex(doc.Model())
	view := doc.View()
	for _, op := range []func(tx *crdt.Tx) error{
		func(tx *crdt.Tx) error { tx.InsStr(strID, hi, "|"); return nil },
		func(tx *crdt.Tx) error { return tx.StrDeleteRange(strID, 2, 1) },
	} {
		for _, e := range must(index.Apply(must(doc.BuildPatch(op)))) {
			view = replay(view, e.Path, e)
		}
		if view != doc.View() {
			t.Fatalf("events lead to %q, want %q", view, doc.View())
		}
	}
	if view != "a😀b" {
		t.Errorf("got %q", view)
	}
}

func TestTooComplex(t *testing.T) {
	shared := func(tx *crdt.Tx, top crdt.ID) { // 40 levels, 2^40 paths
		for i := 0; i < 40; i++ {
			next := tx.Obj()
			tx.SetObj(top, []crdt.ObjEntry{{Key: "a", Value: next}, {Key: "b", Value: next}})
			top = next
		}
	}
	nested := func(depth int) func(tx *crdt.Tx, top crdt.ID) {
		return func(tx *crdt.Tx, top crdt.ID) {
			for i := 0; i < depth; i++ {
				next := tx.Obj()
				tx.SetObj(top, []crdt.ObjEntry{{Key: "a", Value: next}})
				top = next
			}
		}
	}
	for name, tc := range map[string]struct {
		build func(tx *crdt.Tx, top crdt.ID)
		want  error
	}{
		"shared":  {shared, ErrTooComplex},
		"deep":    {nested(8000), ErrTooComplex},
		"nested":  {nested(500), nil},
		"nothing": {nested(0), nil},
	} {
		// All at once.
		doc := crdt.NewDocument(crdt.MinSessionID)
		p := must(doc.BuildPatch(func(tx *crdt.Tx) error {
			top := tx.Obj()
			tx.SetVal(crdt.ZeroID, top)
			tc.build(tx, top)
			return nil
		}))
		if _, err := NewPathIndex(doc.Model()).InspectPatch(p); !errors.Is(err, tc.want) {
			t.Errorf("%s, one patch: got %v", name, err)
		}

		// Out of sight first, then made visible by a harmless looking patch.
		index := NewPathIndex(doc.Model())
		var top crdt.ID
		p = must(doc.BuildPatch(func(tx *crdt.Tx) error {
			top = tx.Obj()
			tc.build(tx, top)
			return nil
		}))
		doc.ApplyPatch(p)
		index.Update(p)
		p = must(doc.BuildPatch(func(tx *crdt.Tx) error { tx.SetVal(crdt.ZeroID, top); return nil }))
		if _, err := index.InspectPatch(p); !errors.Is(err, tc.want) {
			t.Errorf("%s, two patches: got %v", name, err)
		}
	}
}

// Long keys must not be multiplied by the number of nodes below them.
func TestInspectPatchMemory(t *testing.T) {
	doc := crdt.NewDocument(crdt.MinSessionID)
	p := must(doc.BuildPatch(func(tx *crdt.Tx) error {
		fields := map[string]any{}
		for i := range 5000 {
			fields[fmt.Sprint(i)] = i
		}
		tx.Root(map[string]any{strings.Repeat("k", 100_000): fields})
		return nil
	}))
	index := NewPathIndex(doc.Model())
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	must(index.InspectPatch(p))
	runtime.ReadMemStats(&after)
	if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 20 {
		t.Errorf("allocated %d MB", mb)
	}
}

func TestInspectPatchReportsVecGap(t *testing.T) {
	doc := crdt.NewDocument(crdt.MinSessionID)
	vecID, _, _ := doc.SetRootVec()
	must(doc.VecSet(vecID, 0, "a"))
	got := inspect(t, doc, doc, func(tx *crdt.Tx) error {
		tx.SetVec(vecID, []crdt.VecEntry{{Index: 3, Value: tx.Con("x")}})
		return nil
	})
	if !slices.Equal(got, []string{"/1", "/2", "/3"}) {
		t.Errorf("got %v", got)
	}
}

func TestAttachChainsHook(t *testing.T) {
	doc := crdt.NewDocument(crdt.MinSessionID)
	calls := 0
	doc.Model().OnPatch = func(*crdt.Patch) { calls++ }
	index := NewPathIndex(doc.Model())
	index.Attach()
	objID, _, _ := doc.SetRootObj()
	if got := pathStrings(must(index.Paths(objID))); !slices.Equal(got, []string{""}) || calls != 1 {
		t.Errorf("got %v, %d calls", got, calls)
	}
}

func TestPath(t *testing.T) {
	p := Path{Key("a/b~c"), Index(3), Index(NewElement)}
	if got := p.String(); got != "/a~1b~0c/3/-" {
		t.Errorf("got %s", got)
	}
	lock := Path{Key("anamnesis"), Key("q1")}
	for _, tc := range []struct {
		path Path
		want bool
	}{
		{Path{}, true},
		{Path{Key("anamnesis")}, true},
		{lock, true},
		{lock.with(Key("text")), true},
		{Path{Key("anamnesis"), Key("q10")}, false},
		{Path{Key("diagnosis")}, false},
	} {
		if tc.path.Overlaps(lock) != tc.want {
			t.Errorf("%v overlaps %v: want %v", tc.path, lock, tc.want)
		}
	}
	if !reflect.DeepEqual(lock.with(Key("x"))[:2], lock) || len(lock) != 2 {
		t.Error("with must not modify its receiver")
	}
}

func BenchmarkKeystroke(b *testing.B) {
	doc, id := caseDocument()
	text := id("anamnesis", "q1", "text")
	index := NewPathIndex(doc.Model())
	for i := 0; i < b.N; i++ {
		p := must(doc.BuildPatch(func(tx *crdt.Tx) error { return tx.StrInsertAt(text, i, "x") }))
		must(index.InspectPatch(p))
		must(index.Apply(p))
	}
}
