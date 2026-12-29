package history

import (
	"bytes"
	"maps"
	"math"
	"slices"
	"unicode/utf16"
	"unicode/utf8"

	crdt "github.com/robertjndw/go-json-crdt"
)

// Restore returns an edit that makes the document look like target, another
// version of it. Use it like any other edit:
//
//	patch, err := doc.Transaction(history.Restore(target))
//	commit, err := server.Edit(history.Restore(target), policy, persist)
//
// It changes as little as possible. Texts, objects and arrays that exist in both
// versions are edited in place rather than replaced, so that what others are
// typing at the same moment ends up in the restored document. Values that no
// longer exist are created again under new IDs, because a reference to an older
// node would lose against the current one.
//
// A node that was used in several places and has to be created again becomes a
// separate copy in each of them.
//
// The one thing that cannot be undone is the growth of a vec: elements beyond the
// target's length become undefined.
func Restore(target *crdt.Model) func(tx *crdt.Tx) error {
	return func(tx *crdt.Tx) error {
		if tx.Len() > 0 {
			return ErrTxNotEmpty
		}
		r := &restorer{tx: tx, now: tx.Model(), want: target, paired: make(map[crdt.ID]crdt.ID)}
		if id, ok := r.reconcile(r.now.Root.Value, target.Root.Value, crdt.Undefined{}, crdt.Undefined{}); ok {
			tx.SetVal(crdt.ZeroID, id)
		}
		return nil
	}
}

type restorer struct {
	tx        *crdt.Tx
	now, want *crdt.Model
	// Which node of the target a current node was turned into. If a node is used
	// in several places that differ in the target, only one of them can keep it.
	paired map[crdt.ID]crdt.ID
}

// lookup returns a node, or a constant for a reference that leads nowhere.
func lookup(m *crdt.Model, id crdt.ID, missing any) crdt.Node {
	if n := m.Index.Get(id); n != nil {
		return n
	}
	return &crdt.ConNode{Value: missing}
}

// reconcile edits a current node until it has the content of the wanted one. If
// this is impossible, it returns the ID of a new node to be used instead. The last
// two arguments are the values of references that lead nowhere.
func (r *restorer) reconcile(nowID, wantID crdt.ID, nowMissing, wantMissing any) (replacement crdt.ID, replace bool) {
	now, want := lookup(r.now, nowID, nowMissing), lookup(r.want, wantID, wantMissing)
	if a, ok := now.(*crdt.ConNode); ok {
		if b, ok := want.(*crdt.ConNode); ok && equalConstants(a.Value, b.Value) {
			return crdt.ZeroID, false
		}
		return r.copy(want), true
	}
	if now.NodeType() != want.NodeType() {
		return r.copy(want), true
	}
	if other, ok := r.paired[nowID]; ok {
		if other == wantID {
			return crdt.ZeroID, false
		}
		return r.copy(want), true
	}
	r.paired[nowID] = wantID

	switch now := now.(type) {
	case *crdt.ValNode:
		if id, ok := r.reconcile(now.Value, want.(*crdt.ValNode).Value, crdt.Undefined{}, crdt.Undefined{}); ok {
			r.tx.SetVal(nowID, id)
		}
	case *crdt.ObjNode:
		want := want.(*crdt.ObjNode)
		keys := slices.Collect(maps.Keys(now.Map))
		for key := range want.Map {
			if _, ok := now.Map[key]; !ok {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		var entries []crdt.ObjEntry
		for _, key := range keys {
			if id, ok := r.reconcile(now.Map[key], want.Map[key], crdt.Undefined{}, crdt.Undefined{}); ok {
				entries = append(entries, crdt.ObjEntry{Key: key, Value: id})
			}
		}
		if len(entries) > 0 {
			r.tx.SetObj(nowID, entries)
		}
	case *crdt.VecNode:
		want := want.(*crdt.VecNode)
		size, nowSize := vecLen(want), vecLen(now)
		var entries []crdt.VecEntry
		for i := range max(size, nowSize) {
			// A gap reads as null, but what is beyond the end does not exist.
			var nowMissing, wantMissing any
			if i >= nowSize {
				nowMissing = crdt.Undefined{}
			}
			if i >= size {
				wantMissing = crdt.Undefined{}
			}
			if id, ok := r.reconcile(now.Map[i], want.Map[i], nowMissing, wantMissing); ok {
				entries = append(entries, crdt.VecEntry{Index: i, Value: id})
			}
		}
		if len(entries) > 0 {
			r.tx.SetVec(nowID, entries)
		}
	case *crdt.StrNode:
		a, b := characters(now), characters(want.(*crdt.StrNode))
		matches := align(len(a), len(b),
			func(i int) crdt.ID { return a[i].first }, func(j int) crdt.ID { return b[j].first },
			func(i, j int) bool { return a[i].r == b[j].r })
		splices(matches, len(a), len(b), func(i, iEnd, j, jEnd int) {
			ref := nowID
			if i > 0 {
				ref = a[i-1].last
			}
			var gone []crdt.ID
			for _, c := range a[i:iEnd] {
				gone = append(gone, c.first)
				if c.last != c.first {
					gone = append(gone, c.last)
				}
			}
			r.del(nowID, gone)
			text := make([]rune, 0, jEnd-j)
			for _, c := range b[j:jEnd] {
				text = append(text, c.r)
			}
			r.tx.InsStr(nowID, ref, string(text))
		})
	case *crdt.BinNode:
		aIDs, a := elements(now.Chunks)
		bIDs, b := elements(want.(*crdt.BinNode).Chunks)
		matches := align(len(a), len(b),
			func(i int) crdt.ID { return aIDs[i] }, func(j int) crdt.ID { return bIDs[j] },
			func(i, j int) bool { return a[i] == b[j] })
		splices(matches, len(a), len(b), func(i, iEnd, j, jEnd int) {
			r.del(nowID, aIDs[i:iEnd])
			r.tx.InsBin(nowID, before(nowID, aIDs, i), b[j:jEnd])
		})
	case *crdt.ArrNode:
		aIDs, a := elements(now.Chunks)
		bIDs, b := elements(want.(*crdt.ArrNode).Chunks)
		matches := align(len(a), len(b),
			func(i int) crdt.ID { return aIDs[i] }, func(j int) crdt.ID { return bIDs[j] },
			func(i, j int) bool { return aIDs[i] == bIDs[j] || r.same(a[i], b[j], nil) })
		for _, m := range matches {
			if id, ok := r.reconcile(a[m[0]], b[m[1]], nil, nil); ok {
				r.tx.UpdArr(nowID, aIDs[m[0]], id)
			}
		}
		splices(matches, len(a), len(b), func(i, iEnd, j, jEnd int) {
			r.del(nowID, aIDs[i:iEnd])
			var items []crdt.ID
			for _, id := range b[j:jEnd] {
				items = append(items, r.copy(lookup(r.want, id, nil)))
			}
			r.tx.InsArr(nowID, before(nowID, aIDs, i), items)
		})
	}
	return crdt.ZeroID, false
}

func (r *restorer) del(node crdt.ID, ids []crdt.ID) {
	if len(ids) == 0 {
		return
	}
	spans := make([]crdt.IDSpan, len(ids))
	for i, id := range ids {
		spans[i] = crdt.IDSpan{ID: id, Length: 1}
	}
	r.tx.Del(node, crdt.NormalizeSpans(spans))
}

// copy creates a node of the target again, with everything below it. A reference
// is only valid if it points to a younger node, so parents are created first.
func (r *restorer) copy(n crdt.Node) crdt.ID {
	child := func(id crdt.ID, missing any) crdt.ID { return r.copy(lookup(r.want, id, missing)) }
	switch n := n.(type) {
	case *crdt.ValNode:
		id := r.tx.Val()
		r.tx.SetVal(id, child(n.Value, crdt.Undefined{}))
		return id
	case *crdt.ObjNode:
		id := r.tx.Obj()
		var entries []crdt.ObjEntry
		for _, key := range slices.Sorted(maps.Keys(n.Map)) {
			entries = append(entries, crdt.ObjEntry{Key: key, Value: child(n.Map[key], crdt.Undefined{})})
		}
		if len(entries) > 0 {
			r.tx.SetObj(id, entries)
		}
		return id
	case *crdt.VecNode:
		id := r.tx.Vec()
		var entries []crdt.VecEntry
		for _, i := range slices.Sorted(maps.Keys(n.Map)) {
			entries = append(entries, crdt.VecEntry{Index: i, Value: child(n.Map[i], nil)})
		}
		if len(entries) > 0 {
			r.tx.SetVec(id, entries)
		}
		return id
	case *crdt.StrNode:
		id := r.tx.Str()
		r.tx.InsStr(id, id, n.View(nil).(string))
		return id
	case *crdt.BinNode:
		id := r.tx.Bin()
		r.tx.InsBin(id, id, n.View(nil).([]byte))
		return id
	case *crdt.ArrNode:
		id := r.tx.Arr()
		var items []crdt.ID
		_, elems := elements(n.Chunks)
		for _, elem := range elems {
			items = append(items, child(elem, nil))
		}
		r.tx.InsArr(id, id, items)
		return id
	default:
		return r.tx.Con(n.(*crdt.ConNode).Value)
	}
}

// same reports whether a current node has the type and content of a wanted one.
func (r *restorer) same(nowID, wantID crdt.ID, missing any) bool {
	now, want := lookup(r.now, nowID, missing), lookup(r.want, wantID, missing)
	if now.NodeType() != want.NodeType() {
		return false
	}
	switch now := now.(type) {
	case *crdt.ValNode:
		return r.same(now.Value, want.(*crdt.ValNode).Value, crdt.Undefined{})
	case *crdt.ObjNode:
		want := want.(*crdt.ObjNode)
		for key := range now.Map {
			if !r.same(now.Map[key], want.Map[key], crdt.Undefined{}) {
				return false
			}
		}
		for key := range want.Map {
			if _, ok := now.Map[key]; !ok && !r.same(crdt.ZeroID, want.Map[key], crdt.Undefined{}) {
				return false
			}
		}
		return true
	case *crdt.VecNode:
		want := want.(*crdt.VecNode)
		size := vecLen(now)
		for i := range size {
			if !r.same(now.Map[i], want.Map[i], nil) {
				return false
			}
		}
		return size == vecLen(want)
	case *crdt.ArrNode:
		_, a := elements(now.Chunks)
		_, b := elements(want.(*crdt.ArrNode).Chunks)
		return slices.EqualFunc(a, b, func(a, b crdt.ID) bool { return r.same(a, b, nil) })
	case *crdt.BinNode:
		_, a := elements(now.Chunks)
		_, b := elements(want.(*crdt.BinNode).Chunks)
		return slices.Equal(a, b)
	case *crdt.StrNode:
		return now.View(nil) == want.View(nil)
	default:
		return equalConstants(now.(*crdt.ConNode).Value, want.(*crdt.ConNode).Value)
	}
}

// equalConstants ignores the type of numbers: a value that was written as an int
// is a float64 after it has been stored.
func equalConstants(a, b any) bool {
	switch x := a.(type) {
	case []any:
		y, ok := b.([]any)
		return ok && slices.EqualFunc(x, y, equalConstants)
	case map[string]any:
		y, ok := b.(map[string]any)
		return ok && maps.EqualFunc(x, y, equalConstants)
	case []byte:
		y, ok := b.([]byte)
		return ok && bytes.Equal(x, y)
	}
	return identical(canonical(a), canonical(b))
}

// identical is a == b, but false for types that cannot be compared, for example
// []string. Codecs do not support them, so they are not worth more effort: such a
// constant counts as changed.
func identical(a, b any) (equal bool) {
	defer func() { _ = recover() }()
	return a == b
}

type nan struct{}

// canonical returns the same value for all representations of a number, without
// rounding: an int64 if possible, else a uint64, else a float64.
func canonical(v any) any {
	switch v := v.(type) {
	case int:
		return int64(v)
	case int8:
		return int64(v)
	case int16:
		return int64(v)
	case int32:
		return int64(v)
	case uint:
		return canonical(uint64(v))
	case uint8:
		return int64(v)
	case uint16:
		return int64(v)
	case uint32:
		return int64(v)
	case uint64:
		if v <= math.MaxInt64 {
			return int64(v)
		}
	case float32:
		return canonical(float64(v))
	case float64:
		switch {
		case math.IsNaN(v):
			return nan{}
		case v != math.Trunc(v):
		case v >= -1<<63 && v < 1<<63:
			return int64(v)
		case v >= 1<<63 && v < 1<<64:
			return uint64(v)
		}
	}
	return v
}

func vecLen(n *crdt.VecNode) int {
	size := 0
	for i := range n.Map {
		size = max(size, i+1)
	}
	return size
}

// elements lists what is visible in a sequence.
func elements[E any](chunks []*crdt.RGAChunk[[]E]) (ids []crdt.ID, data []E) {
	for _, c := range chunks {
		if c.IsDeleted {
			continue
		}
		for i, e := range c.Data {
			ids = append(ids, c.ID.Tick(uint64(i)))
			data = append(data, e)
		}
	}
	return ids, data
}

// before returns the reference for inserting at an index.
func before(node crdt.ID, ids []crdt.ID, index int) crdt.ID {
	if index == 0 {
		return node
	}
	return ids[index-1]
}

// character is a visible character and the IDs of its one or two code units.
type character struct {
	r           rune
	first, last crdt.ID
}

func characters(n *crdt.StrNode) []character {
	units := 0
	for _, c := range n.Chunks {
		if !c.IsDeleted {
			units += c.Span
		}
	}
	out := make([]character, 0, units)
	for _, c := range n.Chunks {
		if c.IsDeleted {
			continue
		}
		unit := 0
		for i := 0; i < len(c.Data); {
			r, size := utf8.DecodeRuneInString(c.Data[i:])
			if r == utf8.RuneError && size == 1 && len(c.Data)-i >= 3 {
				// Half a surrogate pair, see crdt.RGAChunk.
				r, size = 0xD000|rune(c.Data[i+1]&0x3F)<<6|rune(c.Data[i+2]&0x3F), 3
			}
			i += size
			first := c.ID.Tick(uint64(unit))
			unit++
			if utf16.RuneLen(r) == 2 {
				unit++
			}
			char := character{r, first, c.ID.Tick(uint64(unit - 1))}
			if len(out) > 0 {
				last := &out[len(out)-1]
				if whole := utf16.DecodeRune(last.r, r); whole != utf8.RuneError {
					last.r, last.last = whole, char.last
					continue
				}
			}
			out = append(out, char)
		}
	}
	for i := range out {
		if utf16.IsSurrogate(out[i].r) {
			out[i].r = utf8.RuneError // like in the view
		}
	}
	return out
}
