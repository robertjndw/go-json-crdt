package sync

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	crdt "github.com/robertjndw/go-json-crdt"
)

// ErrMissingDependency is returned for a patch that refers to nodes or elements
// that do not exist yet. Model.Apply would silently skip such operations. The
// patch can be applied once the patches it builds on have arrived.
var ErrMissingDependency = errors.New("sync: patch depends on a patch that has not arrived")

// ErrBufferFull is returned when a CausalBuffer reaches its limit.
var ErrBufferFull = errors.New("sync: too many patches waiting for their dependencies")

// CheckDependencies returns ErrMissingDependency unless everything the patch
// refers to exists in the model or is created by the patch itself.
func CheckDependencies(m *crdt.Model, p *crdt.Patch) error {
	created := make(map[crdt.ID]bool)
	inserted := make(map[crdt.ID][]crdt.IDSpan)

	needNode := func(id crdt.ID) error {
		if created[id] || m.Index.Has(id) {
			return nil
		}
		return fmt.Errorf("%w: node %v", ErrMissingDependency, id)
	}
	// Reading all chunks of a node for every operation would take too long.
	existing := make(map[crdt.ID][]crdt.IDSpan)
	lookups := make(map[crdt.ID]int)
	needElements := func(node crdt.ID, spans ...crdt.IDSpan) error {
		want := crdt.NormalizeSpans(spans)
		missing := 0
		for _, s := range want {
			missing += s.Length - covered(s, inserted[node])
		}
		if missing == 0 {
			return nil
		}
		var chunks chunkList
		switch n := m.Index.Get(node).(type) {
		case nil: // created by this patch
		case *crdt.StrNode:
			chunks = chunksOf(n.Chunks)
		case *crdt.BinNode:
			chunks = chunksOf(n.Chunks)
		case *crdt.ArrNode:
			chunks = chunksOf(n.Chunks)
		default:
			return nil // not a sequence: the operation has no effect anywhere
		}
		if lookups[node]++; lookups[node] <= 4 {
			chunks(func(s crdt.IDSpan) { missing -= covered(s, want) })
		} else {
			if existing[node] == nil && chunks != nil {
				var all []crdt.IDSpan
				chunks(func(s crdt.IDSpan) { all = append(all, s) })
				existing[node] = crdt.NormalizeSpans(all)
			}
			for _, s := range want {
				missing -= covered(s, existing[node])
			}
		}
		if missing > 0 {
			return fmt.Errorf("%w: %d elements of %v", ErrMissingDependency, missing, node)
		}
		return nil
	}

	for i := range p.Ops {
		op := &p.Ops[i]
		if op.Op <= crdt.OpNewArr {
			created[op.ID] = true
			continue
		}
		if op.Op == crdt.OpNop {
			continue
		}
		if op.Op != crdt.OpInsVal || !op.Node.IsZero() {
			if err := needNode(op.Node); err != nil {
				return err
			}
		}
		var nodes []crdt.ID
		var elements []crdt.IDSpan
		switch op.Op {
		case crdt.OpInsVal:
			nodes = []crdt.ID{op.InsValID}
		case crdt.OpInsObj:
			for _, e := range op.ObjEntries {
				nodes = append(nodes, e.Value)
			}
		case crdt.OpInsVec:
			for _, e := range op.VecEntries {
				nodes = append(nodes, e.Value)
			}
		case crdt.OpInsStr, crdt.OpInsBin, crdt.OpInsArr:
			nodes = op.ArrData
			if op.Ref != op.Node {
				elements = []crdt.IDSpan{{ID: op.Ref, Length: 1}}
			}
		case crdt.OpUpdArr:
			nodes = []crdt.ID{op.UpdArrID}
			elements = []crdt.IDSpan{{ID: op.Ref, Length: 1}}
		case crdt.OpDel:
			elements = op.Spans
		}
		for _, id := range nodes {
			if err := needNode(id); err != nil {
				return err
			}
		}
		if len(elements) > 0 {
			if err := needElements(op.Node, elements...); err != nil {
				return err
			}
		}
		if span := op.Span(); op.Op >= crdt.OpInsStr && op.Op <= crdt.OpInsArr && span > 0 {
			inserted[op.Node] = append(inserted[op.Node], crdt.IDSpan{ID: op.ID, Length: span})
		}
	}
	return nil
}

// overlap returns the number of IDs that two spans have in common.
func overlap(a, b crdt.IDSpan) int {
	if a.ID.SessionID != b.ID.SessionID || a.Length <= 0 || b.Length <= 0 {
		return 0
	}
	start := max(a.ID.Seq, b.ID.Seq)
	end := min(a.ID.Seq+uint64(a.Length), b.ID.Seq+uint64(b.Length))
	if start >= end {
		return 0
	}
	return int(end - start)
}

// covered returns how many IDs of s are in spans, which must be sorted by session
// and sequence number, and not overlap.
func covered(s crdt.IDSpan, spans []crdt.IDSpan) int {
	// First span that ends after s starts.
	i, _ := slices.BinarySearchFunc(spans, s, func(a, s crdt.IDSpan) int {
		if a.ID.SessionID != s.ID.SessionID {
			return cmp.Compare(a.ID.SessionID, s.ID.SessionID)
		}
		if a.ID.Seq+uint64(a.Length) <= s.ID.Seq {
			return -1
		}
		return 1
	})
	n := 0
	for ; i < len(spans); i++ {
		both := overlap(s, spans[i])
		if both == 0 {
			break
		}
		n += both
	}
	return n
}

// chunkList calls a function with the IDs of every chunk.
type chunkList func(yield func(crdt.IDSpan))

func chunksOf[T any](chunks []*crdt.RGAChunk[T]) chunkList {
	return func(yield func(crdt.IDSpan)) {
		for _, c := range chunks {
			yield(crdt.IDSpan{ID: c.ID, Length: c.Span})
		}
	}
}

// CausalBuffer applies patches that may arrive out of order. A patch whose
// dependencies are missing is held back and applied as soon as they arrive.
type CausalBuffer struct {
	// Strict makes Apply return ErrMissingDependency instead of holding patches.
	Strict bool
	// Limit is the maximum number of patches held back; 0 means 1024.
	Limit int

	model *crdt.Model
	apply func(*crdt.Patch) error
	held  []*crdt.Patch
}

// NewCausalBuffer creates a buffer in front of a model. Patches are passed on to
// apply, or to m.Apply if it is nil.
func NewCausalBuffer(m *crdt.Model, apply func(*crdt.Patch) error) *CausalBuffer {
	if apply == nil {
		apply = m.Apply
	}
	return &CausalBuffer{model: m, apply: apply}
}

// Held returns the number of patches waiting for their dependencies.
func (b *CausalBuffer) Held() int { return len(b.held) }

// Apply applies the patch, followed by all held patches that it unblocks. It
// returns the applied patches in order; the result is empty if p is held back.
func (b *CausalBuffer) Apply(p *crdt.Patch) (applied []*crdt.Patch, err error) {
	if p == nil {
		return nil, crdt.ErrNilPatch
	}
	if err := CheckDependencies(b.model, p); err != nil {
		if b.Strict {
			return nil, err
		}
		if slices.ContainsFunc(b.held, func(h *crdt.Patch) bool { return h.ID == p.ID }) {
			return nil, nil
		}
		limit := b.Limit
		if limit == 0 {
			limit = 1024
		}
		if len(b.held) >= limit {
			return nil, ErrBufferFull
		}
		b.held = append(b.held, p)
		return nil, nil
	}
	if err := b.apply(p); err != nil {
		return nil, err
	}
	applied = append(applied, p)

	for progress := true; progress; {
		progress = false
		for i := 0; i < len(b.held); i++ {
			next := b.held[i]
			if CheckDependencies(b.model, next) != nil {
				continue
			}
			b.held = slices.Delete(b.held, i, i+1)
			i--
			if applyErr := b.apply(next); applyErr != nil {
				err = errors.Join(err, applyErr) // invalid; the others are unaffected
				continue
			}
			applied = append(applied, next)
			progress = true
		}
	}
	return applied, err
}

// RebaseBatch moves patches of one session that may build on each other so that
// the first one starts at newSeq and the others follow without gaps. References
// between the patches are adjusted, all others are kept.
//
// Sessions do not need this to stay in sync, see the package documentation. It is
// meant for work that was never sent, for example when moving it behind the
// current state so that it wins over concurrent last-write-wins updates.
func RebaseBatch(patches []*crdt.Patch, newSeq uint64) []*crdt.Patch {
	type move struct {
		from crdt.IDSpan
		to   uint64
	}
	moves := make([]move, len(patches))
	for i, p := range patches {
		moves[i] = move{crdt.IDSpan{ID: p.ID, Length: p.TotalSpan()}, newSeq}
		newSeq += uint64(p.TotalSpan())
	}
	out := make([]*crdt.Patch, len(patches))
	for i, p := range patches {
		out[i] = p.RewriteTime(func(id crdt.ID) crdt.ID {
			for _, m := range moves {
				if overlap(m.from, crdt.IDSpan{ID: id, Length: 1}) == 1 {
					return crdt.NewID(id.SessionID, m.to+id.Seq-m.from.ID.Seq)
				}
			}
			return id
		})
	}
	return out
}

// dependsOn reports whether p refers to anything created by one of the others.
func dependsOn(p *crdt.Patch, others []*crdt.Patch) bool {
	found := false
	p.RewriteTime(func(id crdt.ID) crdt.ID { // visits every ID in the patch
		for _, o := range others {
			found = found || overlap(crdt.IDSpan{ID: o.ID, Length: o.TotalSpan()}, crdt.IDSpan{ID: id, Length: 1}) == 1
		}
		return id
	})
	return found
}
