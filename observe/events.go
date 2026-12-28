package observe

import (
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	crdt "github.com/robertjndw/go-json-crdt"
)

// EventKind tells which fields of an Event are set.
type EventKind int

const (
	// Set: the value at Path changed from Old to New. Undefined means that there
	// is no value, i.e. the key was added or deleted. Old and New can be equal, if
	// the same value was written again.
	Set EventKind = iota
	// TextSplice: in the string at Path, DeleteLen UTF-16 code units at Offset
	// were replaced by Text.
	TextSplice
	// BinSplice: in the binary value at Path, DeleteLen bytes at Offset were
	// replaced by Bytes.
	BinSplice
	// ArrSplice: in the array at Path, DeleteLen elements at Offset were
	// replaced by Items.
	ArrSplice
)

// Event is a change to the JSON view.
type Event struct {
	Kind   EventKind
	NodeID crdt.ID // the node that was modified
	Path   Path

	Old, New any // Set

	Offset, DeleteLen int // splices
	Text              string
	Bytes             []byte
	Items             []any
}

// slot is a place that holds a reference: a val node, a key or an element.
type slot struct {
	node  crdt.ID
	seg   PathSegment
	elem  crdt.ID // arr only
	paths []Path
	child crdt.ID
	old   any
}

// sequence is a str, bin or arr node before a patch.
type sequence struct {
	node  crdt.ID
	paths []Path
	diff  func() []Event
}

// Apply applies a patch to the model, updates the index and returns the changes
// to the JSON view.
//
// The events lead from the old view to the new one when they are applied in
// order: every path and offset is relative to the state that the previous events
// have produced. Nested changes come before changes to the containers around
// them. A node that is visible at several paths causes one event per path.
// Changes that are not visible, for instance to a replaced object, cause none.
func (x *PathIndex) Apply(p *crdt.Patch) ([]Event, error) {
	if p == nil {
		return nil, crdt.ErrNilPatch
	}
	slots, seqs, err := x.before(p)
	if err != nil {
		return nil, err
	}
	if err := x.model.Apply(p); err != nil {
		return nil, err
	}
	x.Update(p)

	// Replaced values.
	var sets []Event
	var replacements replacedPaths
	for _, s := range slots {
		if child, ok := x.child(s); ok && (child != s.child || s.node == s.child) {
			for _, path := range s.paths {
				sets = append(sets, Event{Kind: Set, NodeID: s.node, Path: path, Old: s.old, New: x.view(child)})
				replacements.add(s.node, path)
			}
		}
	}
	var out []Event
	for _, e := range sets {
		if replacements.cover(e.NodeID, e.Path) {
			continue
		}
		if n := len(e.Path); n > 0 && !e.Path[n-1].IsIndex && crdt.IsUndefined(e.Old) && crdt.IsUndefined(e.New) {
			continue // a key that did not exist was deleted
		}
		out = append(out, e)
	}
	for _, s := range seqs {
		splices := s.diff()
		for _, path := range s.paths {
			if replacements.cover(s.node, path) {
				continue
			}
			for _, e := range splices {
				e.NodeID, e.Path = s.node, path
				out = append(out, e)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Event) int { return len(b.Path) - len(a.Path) })
	return out, nil
}

// replacedPaths is a tree of the paths whose value was replaced.
type replacedPaths struct {
	replaced bool
	node     crdt.ID // the one with the lowest ID, if several nodes share the path
	next     map[PathSegment]*replacedPaths
}

func (r *replacedPaths) add(node crdt.ID, path Path) {
	for _, seg := range path {
		if r.next == nil {
			r.next = make(map[PathSegment]*replacedPaths)
		}
		if r.next[seg] == nil {
			r.next[seg] = &replacedPaths{}
		}
		r = r.next[seg]
	}
	if !r.replaced || node.LessThan(r.node) {
		r.replaced, r.node = true, node
	}
}

// cover reports whether a change is obsolete because of a replacement, which
// carries the complete new value: changes inside the old value, or made via a
// nested val node. A parent has the lower ID.
func (r *replacedPaths) cover(node crdt.ID, path Path) bool {
	for _, seg := range path {
		if r.replaced {
			return true
		}
		if r = r.next[seg]; r == nil {
			return false
		}
	}
	return r.replaced && r.node.LessThan(node)
}

// before records the visible state that the patch is about to change.
func (x *PathIndex) before(p *crdt.Patch) (slots []slot, seqs []sequence, err error) {
	type slotKey struct {
		node crdt.ID
		seg  PathSegment
	}
	r := x.resolver()
	seen := make(map[slotKey]bool)
	first := func(node crdt.ID, seg PathSegment) bool {
		key := slotKey{node, seg}
		if seen[key] {
			return false
		}
		seen[key] = true
		return true
	}
	addSlot := func(s slot, seg ...PathSegment) {
		if err != nil || !first(s.node, s.seg) {
			return
		}
		var above []Path
		if above, err = r.paths(s.node); err != nil || len(above) == 0 {
			return
		}
		for _, path := range above {
			s.paths = append(s.paths, path.with(seg...))
		}
		s.old = x.view(s.child)
		slots = append(slots, s)
	}

	for i := range p.Ops {
		op := &p.Ops[i]
		node := x.model.Index.Get(op.Node)
		if op.Op == crdt.OpInsVal && op.Node.IsZero() {
			node = x.model.Root
		}
		switch op.Op {
		case crdt.OpNop:
		case crdt.OpNewCon, crdt.OpNewVal, crdt.OpNewObj, crdt.OpNewVec, crdt.OpNewStr, crdt.OpNewBin, crdt.OpNewArr:
			// Something may refer to the node already. It then becomes visible
			// although no reference changes.
			if !x.model.Index.Has(op.ID) {
				addSlot(slot{node: op.ID, child: op.ID})
			}
		case crdt.OpInsVal:
			if n, ok := node.(*crdt.ValNode); ok {
				addSlot(slot{node: op.Node, child: n.Value})
			}
		case crdt.OpInsObj:
			if n, ok := node.(*crdt.ObjNode); ok {
				for _, e := range op.ObjEntries {
					addSlot(slot{node: op.Node, seg: Key(e.Key), child: n.Map[e.Key]}, Key(e.Key))
				}
			}
		case crdt.OpInsVec:
			if n, ok := node.(*crdt.VecNode); ok {
				for _, e := range op.VecEntries {
					addSlot(slot{node: op.Node, seg: Index(e.Index), child: n.Map[e.Index]}, Index(e.Index))
				}
			}
		case crdt.OpUpdArr:
			if index, child := x.element(op.Node, op.Ref); index != NewElement {
				addSlot(slot{node: op.Node, seg: Index(index), elem: op.Ref, child: child}, Index(index))
			}
		default: // ins_str, ins_bin, ins_arr, del
			if node == nil || !first(op.Node, Index(NewElement)) {
				continue
			}
			s := sequence{node: op.Node}
			if s.paths, err = r.paths(op.Node); err == nil && len(s.paths) > 0 {
				switch n := node.(type) {
				case *crdt.StrNode:
					old := snapshot(n.Chunks)
					s.diff = func() []Event { return diffStr(old, n) }
				case *crdt.BinNode:
					old := snapshot(n.Chunks)
					s.diff = func() []Event { return diffBin(old, n) }
				case *crdt.ArrNode:
					old := snapshot(n.Chunks)
					s.diff = func() []Event { return x.diffArr(old, n) }
				default:
					continue
				}
				seqs = append(seqs, s)
			}
		}
		if err != nil {
			return nil, nil, err
		}
	}
	return slots, seqs, nil
}

// child returns what a slot refers to now, or false if the slot is gone.
func (x *PathIndex) child(s slot) (crdt.ID, bool) {
	if s.node.IsZero() {
		return x.model.Root.Value, true
	}
	if s.node == s.child {
		return s.node, true // the slot is the node itself, see before
	}
	switch n := x.model.Index.Get(s.node).(type) {
	case *crdt.ValNode:
		return n.Value, true
	case *crdt.ObjNode:
		return n.Map[s.seg.Key], true
	case *crdt.VecNode:
		return n.Map[s.seg.Index], true
	case *crdt.ArrNode:
		index, child := x.element(s.node, s.elem)
		return child, index != NewElement
	}
	return crdt.ZeroID, false
}

func (x *PathIndex) view(id crdt.ID) any {
	if n := x.model.Index.Get(id); n != nil {
		return n.View(x.model.Index)
	}
	return crdt.Undefined{}
}

// snapshot copies the chunk list, which Model.Apply modifies in place.
func snapshot[T any](chunks []*crdt.RGAChunk[T]) []crdt.RGAChunk[T] {
	out := make([]crdt.RGAChunk[T], len(chunks))
	for i, c := range chunks {
		out[i] = *c
	}
	return out
}

type splice[T any] struct {
	offset, deleted int
	inserted        []T
}

// diffChunks compares two states of a sequence. Elements are never removed or
// reordered, so the old list is a subsequence of the new one and a single
// parallel walk finds all differences.
func diffChunks[T any](old []crdt.RGAChunk[T], now []*crdt.RGAChunk[T]) []splice[T] {
	var out []splice[T]
	open := false // whether the last splice ends at the current position
	current := func(offset int) *splice[T] {
		if !open {
			out = append(out, splice[T]{offset: offset})
			open = true
		}
		return &out[len(out)-1]
	}
	live := 0    // live elements passed so far
	skipped := 0 // elements of old[0] passed so far
	for _, c := range now {
		for i := 0; i < c.Span; {
			id, n := c.ID.Tick(uint64(i)), c.Span-i
			existed, wasLive := false, false
			if len(old) > 0 {
				next := old[0].ID.Tick(uint64(skipped))
				if next == id {
					existed, wasLive = true, !old[0].IsDeleted
					n = min(n, old[0].Span-skipped)
					if skipped += n; skipped == old[0].Span {
						old, skipped = old[1:], 0
					}
				} else if next.SessionID == id.SessionID && next.Seq > id.Seq {
					n = min(n, int(next.Seq-id.Seq))
				}
			}
			switch {
			case c.IsDeleted && wasLive:
				current(live).deleted += n
			case !c.IsDeleted && !existed:
				s := current(live)
				s.inserted = append(s.inserted, c.Slice(i, i+n))
				live += n
			case !c.IsDeleted:
				live += n
				open = false
			}
			i += n
		}
	}
	return out
}

func diffStr(old []crdt.RGAChunk[string], n *crdt.StrNode) []Event {
	// When an edit separates or reunites the halves of a surrogate pair, the
	// view also changes next to the edit. Compare the views of such strings.
	valid := true
	for _, c := range old {
		valid = valid && utf8.ValidString(c.Data)
	}
	for _, c := range n.Chunks {
		valid = valid && utf8.ValidString(c.Data)
	}
	splices := diffChunks(old, n.Chunks)
	if !valid && len(splices) > 0 {
		before := &crdt.StrNode{}
		for i := range old {
			before.Chunks = append(before.Chunks, &old[i])
		}
		return diffText(before.View(nil).(string), n.View(nil).(string))
	}
	var out []Event
	for _, s := range splices {
		out = append(out, Event{Kind: TextSplice, Offset: s.offset, DeleteLen: s.deleted, Text: strings.Join(s.inserted, "")})
	}
	return out
}

// diffText returns the change between two texts, without what they have in common
// at both ends. It never cuts a surrogate pair in half.
func diffText(old, now string) []Event {
	if old == now {
		return nil
	}
	offset := 0
	for len(old) > 0 && len(now) > 0 {
		a, size := utf8.DecodeRuneInString(old)
		if b, _ := utf8.DecodeRuneInString(now); a != b {
			break
		}
		old, now = old[size:], now[size:]
		offset += utf16.RuneLen(a)
	}
	for len(old) > 0 && len(now) > 0 {
		a, size := utf8.DecodeLastRuneInString(old)
		if b, _ := utf8.DecodeLastRuneInString(now); a != b {
			break
		}
		old, now = old[:len(old)-size], now[:len(now)-size]
	}
	deleted := 0
	for _, r := range old {
		deleted += utf16.RuneLen(r)
	}
	return []Event{{Kind: TextSplice, Offset: offset, DeleteLen: deleted, Text: now}}
}

func diffBin(old []crdt.RGAChunk[[]byte], n *crdt.BinNode) []Event {
	var out []Event
	for _, s := range diffChunks(old, n.Chunks) {
		out = append(out, Event{Kind: BinSplice, Offset: s.offset, DeleteLen: s.deleted, Bytes: slices.Concat(s.inserted...)})
	}
	return out
}

func (x *PathIndex) diffArr(old []crdt.RGAChunk[[]crdt.ID], n *crdt.ArrNode) []Event {
	var out []Event
	for _, s := range diffChunks(old, n.Chunks) {
		e := Event{Kind: ArrSplice, Offset: s.offset, DeleteLen: s.deleted}
		for _, ids := range s.inserted {
			for _, id := range ids {
				var item any // like ArrNode.View
				if x.model.Index.Has(id) {
					item = x.view(id)
				}
				e.Items = append(e.Items, item)
			}
		}
		out = append(out, e)
	}
	return out
}
