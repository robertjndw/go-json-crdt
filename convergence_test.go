package crdt

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

// ============================================================
// Randomized strong eventual consistency (SEC)
// ============================================================

// choices turns a byte string into a sequence of decisions, so that the same
// simulation can be driven by a seeded generator and by the Go fuzzer.
type choices struct{ data []byte }

func (c *choices) n(limit int) int {
	if len(c.data) == 0 || limit <= 1 {
		return 0
	}
	v := int(c.data[0])
	c.data = c.data[1:]
	if limit > 256 && len(c.data) > 0 {
		v = v<<8 | int(c.data[0])
		c.data = c.data[1:]
	}
	return v % limit
}

type simEntry struct {
	patch *Patch
	deps  []bool // log entries the author had applied
}

type simPeer struct {
	m    *Model
	seen []bool
}

type sim struct {
	c     *choices
	peers []*simPeer
	log   []simEntry // in creation order, which is a causal order
}

var simTexts = []string{"a", "bc", "hello", "ä", "ß€", "😀", "x😀y", "👍🏽", "\n"}

func sortedNodeIDs(m *Model) []ID {
	ids := make([]ID, 0, m.Index.Len())
	for id := range m.Index.Nodes() {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, ID.Compare)
	return ids
}

// chunkIDs flattens the element IDs of an RGA, tombstones included.
func chunkIDs[T any](chunks []*RGAChunk[T]) []ID {
	var ids []ID
	for _, c := range chunks {
		for i := 0; i < c.Span; i++ {
			ids = append(ids, c.ID.Tick(uint64(i)))
		}
	}
	return ids
}

func elementIDs(n Node) []ID {
	switch n := n.(type) {
	case *StrNode:
		return chunkIDs(n.Chunks)
	case *BinNode:
		return chunkIDs(n.Chunks)
	case *ArrNode:
		return chunkIDs(n.Chunks)
	}
	return nil
}

// edit creates one random patch on a peer.
func (s *sim) edit(p *simPeer) {
	c, b := s.c, NewPatchBuilder(p.m.Clock)
	nodes := sortedNodeIDs(p.m)
	pick := func() ID {
		if len(nodes) == 0 {
			return ZeroID
		}
		return nodes[c.n(len(nodes))]
	}
	link := func(child ID) {
		parent := pick()
		switch n := p.m.Index.Get(parent).(type) {
		case *ValNode:
			b.SetVal(parent, child)
		case *ObjNode:
			b.SetObj(parent, []ObjEntry{{Key: string(rune('a' + c.n(3))), Value: child}})
		case *VecNode:
			b.SetVec(parent, []VecEntry{{Index: c.n(3), Value: child}})
		case *ArrNode:
			ref := parent
			if ids := elementIDs(n); len(ids) > 0 && c.n(4) > 0 {
				ref = ids[c.n(len(ids))]
			}
			b.InsArr(parent, ref, []ID{child, child}[:1+c.n(2)])
		default:
			b.SetVal(ZeroID, child)
		}
	}

	for ops := 1 + c.n(3); ops > 0; ops-- {
		switch kind := c.n(16); kind {
		case 0:
			link(b.Obj())
		case 1:
			link(b.Arr())
		case 2:
			link(b.Vec())
		case 3:
			link(b.Val())
		case 4:
			link(b.Con(c.n(100)))
		case 5:
			id := b.Str()
			ref := b.InsStr(id, id, simTexts[c.n(len(simTexts))])
			b.InsStr(id, ref, simTexts[c.n(len(simTexts))])
			link(id)
		case 6:
			id := b.Bin()
			b.InsBin(id, id, []byte{1, 2, 3})
			link(id)
		case 7:
			if len(nodes) > 0 {
				link(pick()) // the same node in several places
			}
		default: // edit an existing sequence; the most interesting case
			var seqs []ID
			for _, id := range nodes {
				switch p.m.Index.Get(id).(type) {
				case *StrNode, *BinNode, *ArrNode:
					seqs = append(seqs, id)
				}
			}
			if len(seqs) == 0 {
				continue
			}
			id := seqs[c.n(len(seqs))]
			n := p.m.Index.Get(id)
			elems := elementIDs(n)
			ref := id
			if len(elems) > 0 && c.n(5) > 0 {
				ref = elems[c.n(len(elems))] // may be a tombstone or half a surrogate pair
			}
			if kind == 8 { // keep typing where this session stopped
				for _, e := range elems {
					if e.SessionID == p.m.Clock.SessionID && (ref.SessionID != e.SessionID || e.GreaterThan(ref)) {
						ref = e
					}
				}
			}
			if kind >= 12 && ref != id {
				// Delete everything between two elements of one session,
				// wherever those IDs ended up in the list.
				to := ref
				if e := elems[c.n(len(elems))]; e.SessionID == ref.SessionID {
					to = e
				}
				if to.LessThan(ref) {
					ref, to = to, ref
				}
				b.Del(id, []IDSpan{{ID: ref, Length: int(to.Seq-ref.Seq) + 1}})
				continue
			}
			switch n.(type) {
			case *StrNode:
				b.InsStr(id, ref, simTexts[c.n(len(simTexts))])
			case *BinNode:
				b.InsBin(id, ref, []byte{byte(c.n(256)), 7}[:1+c.n(2)])
			case *ArrNode:
				if ref != id && c.n(2) == 0 {
					b.UpdArr(id, ref, b.Con(c.n(100)))
				} else {
					b.InsArr(id, ref, []ID{b.Con(c.n(100)), b.Con("e")})
				}
			}
		}
	}

	patch := b.Flush()
	if patch == nil {
		return
	}
	s.log = append(s.log, simEntry{patch: patch, deps: slices.Clone(p.seen)})
	p.apply(s, len(s.log)-1)
}

func (p *simPeer) apply(s *sim, i int) {
	if err := p.m.Apply(s.log[i].patch); err != nil {
		panic(err)
	}
	for len(p.seen) <= i {
		p.seen = append(p.seen, false)
	}
	p.seen[i] = true
}

// deliver hands a peer one random patch whose dependencies it has, or a
// duplicate of one it already applied. It reports whether any patch is missing.
func (s *sim) deliver(p *simPeer) bool {
	var ready, done []int
	for i, e := range s.log {
		if i < len(p.seen) && p.seen[i] {
			done = append(done, i)
			continue
		}
		ok := true
		for j, dep := range e.deps {
			ok = ok && (!dep || j < len(p.seen) && p.seen[j])
		}
		if ok {
			ready = append(ready, i)
		}
	}
	if len(done) > 0 && s.c.n(4) == 0 {
		p.apply(s, done[s.c.n(len(done))])
	}
	if len(ready) == 0 {
		return false
	}
	p.apply(s, ready[s.c.n(len(ready))])
	return true
}

// dumpModel renders the complete CRDT state, unreachable nodes included.
func dumpModel(m *Model) string {
	var b strings.Builder
	fmt.Fprintf(&b, "root=%v\n", m.Root.Value)
	for _, id := range sortedNodeIDs(m) {
		switch n := m.Index.Get(id).(type) {
		case *StrNode:
			fmt.Fprintf(&b, "%v str", id)
			dumpChunks(&b, n.Chunks)
		case *BinNode:
			fmt.Fprintf(&b, "%v bin", id)
			dumpChunks(&b, n.Chunks)
		case *ArrNode:
			fmt.Fprintf(&b, "%v arr", id)
			dumpChunks(&b, n.Chunks)
		default:
			fmt.Fprintf(&b, "%v %s %v", id, n.NodeType(), n)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func dumpChunks[T any](b *strings.Builder, chunks []*RGAChunk[T]) {
	for _, c := range chunks {
		fmt.Fprintf(b, " {%v+%d %v %q}", c.ID, c.Span, c.IsDeleted, fmt.Sprint(c.Data))
	}
}

// --- reference RGA: one element at a time, transcribed from the spec ---

type refElem struct {
	id      ID
	deleted bool
	value   any
}

type refRGA map[ID][]refElem

func (r refRGA) insert(node, ref, id ID, values []any) {
	for i, v := range values {
		list, elem, cursor := r[node], id.Tick(uint64(i)), 0
		if ref != node {
			cursor = slices.IndexFunc(list, func(e refElem) bool { return e.id == ref }) + 1
		}
		for cursor < len(list) && list[cursor].id.GreaterThan(elem) {
			cursor++
		}
		if cursor == len(list) || list[cursor].id != elem {
			r[node] = slices.Insert(list, cursor, refElem{id: elem, value: v})
		}
		ref = elem
	}
}

func (r refRGA) apply(p *Patch) {
	for _, op := range p.Ops {
		var values []any
		switch op.Op {
		case OpInsStr:
			for _, u := range utf16.Encode([]rune(op.StrData)) {
				values = append(values, u)
			}
		case OpInsBin:
			for _, v := range op.BinData {
				values = append(values, v)
			}
		case OpInsArr:
			for _, v := range op.ArrData {
				if v.GreaterThan(op.Node) {
					values = append(values, v)
				}
			}
		}
		r.insert(op.Node, op.Ref, op.ID, values)
		for i, e := range r[op.Node] {
			for _, s := range op.Spans {
				if e.id.SessionID == s.ID.SessionID && e.id.Seq >= s.ID.Seq && e.id.Seq < s.ID.Seq+uint64(s.Length) {
					r[op.Node][i].deleted = true
				}
			}
			if op.Op == OpUpdArr && e.id == op.Ref && op.UpdArrID.GreaterThan(e.value.(ID)) {
				r[op.Node][i].value = op.UpdArrID
			}
		}
	}
}

// refElems converts a node to the reference representation.
func refElems(n Node) []refElem {
	var out []refElem
	add := func(id ID, span int, deleted bool, unit func(int) any) {
		for i := 0; i < span; i++ {
			e := refElem{id: id.Tick(uint64(i)), deleted: deleted}
			if !deleted {
				e.value = unit(i)
			}
			out = append(out, e)
		}
	}
	switch n := n.(type) {
	case *StrNode:
		for _, c := range n.Chunks {
			var units []uint16
			for i := 0; i < len(c.Data); {
				size, _ := utf16Width(c.Data[i:])
				if half := surrogateAt(c.Data[i:]); half != 0 {
					units = append(units, uint16(half))
				} else {
					units = append(units, utf16.Encode([]rune(c.Data[i:i+size]))...)
				}
				i += size
			}
			add(c.ID, c.Span, c.IsDeleted, func(i int) any { return units[i] })
		}
	case *BinNode:
		for _, c := range n.Chunks {
			add(c.ID, c.Span, c.IsDeleted, func(i int) any { return c.Data[i] })
		}
	case *ArrNode:
		for _, c := range n.Chunks {
			add(c.ID, c.Span, c.IsDeleted, func(i int) any { return c.Data[i] })
		}
	}
	return out
}

func checkConvergence(t *testing.T, data []byte) {
	t.Helper()
	s := &sim{c: &choices{data: data}}
	for i := 3 + s.c.n(3); i > 0; i-- {
		s.peers = append(s.peers, &simPeer{m: NewModel(MinSessionID + uint64(i))})
	}
	for len(s.c.data) > 0 && len(s.log) < 200 {
		p := s.peers[s.c.n(len(s.peers))]
		if s.c.n(3) == 0 {
			s.edit(p)
		} else {
			s.deliver(p)
		}
	}
	// Quiescence. Reuse the input to keep shuffling the remaining deliveries.
	s.c.data = slices.Clone(data)
	for _, p := range s.peers {
		for s.deliver(p) {
		}
	}

	want := s.peers[0].m
	wantDump, wantView := dumpModel(want), want.View()
	for _, p := range s.peers[1:] {
		if got := dumpModel(p.m); got != wantDump {
			t.Fatalf("state diverged\n--- session %d\n%s--- session %d\n%s", want.Clock.SessionID, wantDump, p.m.Clock.SessionID, got)
		}
		if got := p.m.View(); !reflect.DeepEqual(got, wantView) {
			t.Fatalf("view diverged: %v vs %v", wantView, got)
		}
	}

	ref := refRGA{}
	for _, e := range s.log {
		ref.apply(e.patch)
	}
	for id, wantElems := range ref {
		if len(wantElems) == 0 {
			continue
		}
		for i := range wantElems {
			if wantElems[i].deleted {
				wantElems[i].value = nil
			}
		}
		if got := refElems(want.Index.Get(id)); !reflect.DeepEqual(got, wantElems) {
			t.Fatalf("node %v differs from the reference RGA\ngot  %v\nwant %v", id, got, wantElems)
		}
	}

	// A snapshot restored under another session is the same document.
	raw, err := MarshalModelVerbose(want)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := UnmarshalModelVerbose(raw, MinSessionID+99)
	if err != nil {
		t.Fatal(err)
	}
	if got := dumpModel(restored); got != wantDump {
		t.Fatalf("snapshot round trip changed the state\ngot  %s\nwant %s", got, wantDump)
	}
}

func TestConvergenceRandom(t *testing.T) {
	runs := 2000
	if testing.Short() {
		runs = 200
	}
	for seed := 0; seed < runs; seed++ {
		rng := rand.New(rand.NewSource(int64(seed)))
		data := make([]byte, 50+rng.Intn(1500))
		rng.Read(data)
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			if seed%2 == 1 { // cut texts into tiny blocks
				defer func(old uint64) { textBlockLen = old }(textBlockLen)
				textBlockLen = 4
			}
			checkConvergence(t, data)
		})
	}
}

func FuzzConvergence(f *testing.F) {
	for seed := int64(0); seed < 8; seed++ {
		data := make([]byte, 400)
		rand.New(rand.NewSource(seed)).Read(data)
		f.Add(data)
	}
	f.Fuzz(checkConvergence)
}

// ============================================================
// Regression tests for the individual defects
// ============================================================

func mustPatch(p *Patch, err error) *Patch {
	if err != nil {
		panic(err)
	}
	return p
}

// The lengths of the spans add up to 1<<64, which overflows to 0.
func TestDeleteHugeSpans(t *testing.T) {
	doc := NewDocument(MinSessionID)
	strID, _, _ := doc.SetRootStr()
	p, _ := doc.StrInsertAt(strID, 0, "abcd")
	spans := []IDSpan{{ID: p.ID.Tick(1), Length: 2}}
	for i := range uint64(2) {
		spans = append(spans, IDSpan{ID: NewID(MinSessionID+1+i, 1), Length: math.MaxInt})
	}
	if err := doc.ApplyPatch(NewPatch(NewID(MinSessionID+9, 100), []Operation{DelOp(strID, spans)})); err != nil {
		t.Fatal(err)
	}
	if got := doc.View(); got != "ad" {
		t.Errorf("got %q", got)
	}

	at := func(seq uint64, length int) IDSpan { return IDSpan{ID: NewID(MinSessionID, seq), Length: length} }
	for name, tc := range map[string]struct{ in, want []IDSpan }{
		"adjacent":    {[]IDSpan{at(5, 2), at(1, 4)}, []IDSpan{at(1, 6)}},
		"overlapping": {[]IDSpan{at(1, 4), at(3, 4)}, []IDSpan{at(1, 6)}},
		"contained":   {[]IDSpan{at(1, 9), at(3, 4)}, []IDSpan{at(1, 9)}},
		"apart":       {[]IDSpan{at(1, 1), at(3, 1), at(9, 0)}, []IDSpan{at(1, 1), at(3, 1)}},
		"too long":    {[]IDSpan{at(1, math.MaxInt), at(5, math.MaxInt)}, []IDSpan{at(1, math.MaxInt), at(1+math.MaxInt, 4)}},
	} {
		if got := NormalizeSpans(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestDeleteSpanOutOfSequenceOrder(t *testing.T) {
	doc := NewDocument(MinSessionID)
	strID, _, _ := doc.SetRootStr()
	first := mustPatch(doc.StrInsert(strID, strID, "abcd"))
	mustPatch(doc.StrInsert(strID, strID, "WX")) // later IDs, earlier position

	mustPatch(doc.StrDelete(strID, []IDSpan{{ID: first.ID, Length: 6}}))
	if got := doc.View(); got != "" {
		t.Errorf("expected everything to be deleted, got %q", got)
	}
}

func TestDuplicateInsertLeavesChunksAlone(t *testing.T) {
	doc := NewDocument(MinSessionID)
	strID, _, _ := doc.SetRootStr()
	first := mustPatch(doc.StrInsert(strID, strID, "ab"))
	second := mustPatch(doc.StrInsert(strID, first.ID.Tick(1), "cd"))
	doc.ApplyPatch(second)
	doc.ApplyPatch(first)

	n := doc.Model().Index.Get(strID).(*StrNode)
	if len(n.Chunks) != 1 || n.Chunks[0].Data != "abcd" {
		t.Errorf("expected a single chunk, got %s", dumpModel(doc.Model()))
	}
}

// b inserts after "a" without knowing that a's author went on typing.
func TestInsertSkippingChunkTailKeepsItWhole(t *testing.T) {
	a := NewDocument(MinSessionID + 1)
	strID, _, _ := a.SetRootStr()
	first := mustPatch(a.StrInsert(strID, strID, "a"))
	b := a.Fork(MinSessionID)
	mustPatch(a.StrInsert(strID, first.ID, "bc"))
	a.ApplyPatch(mustPatch(b.StrInsert(strID, first.ID, "X")))

	n := a.Model().Index.Get(strID).(*StrNode)
	if a.View() != "abcX" || len(n.Chunks) != 2 {
		t.Errorf("got %q in %d chunks", a.View(), len(n.Chunks))
	}
}

func TestTypingCoalescesChunks(t *testing.T) {
	doc := NewDocument(MinSessionID)
	strID, _, _ := doc.SetRootStr()
	ref := strID
	for i := 0; i < 100; i++ {
		ref = mustPatch(doc.StrInsert(strID, ref, "x")).ID
	}
	if n := doc.Model().Index.Get(strID).(*StrNode); len(n.Chunks) != 1 || n.Len() != 100 {
		t.Errorf("expected 1 chunk of 100, got %d chunks, len %d", len(n.Chunks), n.Len())
	}
}

func TestLongTextIsKeptInBlocks(t *testing.T) {
	doc := NewDocument(MinSessionID)
	strID, _, _ := doc.SetRootStr()
	mustPatch(doc.StrInsert(strID, strID, "x"+strings.Repeat("😀", 10_000))) // a pair across every boundary
	last := NewID(MinSessionID, doc.Model().Clock.Seq-1)
	want := doc.View().(string)
	for range 5000 {
		last = mustPatch(doc.StrInsert(strID, last, "y")).ID
		want += "y"
	}
	n := doc.Model().Index.Get(strID).(*StrNode)
	for _, c := range n.Chunks {
		if c.Span > int(textBlockLen)+1 || !utf8.ValidString(c.Data) {
			t.Errorf("chunk %v: span %d, valid %v", c.ID, c.Span, utf8.ValidString(c.Data))
		}
	}
	if len(n.Chunks) > 8 || doc.View() != want {
		t.Errorf("%d chunks, right text: %v", len(n.Chunks), doc.View() == want)
	}
}

func TestSurrogatePairSplitAndRejoin(t *testing.T) {
	const half = string(utf8.RuneError)
	doc := NewDocument(MinSessionID)
	strID, _, _ := doc.SetRootStr()
	hi := mustPatch(doc.StrInsert(strID, strID, "a😀b")).ID.Tick(1)

	mid := mustPatch(doc.StrInsert(strID, hi, "-"))
	if got := doc.View(); got != "a"+half+"-"+half+"b" {
		t.Errorf("split pair: got %q", got)
	}
	mustPatch(doc.StrDelete(strID, []IDSpan{{ID: mid.ID, Length: 1}}))
	if got := doc.View(); got != "a😀b" {
		t.Errorf("rejoined pair: got %q", got)
	}
	mustPatch(doc.StrDelete(strID, []IDSpan{{ID: hi.Tick(1), Length: 1}}))
	if got := doc.View(); got != "a"+half+"b" {
		t.Errorf("half deleted: got %q", got)
	}
}

// Bytes that are not UTF-8 must occupy as many IDs as the operation claims.
func TestInvalidUTF8KeepsSpanAndContentInSync(t *testing.T) {
	doc := NewDocument(MinSessionID)
	strID, _, _ := doc.SetRootStr()
	p := mustPatch(doc.StrInsert(strID, strID, "a\xED\xA0\x80b"))
	if n := doc.Model().Index.Get(strID).(*StrNode); n.Len() != p.TotalSpan() || p.TotalSpan() != 5 {
		t.Errorf("%d elements for a span of %d", n.Len(), p.TotalSpan())
	}
}

func TestConcurrentArrUpdateConverges(t *testing.T) {
	a := NewDocument(MinSessionID)
	arrID, _, _ := a.SetRootArr()
	conID, _, _ := a.CreateCon("old")
	ins := mustPatch(a.ArrInsert(arrID, arrID, []ID{conID}))
	b := a.Fork(MinSessionID + 1)

	idA, newA, _ := a.CreateCon("A")
	updA := mustPatch(a.ArrUpdate(arrID, ins.ID, idA))
	idB, newB, _ := b.CreateCon("B")
	updB := mustPatch(b.ArrUpdate(arrID, ins.ID, idB))
	a.ApplyPatch(newB)
	a.ApplyPatch(updB)
	b.ApplyPatch(newA)
	b.ApplyPatch(updA)
	if !reflect.DeepEqual(a.View(), b.View()) || !reflect.DeepEqual(a.View(), []any{"B"}) {
		t.Errorf("diverged: %v vs %v", a.View(), b.View())
	}
}

// References that would be ignored, or could never be replaced again.
func TestUselessReferencesAreErrors(t *testing.T) {
	doc := NewDocument(MinSessionID)
	old, _, _ := doc.CreateCon("old")
	objID, _, _ := doc.CreateObj()
	vecID, _, _ := doc.CreateVec()
	arrID, _, _ := doc.SetRootArr()
	first, _, _ := doc.CreateCon("first")
	second, _, _ := doc.CreateCon("second")
	elem := mustPatch(doc.ArrInsert(arrID, arrID, []ID{second})).ID
	mustPatch(doc.ObjSetNode(objID, "a", second))
	mustPatch(doc.VecSetNode(vecID, 0, second))
	missing := NewID(MinSessionID, 1<<40)

	for name, set := range map[string]func(ID) (*Patch, error){
		"ArrUpdate":  func(id ID) (*Patch, error) { return doc.ArrUpdate(arrID, elem, id) },
		"ObjSetNode": func(id ID) (*Patch, error) { return doc.ObjSetNode(objID, "a", id) },
		"VecSetNode": func(id ID) (*Patch, error) { return doc.VecSetNode(vecID, 0, id) },
	} {
		for id, want := range map[ID]error{old: ErrNodeTooOld, first: ErrNodeTooOld, missing: ErrNodeNotFound, second: nil} {
			if _, err := set(id); !errors.Is(err, want) {
				t.Errorf("%s(%v): got %v, want %v", name, id, err, want)
			}
		}
	}
	for id, want := range map[ID]error{old: ErrNodeTooOld, missing: ErrNodeNotFound} {
		if _, err := doc.ArrInsert(arrID, arrID, []ID{first, id}); !errors.Is(err, want) {
			t.Errorf("ArrInsert(%v): got %v, want %v", id, err, want)
		}
	}
	if got := doc.View(); !reflect.DeepEqual(got, []any{"second"}) {
		t.Errorf("got %v", got)
	}
}

// The spec removes invalid elements from the list before numbering it.
func TestInsArrFiltersBeforeNumbering(t *testing.T) {
	m := NewModel(MinSessionID)
	b := NewPatchBuilder(m.Clock)
	old := b.Con("older than the array")
	arr := b.Arr()
	b.SetVal(ZeroID, arr)
	x, y := b.Con("x"), b.Con("y")
	first := b.InsArr(arr, arr, []ID{old, x, y})
	b.Del(arr, []IDSpan{{ID: first, Length: 1}})
	if err := m.Apply(b.Flush()); err != nil {
		t.Fatal(err)
	}
	if got := m.View(); !reflect.DeepEqual(got, []any{"y"}) {
		t.Errorf("got %v", got)
	}
}

func TestApplyRejectsInvalidPatchUntouched(t *testing.T) {
	m := NewModel(MinSessionID)
	if err := m.Apply(nil); err == nil {
		t.Error("nil patch must fail")
	}
	other := MinSessionID + uint64(1)
	bad := NewPatch(NewID(other, 5), []Operation{NewConOp(1), InsValOp(ZeroID, NewID(other, 5)), {Op: 99}})
	if err := m.Apply(bad); err == nil {
		t.Error("unknown opcode must fail")
	}
	if m.Index.Len() != 0 || m.Clock.Seq != 1 || len(m.Peers) != 0 || m.Tick != 0 || !IsUndefined(m.View()) {
		t.Error("a failed patch must leave the model untouched")
	}
}

func TestBuilderEmptyInsertConsumesNoIDs(t *testing.T) {
	b := NewPatchBuilder(NewClock(MinSessionID))
	str := b.Str()
	if ref := b.InsStr(str, str, ""); ref != str {
		t.Errorf("expected ref back, got %v", ref)
	}
	b.SetVal(ZeroID, str)
	p := b.Flush()
	if again := NewPatch(p.ID, p.Ops); !reflect.DeepEqual(p, again) {
		t.Errorf("IDs do not match the operation spans: %v vs %v", p, again)
	}
}

func TestDecodeModelKeepsEncoderAsPeer(t *testing.T) {
	doc := NewDocument(MinSessionID)
	peer := NewDocument(MinSessionID + 1)
	peer.ApplyPatch(mustPatch(doc.SetRoot("y"))) // IDs 1-2
	mustPatch(peer.SetRoot("z"))                 // IDs 3-4
	raw, _ := MarshalModelVerbose(peer.Model())

	m, err := UnmarshalModelVerbose(raw, MinSessionID+2)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uint64]uint64{MinSessionID: 2, MinSessionID + 1: 4}
	if !reflect.DeepEqual(m.Peers, want) || m.Clock.Seq != 5 {
		t.Errorf("peers %v, clock %d", m.Peers, m.Clock.Seq)
	}

	// The encoder itself comes back: it is not its own peer.
	m, _ = UnmarshalModelVerbose(raw, MinSessionID+1)
	if len(m.Peers) != 1 || m.Clock.Seq != 5 {
		t.Errorf("peers %v, clock %d", m.Peers, m.Clock.Seq)
	}
	if m, err := UnmarshalModelVerbose(raw, SessionServer); err != nil || m.Clock.SessionID != SessionServer {
		t.Errorf("server session: %v", err)
	}
	if _, err := UnmarshalModelVerbose(raw, 7); err == nil {
		t.Error("reserved session must be rejected")
	}
}

// ============================================================
// Benchmarks
// ============================================================

// The specification lets the root of an empty document point to con 0.0.
func TestVerboseDecoderAcceptsVirtualConstant(t *testing.T) {
	for _, value := range []string{`{"type":"con","id":[0,0]}`, `[0,0]`} {
		m, err := UnmarshalModelVerbose([]byte(`{"time":[[65536,1]],"root":{"type":"val","id":[0,0],"value":`+value+`}}`), MinSessionID)
		if err != nil || !IsUndefined(m.View()) || m.Index.Len() != 0 {
			t.Errorf("%s: got %v", value, err)
		}
	}
}

func TestVerboseDecoderRejectsInvalidModels(t *testing.T) {
	for name, node := range map[string]string{
		"cycle":            `{"type":"val","id":[65536,1],"value":[65536,1]}`,
		"older child":      `{"type":"obj","id":[65536,5],"map":{"a":{"type":"con","id":[65536,4],"value":1}}}`,
		"object 0.0":       `{"type":"obj","id":[0,0],"map":{"a":[0,0]}}`,
		"negative span":    `{"type":"str","id":[65536,1],"chunks":[{"id":[65536,2],"span":-1}]}`,
		"negative index":   `{"type":"vec","id":[65536,1],"entries":[[-1,[65536,2]]]}`,
		"index beyond 255": `{"type":"vec","id":[65536,1],"entries":[[256,[65536,2]]]}`,
	} {
		doc := `{"time":[[65536,9]],"root":{"type":"val","id":[0,0],"value":` + node + `}}`
		if m, err := UnmarshalModelVerbose([]byte(doc), MinSessionID); err == nil {
			t.Errorf("%s: accepted as %v", name, m.Root)
		}
	}
}

// ns/op must not depend on the number of nodes in the document.
func BenchmarkModelApply(b *testing.B) {
	for _, size := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("nodes=%d", size), func(b *testing.B) {
			doc := NewDocument(MinSessionID)
			builder := NewPatchBuilder(doc.Model().Clock)
			obj := map[string]any{}
			for i := 0; i < size; i++ {
				obj[fmt.Sprint(i)] = i
			}
			objID := builder.Root(obj)
			doc.ApplyPatch(builder.Flush())
			peer := doc.Fork(MinSessionID + 1)
			patches := make([]*Patch, b.N) // a patch that was applied before is cheaper
			for i := range patches {
				patches[i] = mustPatch(peer.ObjSet(objID, "0", "x"))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for _, patch := range patches {
				doc.ApplyPatch(patch)
			}
		})
	}
}

// Typing at the end of a text must not copy all of it.
func BenchmarkAppendToText(b *testing.B) {
	for _, size := range []int{1000, 100_000, 1_000_000} {
		b.Run(fmt.Sprintf("size=%d", size), func(b *testing.B) {
			doc := NewDocument(MinSessionID)
			strID, _, _ := doc.SetRootStr()
			ref := mustPatch(doc.StrInsert(strID, strID, strings.Repeat("x", size))).ID.Tick(uint64(size - 1))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ref = mustPatch(doc.StrInsert(strID, ref, "y")).ID
			}
		})
	}
}
