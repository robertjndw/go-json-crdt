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
	"time"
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

// sampleDocument has nested objects with text fields.
func sampleDocument() (doc *crdt.Document, id func(path ...string) crdt.ID) {
	doc = crdt.NewDocument(crdt.MinSessionID)
	must(doc.Transaction(func(tx *crdt.Tx) error {
		tx.SetVal(crdt.ZeroID, tx.JSONWithOptions(map[string]any{
			"title":    "draft",
			"sections": map[string]any{"s1": map[string]any{"text": "since when?"}, "s2": map[string]any{"text": "fever?"}},
			"items":    []any{map[string]any{"n": 1.0}, map[string]any{"n": 2.0}},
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
	doc, id := sampleDocument()
	peer := doc.Fork(crdt.MinSessionID + 1)

	for name, tc := range map[string]struct {
		edit func(tx *crdt.Tx) error
		want []string
	}{
		"nested text": {
			func(tx *crdt.Tx) error { return tx.StrInsertAt(id("sections", "s1", "text"), 0, "x") },
			[]string{"/sections/s1/text"},
		},
		"key and text": {
			func(tx *crdt.Tx) error {
				return errors.Join(tx.StrDeleteRange(id("title"), 0, 1), tx.ObjDelete(id("sections"), "s2"))
			},
			[]string{"/sections/s2", "/title"},
		},
		"new subtree in one patch": {
			func(tx *crdt.Tx) error {
				q, text := tx.Obj(), tx.Str()
				tx.InsStr(text, text, "new")
				tx.SetObj(q, []crdt.ObjEntry{{Key: "text", Value: text}}) // linked bottom-up
				tx.SetObj(id("sections"), []crdt.ObjEntry{{Key: "s3", Value: q}})
				return nil
			},
			[]string{"/sections/s3", "/sections/s3/text"},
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
	doc, id := sampleDocument()
	index := NewPathIndex(doc.Model())
	future := crdt.NewID(crdt.MinSessionID+1, 1000)
	link := crdt.NewPatch(crdt.NewID(crdt.MinSessionID+1, 500), []crdt.Operation{
		crdt.InsObjOp(id(), []crdt.ObjEntry{{Key: "title", Value: future}}),
	})
	must(index.Apply(link))

	create := crdt.NewPatch(future, []crdt.Operation{crdt.NewConOp("smuggled")})
	if got := pathStrings(must(index.InspectPatch(create))); !slices.Equal(got, []string{"/title"}) {
		t.Errorf("got %v", got)
	}
	events := must(index.Apply(create))
	if len(events) != 1 || events[0].Path.String() != "/title" || events[0].New != "smuggled" {
		t.Errorf("got %+v", events)
	}
}

func TestOrphanedEditsAreInvisible(t *testing.T) {
	doc, id := sampleDocument()
	peer := doc.Fork(crdt.MinSessionID + 1)
	text := id("sections", "s1", "text")
	index := NewPathIndex(doc.Model())

	late := must(peer.StrInsertAt(text, 0, "too late "))
	replace := must(doc.BuildPatch(func(tx *crdt.Tx) error { return tx.ObjSet(id(), "sections", "replaced") }))
	events := must(index.Apply(replace))
	if len(events) != 1 || events[0].Path.String() != "/sections" || events[0].New != "replaced" {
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
	doc, id := sampleDocument()
	text := id("sections", "s1", "text")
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
	if e.Kind != TextSplice || e.NodeID != text || e.Path.String() != "/sections/s1/text" || e.Offset != 9 || e.DeleteLen != 4 || e.Text != "wann" {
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
	lock := Path{Key("sections"), Key("s1")}
	for _, tc := range []struct {
		path Path
		want bool
	}{
		{Path{}, true},
		{Path{Key("sections")}, true},
		{lock, true},
		{lock.with(Key("text")), true},
		{Path{Key("sections"), Key("s10")}, false},
		{Path{Key("title")}, false},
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
	doc, id := sampleDocument()
	text := id("sections", "s1", "text")
	index := NewPathIndex(doc.Model())
	for i := 0; i < b.N; i++ {
		p := must(doc.BuildPatch(func(tx *crdt.Tx) error { return tx.StrInsertAt(text, i, "x") }))
		must(index.InspectPatch(p))
		must(index.Apply(p))
	}
}

// Once the halves of an emoji have been separated, they stay in chunks of their own.
func TestTextSpliceStaysLocalAfterSplit(t *testing.T) {
	doc := crdt.NewDocument(crdt.MinSessionID)
	strID, _, _ := doc.SetRootStr()
	hi := must(doc.StrInsertAt(strID, 0, "ä😀 ok")).ID.Tick(1)
	must(doc.StrInsert(strID, hi, "|"))
	must(doc.StrDeleteRange(strID, 2, 1))
	index := NewPathIndex(doc.Model())

	type splice struct {
		offset, deleted int
		text            string
	}
	for _, tc := range []struct {
		edit func(tx *crdt.Tx) error
		want splice
	}{
		{func(tx *crdt.Tx) error { return tx.StrInsertAt(strID, 6, "!") }, splice{6, 0, "!"}},
		{func(tx *crdt.Tx) error { return tx.StrReplaceRange(strID, 4, 2, "no") }, splice{4, 2, "no"}},
		{func(tx *crdt.Tx) error { return tx.StrReplaceRange(strID, 1, 2, "😁") }, splice{1, 2, "😁"}}, // same first half
	} {
		events := must(index.Apply(must(doc.BuildPatch(tc.edit))))
		if len(events) != 1 || (splice{events[0].Offset, events[0].DeleteLen, events[0].Text}) != tc.want {
			t.Errorf("got %+v, want %+v", events, tc.want)
		}
	}
}

func TestSetEventsWithoutChange(t *testing.T) {
	doc, id := sampleDocument()
	index := NewPathIndex(doc.Model())
	set := func(key string, value any) []Event {
		return must(index.Apply(must(doc.BuildPatch(func(tx *crdt.Tx) error { return tx.ObjSet(id(), key, value) }))))
	}
	if events := set("missing", crdt.Undefined{}); len(events) != 0 {
		t.Errorf("deleted a missing key: got %+v", events)
	}
	set("n", 1)
	if events := set("n", 1); len(events) != 1 || events[0].Old != 1 || events[0].New != 1 {
		t.Errorf("same value: got %+v", events)
	}
}

// Many changes in one container must not take quadratic time. Both took seconds.
func TestManySiblings(t *testing.T) {
	const n = 20_000
	doc := crdt.NewDocument(crdt.MinSessionID)
	children := make([]crdt.ID, n)
	build := func(fn func(tx *crdt.Tx, i int)) *crdt.Patch {
		return must(doc.BuildPatch(func(tx *crdt.Tx) error {
			for i := range n {
				fn(tx, i)
			}
			return nil
		}))
	}
	root, _, _ := doc.SetRootObj()
	index := NewPathIndex(doc.Model())
	start := time.Now()
	for _, p := range []func() *crdt.Patch{
		func() *crdt.Patch {
			return build(func(tx *crdt.Tx, i int) {
				children[i] = tx.Obj()
				tx.SetObj(root, []crdt.ObjEntry{{Key: fmt.Sprint(i), Value: children[i]}})
			})
		},
		func() *crdt.Patch {
			return build(func(tx *crdt.Tx, i int) {
				tx.SetObj(children[i], []crdt.ObjEntry{{Key: "x", Value: tx.Con(i)}})
			})
		},
	} {
		p := p()
		if paths := must(index.InspectPatch(p)); len(paths) < n {
			t.Errorf("only %d paths", len(paths))
		}
		if events := must(index.Apply(p)); len(events) != n {
			t.Errorf("%d events", len(events))
		}
	}
	if took := time.Since(start); took > 2*time.Second { // about 0.2 s
		t.Errorf("took %v", took)
	}
}

// A large node in many places takes few paths, but a lot of memory.
func TestTooManyCopies(t *testing.T) {
	big := strings.Repeat("x", 1<<20)
	link := func(tx *crdt.Tx, root, id crdt.ID, from, to int) {
		for i := from; i < to; i++ {
			tx.SetObj(root, []crdt.ObjEntry{{Key: fmt.Sprint(i), Value: id}})
		}
	}
	for name, tc := range map[string]struct {
		refusedAt int // step
		step      func(tx *crdt.Tx, root crdt.ID, id *crdt.ID, i int)
	}{
		"at once": {0, func(tx *crdt.Tx, root crdt.ID, id *crdt.ID, i int) {
			*id = tx.Con(big)
			link(tx, root, *id, 0, 1000)
		}},
		"filled later": {1, func(tx *crdt.Tx, root crdt.ID, id *crdt.ID, i int) {
			if i > 0 {
				tx.InsStr(*id, *id, big)
				return
			}
			*id = tx.Str()
			link(tx, root, *id, 0, 1000)
		}},
		"one by one": {64, func(tx *crdt.Tx, root crdt.ID, id *crdt.ID, i int) {
			if i == 0 {
				*id = tx.Con(big)
			}
			link(tx, root, *id, i, i+1)
		}},
	} {
		doc := crdt.NewDocument(crdt.MinSessionID)
		root, _, _ := doc.SetRootObj()
		index := NewPathIndex(doc.Model())
		var id crdt.ID
		for i := range tc.refusedAt + 1 {
			p := must(doc.BuildPatch(func(tx *crdt.Tx) error { tc.step(tx, root, &id, i); return nil }))
			if _, err := index.InspectPatch(p); errors.Is(err, ErrTooComplex) != (i == tc.refusedAt) {
				t.Errorf("%s, step %d: got %v", name, i, err)
			}
			must(index.Apply(p))
		}
	}

	// Without copies, size does not matter.
	doc := crdt.NewDocument(crdt.MinSessionID)
	p := must(doc.BuildPatch(func(tx *crdt.Tx) error {
		root := tx.Obj()
		tx.SetVal(crdt.ZeroID, root)
		value := tx.Con(strings.Repeat(big, 70))
		tx.SetObj(root, []crdt.ObjEntry{{Key: "a", Value: value}})
		return nil
	}))
	if _, err := NewPathIndex(doc.Model()).InspectPatch(p); err != nil {
		t.Errorf("large value: got %v", err)
	}
}

// The running total has to be exact: if it was too low, the limit could be passed,
// and if it was too high, valid patches would be refused for good. Inspecting a
// patch must not change it, since a server may still refuse the patch afterwards.
func TestCopiesAreCountedExactly(t *testing.T) {
	shared, refused := 0, 0
	for seed := range int64(1500) {
		rng := rand.New(rand.NewSource(seed))
		doc := crdt.NewDocument(crdt.MinSessionID)
		peer := crdt.NewDocument(crdt.MinSessionID + 1)
		index := NewPathIndex(doc.Model())
		var nodes []crdt.ID
		for step := range 60 {
			author := []*crdt.Document{doc, peer}[rng.Intn(2)]
			known := len(nodes)
			p := must(author.BuildPatch(func(tx *crdt.Tx) error {
				if step == 0 || rng.Intn(3) == 0 {
					nodes = append(nodes, []func() crdt.ID{tx.Obj, tx.Arr, tx.Str, tx.Val, tx.Vec, tx.Bin,
						func() crdt.ID { return tx.Con("constant") }}[rng.Intn(7)]())
				}
				for range 1 + rng.Intn(3) {
					i := rng.Intn(len(nodes))
					id, child := nodes[i], nodes[i+rng.Intn(len(nodes)-i)] // mostly younger
					if rng.Intn(6) == 0 {
						tx.SetVal(crdt.ZeroID, child)
					}
					switch n := author.Model().Index.Get(id).(type) {
					case *crdt.ObjNode:
						tx.SetObj(id, []crdt.ObjEntry{{Key: fmt.Sprint(rng.Intn(4)), Value: child}})
					case *crdt.VecNode:
						tx.SetVec(id, []crdt.VecEntry{{Index: rng.Intn(4), Value: child}})
					case *crdt.ValNode:
						tx.SetVal(id, child)
					case *crdt.StrNode:
						if n.Len() > 0 && rng.Intn(2) == 0 {
							return tx.StrDeleteRange(id, 0, 1)
						}
						tx.InsStr(id, id, "äb")
					case *crdt.BinNode:
						tx.InsBin(id, id, []byte{1, 2, 3})
					case *crdt.ArrNode:
						var live []crdt.ID
						for _, c := range n.Chunks {
							for i := range c.Data {
								live = append(live, c.ID.Tick(uint64(i)))
							}
						}
						switch elem := rng.Intn(len(live) + 1); {
						case elem == len(live):
							tx.InsArr(id, id, []crdt.ID{child, child})
						case rng.Intn(2) == 0:
							tx.UpdArr(id, live[elem], child)
						default:
							tx.Del(id, []crdt.IDSpan{{ID: live[elem], Length: 1 + rng.Intn(3)}})
						}
					}
				}
				return nil
			}))
			if p == nil {
				continue
			}
			_, err := index.InspectPatch(p)
			refuse := err != nil || step > 0 && rng.Intn(4) == 0 // too many paths, or by a policy
			if refuse {
				nodes = nodes[:known]
			} else {
				must(index.Apply(p))
				if author == peer || rng.Intn(4) > 0 { // the peer does not know everything
					peer.ApplyPatch(p)
				}
			}
			if !index.counted {
				continue
			}
			if want := must(index.countCopies()); index.copies != want {
				t.Fatalf("seed %d, step %d: counted %d bytes, want %d", seed, step, index.copies, want)
			} else if want > 0 {
				shared++
				if refuse {
					refused++
				}
			}
		}
	}
	if shared < 3000 || refused < 500 {
		t.Errorf("only %d steps with shared nodes, %d of them refused; the test lost its bite", shared, refused)
	}
}

// Typing into a shared text must not take longer in a large document.
func BenchmarkKeystrokeInSharedText(b *testing.B) {
	for _, size := range []int{10, 300} { // 100 and 90,000 values
		b.Run(fmt.Sprint(size*size), func(b *testing.B) {
			doc := crdt.NewDocument(crdt.MinSessionID)
			var str crdt.ID
			must(doc.Transaction(func(tx *crdt.Tx) error {
				root := tx.Obj()
				tx.SetVal(crdt.ZeroID, root)
				for i := range size {
					section := tx.Obj()
					tx.SetObj(root, []crdt.ObjEntry{{Key: fmt.Sprint(i), Value: section}})
					for j := range size {
						tx.SetObj(section, []crdt.ObjEntry{{Key: fmt.Sprint(j), Value: tx.Con(j)}})
					}
				}
				both := tx.Obj()
				str = tx.Str()
				tx.SetObj(root, []crdt.ObjEntry{{Key: "both", Value: both}})
				tx.SetObj(both, []crdt.ObjEntry{{Key: "a", Value: str}, {Key: "b", Value: str}})
				return nil
			}))
			index := NewPathIndex(doc.Model())
			b.ResetTimer()
			for i := range b.N {
				p := must(doc.BuildPatch(func(tx *crdt.Tx) error {
					if i%2 == 0 {
						return tx.StrInsertAt(str, 0, "x")
					}
					return tx.StrDeleteRange(str, 0, 1)
				}))
				must(index.InspectPatch(p))
				must(index.Apply(p))
			}
		})
	}
}
