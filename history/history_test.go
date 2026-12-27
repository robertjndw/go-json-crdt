package history

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	crdt "github.com/robertjndw/go-json-crdt"
	"github.com/robertjndw/go-json-crdt/internal/crdttest"
	"github.com/robertjndw/go-json-crdt/observe"
	"github.com/robertjndw/go-json-crdt/sync"
)

const sid = crdt.MinSessionID

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// trim removes undefined elements from the end of lists: a vec cannot shrink.
func trim(v any) any {
	switch v := v.(type) {
	case []any:
		out := []any{}
		for _, e := range v {
			out = append(out, trim(e))
		}
		for len(out) > 0 && crdt.IsUndefined(out[len(out)-1]) {
			out = out[:len(out)-1]
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k := range v {
			out[k] = trim(v[k])
		}
		return out
	}
	return v
}

func sameView(a, b any) bool { return crdttest.SameJSON(trim(a), trim(b)) }

// replay applies an event to a plain JSON value.
func replay(v any, path observe.Path, e observe.Event) any {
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
	case observe.TextSplice:
		units := utf16.Encode([]rune(v.(string)))
		return string(utf16.Decode(slices.Replace(units, e.Offset, e.Offset+e.DeleteLen, utf16.Encode([]rune(e.Text))...)))
	case observe.BinSplice:
		return slices.Replace(v.([]byte), e.Offset, e.Offset+e.DeleteLen, e.Bytes...)
	case observe.ArrSplice:
		return slices.Replace(v.([]any), e.Offset, e.Offset+e.DeleteLen, e.Items...)
	default:
		return e.New
	}
}

// Three authors edit concurrently. Then any version can be loaded, compared and
// restored, while the authors continue to work.
func TestRandomHistory(t *testing.T) {
	for seed := int64(0); seed < 300; seed++ {
		rng := rand.New(rand.NewSource(seed))
		server := crdt.NewServerDocument(1)
		peers := []*crdt.Document{crdt.NewDocument(sid), crdt.NewDocument(sid + 1), crdt.NewDocument(sid + 2)}
		var log []Entry
		views := []any{server.View()}
		commit := func(p *crdt.Patch) {
			if err := server.ApplyPatch(p); err != nil {
				t.Fatal(err)
			}
			views = append(views, server.View())
			log = append(log, Entry{Rev: uint64(len(log) + 1), Patch: p})
		}
		// Edits first happen everywhere, and only then are exchanged.
		round := func(extra ...*crdt.Patch) {
			patches := extra
			for _, d := range peers {
				if p := crdttest.RandomPatch(rng, d); p != nil {
					patches = append(patches, p)
					commit(p)
				}
			}
			for _, d := range peers {
				for _, p := range patches {
					if err := d.ApplyPatch(p); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, d := range peers {
				if !crdttest.SameJSON(d.View(), server.View()) {
					t.Fatalf("seed %d: diverged\n%v\n%v", seed, d.View(), server.View())
				}
			}
		}
		for range 6 {
			round()
		}

		half := len(log) / 2
		snapshot := must(crdt.MarshalModelVerbose(must(Checkout(Checkpoint{}, log, uint64(half), nil))))
		checkpoint := Checkpoint{Rev: uint64(half), Snapshot: snapshot}
		checkout := func(rev int) *crdt.Model {
			from := checkpoint
			if rev < half {
				from = Checkpoint{}
			}
			m := must(Checkout(from, log, uint64(rev), crdt.UnmarshalModelVerbose))
			if !crdttest.SameJSON(m.View(), views[rev]) {
				t.Fatalf("seed %d, revision %d: got %v, want %v", seed, rev, m.View(), views[rev])
			}
			return m
		}

		for range 6 {
			from, to := checkout(rng.Intn(len(views))), checkout(rng.Intn(len(views)))
			events, err := Diff(from, to)
			if errors.Is(err, observe.ErrTooComplex) {
				continue // the generator links nodes to several places
			}
			must(events, err)
			view := from.View()
			for _, e := range events {
				view = replay(view, e.Path, e)
			}
			if !sameView(view, to.View()) {
				t.Fatalf("seed %d: diff leads to\n%v, want\n%v", seed, view, to.View())
			}
		}

		// Restore, restore the version before that, and so on.
		for range 4 {
			target := checkout(rng.Intn(len(views)))
			p := must(server.BuildPatch(Restore(target)))
			if p != nil {
				commit(p)
			}
			if !sameView(server.View(), target.View()) {
				t.Fatalf("seed %d: restored\n%v, want\n%v", seed, server.View(), target.View())
			}
			if again := must(server.BuildPatch(Restore(target))); again != nil {
				t.Fatalf("seed %d: restoring twice is not a no-op: %v", seed, again)
			}
			if p != nil {
				round(p)
			}
		}
	}
}

func TestCheckoutErrors(t *testing.T) {
	doc := crdt.NewDocument(sid)
	var log []Entry
	for i := range 4 {
		log = append(log, Entry{Rev: uint64(i + 1), Patch: must(doc.SetRoot(i))})
	}
	checkpoint := Checkpoint{Rev: 2, Snapshot: must(crdt.MarshalModelVerbose(must(Checkout(Checkpoint{}, log, 2, nil))))}
	for name, tc := range map[string]struct {
		from Checkpoint
		log  []Entry
		rev  uint64
	}{
		"before checkpoint": {checkpoint, log, 1},
		"future":            {checkpoint, log, 5},
		"gap":               {Checkpoint{}, slices.Delete(slices.Clone(log), 1, 2), 3},
	} {
		if _, err := Checkout(tc.from, tc.log, tc.rev, crdt.UnmarshalModelVerbose); !errors.Is(err, ErrMissingRevision) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	// The gap does not matter if it is covered by the checkpoint.
	if m := must(Checkout(checkpoint, log[2:], 4, crdt.UnmarshalModelVerbose)); fmt.Sprint(m.View()) != "3" {
		t.Errorf("got %v", m.View())
	}
	for name, from := range map[string]Checkpoint{"broken": {Snapshot: []byte("{")}, "empty": {Rev: 2, Snapshot: []byte{}}, "missing": {Rev: 2}} {
		if m, err := Checkout(from, log, from.Rev, crdt.UnmarshalModelVerbose); err == nil {
			t.Errorf("%s snapshot accepted as %v", name, m.View())
		}
	}
	if _, err := Checkout(checkpoint, log, 3, nil); err == nil {
		t.Error("no way to decode the snapshot, but no error")
	}
}

// A client is typing in a text and in another field while the server restores.
func TestRestoreWhileOthersType(t *testing.T) {
	server := must(sync.NewServerSession(crdt.NewServerModel(1), 0))
	var text crdt.ID
	must(server.Edit(func(tx *crdt.Tx) error {
		root := tx.Obj()
		tx.SetVal(crdt.ZeroID, root)
		text = tx.Str()
		tx.InsStr(text, text, "The quick brown fox jumps.")
		tx.SetObj(root, []crdt.ObjEntry{{Key: "text", Value: text}, {Key: "tags", Value: tx.JSON([]any{"a", "b", "c"})}})
		return tx.ObjSet(root, "title", "Old")
	}, nil, nil))
	old, rev := server.Snapshot()
	root := old.Root.Value
	must(server.Edit(func(tx *crdt.Tx) error {
		tags := old.Index.Get(root).(*crdt.ObjNode).Map["tags"]
		return errors.Join(tx.StrReplaceRange(text, 4, 11, "slow"), tx.ObjSet(root, "title", "New"),
			tx.ObjSet(root, "added", true), tx.ArrDeleteRange(tags, 1, 1))
	}, nil, nil))
	newer, _ := server.Snapshot()

	m, now := server.Snapshot()
	client := must(sync.NewClientSession(sid, m, now))
	typed, _, err := client.Edit(func(tx *crdt.Tx) error {
		return errors.Join(tx.StrInsertAt(text, 0, "> "), tx.StrInsertAt(text, len("> The slow fox jumps"), " high"), tx.ObjSet(root, "note", "hi"))
	})
	if err != nil {
		t.Fatal(err)
	}

	// Restoring is subject to locks like any other edit.
	locked := func(paths []observe.Path, _ *crdt.Patch) error {
		if slices.ContainsFunc(paths, observe.Path{observe.Key("title")}.Overlaps) {
			return sync.ErrRejected
		}
		return nil
	}
	if _, err := server.Edit(Restore(old), locked, nil); !errors.Is(err, sync.ErrRejected) {
		t.Errorf("got %v", err)
	}
	restored := must(server.Edit(Restore(old), nil, nil))
	if !sameView(server.View(), old.View()) || restored.Rev != rev+2 {
		t.Fatalf("restored %v at %d", server.View(), restored.Rev)
	}
	theirs := must(server.Submit(sid, typed, nil, nil))
	must(client.Receive(restored))
	must(client.Receive(theirs))
	want := map[string]any{"text": "> The quick brown fox jumps high.", "title": "Old", "tags": []any{"a", "b", "c"}, "note": "hi"}
	for name, got := range map[string]any{"server": server.View(), "client": client.View()} {
		if !crdttest.SameJSON(got, want) {
			t.Errorf("%s has %v", name, got)
		}
	}

	// Undo the restore; what was typed since then goes, too.
	must(server.Edit(Restore(newer), nil, nil))
	if !sameView(server.View(), newer.View()) {
		t.Errorf("undone: %v", server.View())
	}
	if _, err := server.Edit(func(tx *crdt.Tx) error { tx.Obj(); return Restore(old)(tx) }, nil, nil); !errors.Is(err, ErrTxNotEmpty) {
		t.Errorf("got %v", err)
	}
}

func TestDiffIsMinimal(t *testing.T) {
	doc := crdt.NewDocument(sid)
	var text crdt.ID
	must(doc.Transaction(func(tx *crdt.Tx) error {
		text = tx.Str()
		tx.InsStr(text, text, "one two 😀 three")
		tx.SetVal(crdt.ZeroID, text)
		return nil
	}))
	before := doc.Model().Clone()
	must(doc.StrReplaceRange(text, 4, 3, "zwei"))
	must(doc.StrReplaceRange(text, 9, 2, "😁"))
	events := must(Diff(before, doc.Model()))
	var got []string
	for _, e := range events {
		got = append(got, fmt.Sprintf("%d -%d +%s", e.Offset, e.DeleteLen, e.Text))
	}
	// "two" and "zwei" share the "w". An emoji is never cut in half.
	if want := []string{"4 -1 +z", "6 -1 +ei", "9 -2 +😁"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Text can be inserted between the two halves of an emoji, and deleted again.
func TestRestoreSplitSurrogatePair(t *testing.T) {
	doc := crdt.NewDocument(sid)
	id, _, _ := doc.SetRootStr()
	first := must(doc.StrInsertAt(id, 0, "a😀b")).ID
	whole := doc.Model().Clone()
	bar := must(doc.StrInsert(id, first.Tick(1), "|")).ID
	split := doc.Model().Clone()
	must(doc.StrDelete(id, []crdt.IDSpan{{ID: bar, Length: 1}}))
	reunited := doc.Model().Clone()

	versions := []*crdt.Model{whole, split, reunited}
	for i, from := range versions {
		for j, to := range versions {
			doc := crdt.NewDocumentFromModel(from.Clone())
			p := must(doc.Transaction(Restore(to)))
			if doc.View() != to.View() {
				t.Errorf("%d to %d: got %q, want %q", i, j, doc.View(), to.View())
			}
			if unchanged := from.View() == to.View(); unchanged != (p == nil) {
				t.Errorf("%d to %d: patch %v", i, j, p)
			}
			if p := must(doc.BuildPatch(Restore(to))); p != nil {
				t.Errorf("%d to %d: still not equal: %v", i, j, p)
			}
		}
	}
}

// Numbers written by Go code are integers, but stored ones are read as float64.
func TestRestoreIgnoresNumberTypes(t *testing.T) {
	root := func(doc *crdt.Document, v any) {
		must(doc.Transaction(func(tx *crdt.Tx) error { tx.Root(v); return nil }))
	}
	doc := crdt.NewDocument(sid)
	root(doc, map[string]any{"n": 5, "list": []any{uint8(1), int64(1<<53 + 1)}, "nan": math.NaN()})
	must(doc.ObjSet(doc.Model().Root.Value, "con", map[string]any{"a": []any{1, nil}}))
	stored := crdt.NewDocument(sid)
	root(stored, map[string]any{"n": 5.0, "list": []any{1.0, int64(1<<53 + 1)}, "nan": math.NaN()})
	must(stored.ObjSet(stored.Model().Root.Value, "con", map[string]any{"a": []any{1.0, nil}}))
	if p := must(doc.BuildPatch(Restore(stored.Model()))); p != nil {
		t.Errorf("got %v", p)
	}
	for _, pair := range [][2]any{{1, 2.0}, {int64(1 << 53), int64(1<<53 + 1)}, {1, true}, {1, "1"}, {0, nil}, {[]any{1}, []any{1, 2}}, {[]any{}, nil}, {map[string]any{"a": 1}, map[string]any{"b": 1}}} {
		if equalConstants(pair[0], pair[1]) {
			t.Errorf("%v equals %v", pair[0], pair[1])
		}
	}
}

func TestEqualConstants(t *testing.T) {
	type named string
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	const big = 1 << 53
	classes := [][]any{ // everything in one line is equal, and different from all others
		{5, int8(5), int16(5), int32(5), int64(5), uint(5), uint8(5), uint16(5), uint32(5), uint64(5), float32(5), 5.0},
		{int64(big), uint64(big), float64(big)},
		{int64(big + 1), uint64(big + 1)},
		{int64(-big), float64(-big)},
		{int64(-big - 1)},
		{int64(math.MinInt64), float64(math.MinInt64)},
		{int64(math.MaxInt64), uint64(math.MaxInt64)},
		{uint64(1 << 63), float64(1 << 63)},
		{uint64(math.MaxUint64)},
		{float64(1 << 64)},
		{0, 0.0, uint8(0), math.Copysign(0, -1)},
		{0.5, float32(0.5)},
		{0.1}, {float32(0.1)},
		{math.NaN(), float32(math.NaN())}, {math.Inf(1)}, {math.Inf(-1)},
		{nil}, {true}, {false}, {"5"}, {""}, {crdt.Undefined{}}, {crdt.NewID(sid, 5)},
		{[]byte{5}, []byte{5}}, {[]byte{}, []byte(nil)},
		{[]any{5, []any{int64(big)}}, []any{5.0, []any{float64(big)}}}, {[]any{5}}, {[]any{}},
		{map[string]any{"a": 5}, map[string]any{"a": 5.0}}, {map[string]any{"b": 5}}, {map[string]any{}},
		{named("5"), named("5")}, {day, day},
	}
	for i, class := range classes {
		for j, other := range classes {
			for _, a := range class {
				for _, b := range other {
					if equalConstants(a, b) != (i == j) {
						t.Errorf("%T(%v) and %T(%v): got %v", a, a, b, b, i != j)
					}
				}
			}
		}
	}
	// Types that cannot be compared are never equal, but must not panic.
	if equalConstants([]string{"a"}, []string{"a"}) {
		t.Error("compared slices")
	}
}

func TestRestoreVecLength(t *testing.T) {
	vec := func(values ...any) *crdt.Document {
		doc := crdt.NewDocument(sid)
		id, _, _ := doc.SetRootVec()
		for i, v := range values {
			must(doc.VecSet(id, i, v))
		}
		return doc
	}
	doc := vec("a")
	must(doc.Transaction(Restore(vec("a", nil).Model())))
	if got := doc.View(); !crdttest.SameJSON(got, []any{"a", nil}) {
		t.Errorf("got %v", got)
	}
	must(doc.Transaction(Restore(vec().Model())))
	if got := doc.View(); !crdttest.SameJSON(got, []any{crdt.Undefined{}, crdt.Undefined{}}) {
		t.Errorf("got %v", got)
	}
}

func TestAlign(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	noID := func(offset int) func(int) crdt.ID {
		return func(i int) crdt.ID { return crdt.NewID(uint64(offset), uint64(i)) }
	}
	for range 3000 {
		a, b := make([]byte, rng.Intn(12)), make([]byte, rng.Intn(12))
		for _, s := range [][]byte{a, b} {
			for i := range s {
				s[i] = byte('a' + rng.Intn(3))
			}
		}
		matches := align(len(a), len(b), noID(1), noID(2), func(i, j int) bool { return a[i] == b[j] })
		var out strings.Builder
		at := 0
		splices(matches, len(a), len(b), func(i, iEnd, j, jEnd int) {
			out.Write(a[at:i])
			out.Write(b[j:jEnd])
			at = iEnd
		})
		out.Write(a[at:])
		if out.String() != string(b) {
			t.Fatalf("%s -> %s: got %s with %v", a, b, out.String(), matches)
		}
		// Longest common subsequence by dynamic programming.
		lcs := make([][]int, len(a)+1)
		lcs[0] = make([]int, len(b)+1)
		for i := range a {
			lcs[i+1] = make([]int, len(b)+1)
			for j := range b {
				if lcs[i+1][j+1] = max(lcs[i][j+1], lcs[i+1][j]); a[i] == b[j] {
					lcs[i+1][j+1] = lcs[i][j] + 1
				}
			}
		}
		if len(matches) != lcs[len(a)][len(b)] {
			t.Fatalf("%s -> %s: %d matches, want %d", a, b, len(matches), lcs[len(a)][len(b)])
		}
	}
}

func BenchmarkRestore(b *testing.B) {
	doc := crdt.NewDocument(sid)
	id, _, _ := doc.SetRootStr()
	must(doc.StrInsertAt(id, 0, strings.Repeat("lorem ipsum ", 4000)))
	old := doc.Model().Clone()
	rng := rand.New(rand.NewSource(1))
	for range 300 {
		must(doc.StrReplaceRange(id, rng.Intn(40000), 5, "changed"))
	}
	b.ResetTimer()
	for range b.N {
		must(doc.BuildPatch(Restore(old)))
	}
}
