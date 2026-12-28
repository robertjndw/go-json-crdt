package crdt

import (
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

// Offset operations must behave like splicing a JavaScript string.
func TestStrOffsetsMatchUTF16Splice(t *testing.T) {
	alphabet := []string{"a", "xyz", "Grüße", "ß", "😀", "a😀b", "👍🏽"}
	for seed := int64(0); seed < 200; seed++ {
		rng := rand.New(rand.NewSource(seed))
		doc := NewDocument(MinSessionID)
		strID, _, _ := doc.SetRootStr()
		peer := doc.Fork(MinSessionID + 1)
		var want []uint16

		for step := 0; step < 60; step++ {
			// Alternate authors so that chunks interleave.
			author, other := doc, peer
			if rng.Intn(2) == 0 {
				author, other = peer, doc
			}
			text := alphabet[rng.Intn(len(alphabet))]
			if rng.Intn(3) == 0 {
				text = ""
			}
			offset := rng.Intn(len(want) + 1)
			length := rng.Intn(min(8, len(want)-offset) + 1)

			p, err := author.StrReplaceRange(strID, offset, length, text)
			cuts := func(i int) bool {
				return i > 0 && i < len(want) && utf16.IsSurrogate(rune(want[i-1])) && want[i-1] < 0xDC00
			}
			if cuts(offset) || cuts(offset+length) {
				if !errors.Is(err, ErrSurrogateBoundary) {
					t.Fatalf("seed %d: expected ErrSurrogateBoundary, got %v", seed, err)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if p != nil {
				other.ApplyPatch(p)
			}
			tail := append(utf16.Encode([]rune(text)), want[offset+length:]...)
			want = append(want[:offset:offset], tail...)
			if got := author.View(); got != string(utf16.Decode(want)) || got != other.View() {
				t.Fatalf("seed %d step %d: got %q, other %q, want %q", seed, step, got, other.View(), string(utf16.Decode(want)))
			}
		}
	}
}

func TestOffsetErrors(t *testing.T) {
	doc := NewDocument(MinSessionID)
	strID, _, _ := doc.SetRootStr()
	mustPatch(doc.StrInsertAt(strID, 0, "a😀"))
	clock := doc.Model().Clock.Seq
	for name, tc := range map[string]struct {
		fn   func() (*Patch, error)
		want error
	}{
		"negative offset": {func() (*Patch, error) { return doc.StrInsertAt(strID, -1, "x") }, ErrOffsetOutOfRange},
		"past the end":    {func() (*Patch, error) { return doc.StrInsertAt(strID, 4, "x") }, ErrOffsetOutOfRange},
		"range too long":  {func() (*Patch, error) { return doc.StrDeleteRange(strID, 1, 3) }, ErrOffsetOutOfRange},
		"negative length": {func() (*Patch, error) { return doc.StrDeleteRange(strID, 1, -1) }, ErrOffsetOutOfRange},
		"inside emoji":    {func() (*Patch, error) { return doc.StrInsertAt(strID, 2, "x") }, ErrSurrogateBoundary},
		"half an emoji":   {func() (*Patch, error) { return doc.StrDeleteRange(strID, 1, 1) }, ErrSurrogateBoundary},
		"empty insert":    {func() (*Patch, error) { return doc.StrInsertAt(strID, 0, "") }, ErrEmptyInput},
		"missing node":    {func() (*Patch, error) { return doc.StrInsertAt(NewID(9, 9), 0, "x") }, ErrNodeNotFound},
		"wrong type":      {func() (*Patch, error) { return doc.ArrDeleteRange(strID, 0, 0) }, ErrWrongNodeType},
	} {
		if p, err := tc.fn(); p != nil || !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, %v", name, p, err)
		}
	}
	if doc.View() != "a😀" || doc.Model().Clock.Seq != clock {
		t.Error("failed edits must not change the document")
	}
	if p, err := doc.StrDeleteRange(strID, 1, 0); p != nil || err != nil {
		t.Errorf("empty range: got %v, %v", p, err)
	}
}

// Deleted IDs are contiguous even if another session typed in between.
func TestDeleteRangeEmitsMinimalSpans(t *testing.T) {
	a := NewDocument(MinSessionID)
	strID, _, _ := a.SetRootStr()
	first := mustPatch(a.StrInsertAt(strID, 0, "abcdef"))
	b := a.Fork(MinSessionID + 1)
	a.ApplyPatch(mustPatch(b.StrInsertAt(strID, 3, "X")))

	p := mustPatch(a.StrDeleteRange(strID, 1, 5))
	want := []IDSpan{{ID: first.ID.Tick(1), Length: 4}, {ID: NewID(b.SessionID(), first.EndID().Seq), Length: 1}}
	if got := p.Ops[0].Spans; !reflect.DeepEqual(got, want) || a.View() != "af" {
		t.Errorf("got %v, %q", got, a.View())
	}
}

func TestBinAndArrOffsets(t *testing.T) {
	doc := NewDocument(MinSessionID)
	binID, _, _ := doc.SetRootBin()
	mustPatch(doc.BinInsertAt(binID, 0, []byte{1, 4}))
	mustPatch(doc.BinInsertAt(binID, 1, []byte{2, 3}))
	mustPatch(doc.BinDeleteRange(binID, 0, 2))
	if got := doc.View(); !reflect.DeepEqual(got, []byte{3, 4}) {
		t.Errorf("bin: got %v", got)
	}

	arrID, _, _ := doc.SetRootArr()
	mustPatch(doc.Transaction(func(tx *Tx) error {
		if err := tx.ArrInsertAt(arrID, 0, []ID{tx.Con("a"), tx.Con("c")}); err != nil {
			return err
		}
		return tx.ArrInsertAt(arrID, 1, []ID{tx.Con("b")})
	}))
	mustPatch(doc.ArrDeleteRange(arrID, 0, 1))
	if got := doc.View(); !reflect.DeepEqual(got, []any{"b", "c"}) {
		t.Errorf("arr: got %v", got)
	}
}

func TestTransactionSeesItsOwnEdits(t *testing.T) {
	doc := NewDocument(MinSessionID)
	strID, _, _ := doc.SetRootStr()
	mustPatch(doc.StrInsertAt(strID, 0, "hello"))
	peer := doc.Fork(MinSessionID + 1)

	p := mustPatch(doc.Transaction(func(tx *Tx) error {
		return errors.Join(
			tx.StrInsertAt(strID, 5, " world"),
			tx.StrReplaceRange(strID, 0, 5, "bye"),
			tx.StrInsertAt(strID, 9, "!"),
			func() error { // a node created in the same transaction
				obj, str := tx.Obj(), tx.Str()
				tx.SetObj(obj, []ObjEntry{{Key: "s", Value: strID}, {Key: "new", Value: str}})
				tx.SetVal(ZeroID, obj)
				return errors.Join(tx.StrInsertAt(str, 0, "ac"), tx.StrInsertAt(str, 1, "b"), tx.ObjSet(obj, "n", 1))
			}(),
		)
	}))
	// strID is older than obj, so the object rejects it (LWW requires newer values).
	want := map[string]any{"new": "abc", "n": 1}
	if got := doc.View(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if got := doc.Model().Index.Get(strID).View(nil); got != "bye world!" {
		t.Errorf("got %q", got)
	}
	peer.ApplyPatch(p)
	if dumpModel(peer.Model()) != dumpModel(doc.Model()) {
		t.Error("peer diverged")
	}
}

func TestTransactionRollback(t *testing.T) {
	doc := NewDocument(MinSessionID)
	strID, _, _ := doc.SetRootStr()
	mustPatch(doc.StrInsertAt(strID, 0, "hello"))
	before, clock, tick := dumpModel(doc.Model()), *doc.Model().Clock, doc.Model().Tick

	boom := errors.New("boom")
	p, err := doc.Transaction(func(tx *Tx) error {
		tx.StrDeleteRange(strID, 0, 2)
		tx.StrInsertAt(strID, 1, "x")
		tx.Root(map[string]any{"a": 1})
		return boom
	})
	if p != nil || !errors.Is(err, boom) {
		t.Errorf("got %v, %v", p, err)
	}
	if p, err := doc.Transaction(func(*Tx) error { return nil }); p != nil || err != nil {
		t.Errorf("empty transaction: got %v, %v", p, err)
	}
	if dumpModel(doc.Model()) != before || *doc.Model().Clock != clock || doc.Model().Tick != tick {
		t.Error("rolled back transaction left traces")
	}

	// Going around the Tx would hand out the same IDs twice.
	_, err = doc.Transaction(func(tx *Tx) error {
		tx.Con(1)
		_, err := doc.StrInsertAt(strID, 0, "x")
		return err
	})
	if !errors.Is(err, ErrTxInterference) {
		t.Errorf("got %v", err)
	}
}

func TestServerDocument(t *testing.T) {
	doc := NewServerDocument(10)
	p := mustPatch(doc.SetRoot("x"))
	if p.ID != NewID(SessionServer, 10) {
		t.Errorf("got %v", p.ID)
	}
}

func TestJSONWithOptions(t *testing.T) {
	input := map[string]any{
		"id":    "case-1",
		"notes": "Grüße 😀",
		"empty": "",
		"score": 3.0,
		"meta":  map[string]any{"notes": "constant"},
		"items": []any{map[string]any{"text": "one"}},
	}
	doc := NewDocument(MinSessionID)
	mustPatch(doc.Transaction(func(tx *Tx) error {
		tx.SetVal(ZeroID, tx.JSONWithOptions(input, JSONOptions{Kind: func(path []any, _ any) NodeKind {
			switch fmt.Sprint(path) {
			case "[notes]", "[empty]", "[items 0 text]", "[score]":
				return KindStr
			case "[meta]":
				return KindCon
			case "[id]":
				return KindVal
			}
			return KindDefault
		}}))
		return nil
	}))
	if got := doc.View(); !reflect.DeepEqual(got, input) {
		t.Errorf("got %v", got)
	}
	idx := doc.Model().Index
	root := idx.Get(doc.Model().Root.Value).(*ObjNode)
	for key, want := range map[string]string{"notes": "str", "empty": "str", "score": "con", "meta": "con", "id": "val", "items": "arr"} {
		if got := idx.Get(root.Map[key]).NodeType(); got != want {
			t.Errorf("%s: got %s, want %s", key, got, want)
		}
	}
}

// 50 KB of Markdown, then 20,000 edits all over the place. ns/op is the cost of
// one edit, averaged over the whole session.
func BenchmarkScatteredEdits(b *testing.B) {
	text := strings.Repeat("## Heading\n\nSome *Markdown* with Grüßen and a [link](x).\n", 900)
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		rng := rand.New(rand.NewSource(1))
		doc := NewDocument(MinSessionID)
		strID, _, _ := doc.SetRootStr()
		mustPatch(doc.StrInsertAt(strID, 0, text))
		n := doc.Model().Index.Get(strID).(*StrNode)
		size := n.Len()
		b.StartTimer()
		const edits = 20000
		for e := 0; e < edits; e++ {
			var err error
			if rng.Intn(4) == 0 {
				_, err = doc.StrDeleteRange(strID, rng.Intn(size-3), 3)
				size -= 3
			} else {
				_, err = doc.StrInsertAt(strID, rng.Intn(size), "x")
				size++
			}
			if err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64((i+1)*edits), "ns/edit")
		b.ReportMetric(float64(len(n.Chunks)), "chunks")
	}
}

// Callers may use their slices again, before and after the patch is applied.
func TestPatchesDoNotShareMemoryWithCallers(t *testing.T) {
	doc := NewDocument(MinSessionID)
	binID, _, _ := doc.SetRootBin()
	buf := make([]byte, 2)
	mustPatch(doc.Transaction(func(tx *Tx) error {
		for i, s := range []string{"ab", "cd", "ef"} {
			copy(buf, s)
			if err := tx.BinInsertAt(binID, 2*i, buf); err != nil {
				return err
			}
		}
		return nil
	}))
	if got := string(doc.View().([]byte)); got != "abcdef" {
		t.Errorf("got %q", got)
	}

	arrID, _, _ := doc.SetRootArr()
	a, _, _ := doc.CreateCon("a")
	ids, spans := []ID{a}, []IDSpan{{ID: a, Length: 1}}
	entries, items := []ObjEntry{{Key: "a", Value: a}}, []VecEntry{{Index: 1, Value: a}}
	insert := mustPatch(doc.ArrInsert(arrID, arrID, ids))
	b := NewPatchBuilder(doc.Model().Clock)
	b.InsArr(arrID, arrID, ids)
	b.Del(arrID, spans)
	b.SetObj(arrID, entries)
	b.SetVec(arrID, items)
	p := b.Flush()
	want := p.Clone()
	ids[0], spans[0].Length, entries[0].Key, items[0].Index = ZeroID, 9, "b", 2
	if insert.Ops[0].ArrData[0] != a || !reflect.DeepEqual(p, want) {
		t.Errorf("patches changed: %v, %v", insert, p)
	}
}

func TestArrInsertAtRefusesOlderNodes(t *testing.T) {
	doc := NewDocument(MinSessionID)
	_, err := doc.Transaction(func(tx *Tx) error {
		older := tx.Con("x")
		arr := tx.Arr()
		tx.SetVal(ZeroID, arr)
		return tx.ArrInsertAt(arr, 0, []ID{older})
	})
	if !errors.Is(err, ErrNodeTooOld) || !IsUndefined(doc.View()) {
		t.Errorf("got %v, view %v", err, doc.View())
	}
}
