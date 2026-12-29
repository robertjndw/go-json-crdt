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
// refers to exists in the model or is created by the patch itself. It returns
// ErrInvalidPatch if waiting would not help, because the patch is malformed.
func CheckDependencies(m *crdt.Model, p *crdt.Patch) error {
	if err := p.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidPatch, err)
	}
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
		missing := without(crdt.NormalizeSpans(spans), inserted[node])
		if len(missing) == 0 {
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
		if chunks != nil {
			found := existing[node]
			if lookups[node]++; found == nil {
				all := lookups[node] > 4
				chunks(func(s crdt.IDSpan) {
					if all || overlapsAny(s, missing) {
						found = append(found, s)
					}
				})
				found = crdt.NormalizeSpans(found)
				if all {
					existing[node] = found
				}
			}
			missing = without(missing, found)
		}
		if len(missing) > 0 {
			return fmt.Errorf("%w: element %v of %v", ErrMissingDependency, missing[0].ID, node)
		}
		return nil
	}

	for i := range p.Ops {
		op := &p.Ops[i]
		if op.Op >= crdt.OpNewCon && op.Op <= crdt.OpNewArr {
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

// overlaps reports whether two spans have IDs in common.
func overlaps(a, b crdt.IDSpan) bool {
	return a.ID.SessionID == b.ID.SessionID && a.Length > 0 && b.Length > 0 &&
		a.ID.Seq < b.ID.Seq+uint64(b.Length) && b.ID.Seq < a.ID.Seq+uint64(a.Length)
}

// search returns the index of the first span that ends after id. Here and below,
// spans must be sorted by session and sequence number, and not overlap.
func search(spans []crdt.IDSpan, id crdt.ID) int {
	i, _ := slices.BinarySearchFunc(spans, id, func(s crdt.IDSpan, id crdt.ID) int {
		if s.ID.SessionID != id.SessionID {
			return cmp.Compare(s.ID.SessionID, id.SessionID)
		}
		if s.ID.Seq+uint64(s.Length) <= id.Seq {
			return -1
		}
		return 1
	})
	return i
}

func overlapsAny(s crdt.IDSpan, spans []crdt.IDSpan) bool {
	i := search(spans, s.ID)
	return i < len(spans) && overlaps(s, spans[i])
}

// without returns what is left of spans after removing the IDs in others.
func without(spans, others []crdt.IDSpan) []crdt.IDSpan {
	var out []crdt.IDSpan
	for _, s := range spans {
		for i := search(others, s.ID); i < len(others) && overlaps(s, others[i]); i++ {
			o := others[i]
			if o.ID.Seq > s.ID.Seq {
				out = append(out, crdt.IDSpan{ID: s.ID, Length: int(o.ID.Seq - s.ID.Seq)})
			}
			// Continue behind o; nothing is left if the length is not positive.
			skip := o.ID.Seq + uint64(o.Length) - s.ID.Seq
			s = crdt.IDSpan{ID: s.ID.Tick(skip), Length: s.Length - int(skip)}
		}
		if s.Length > 0 {
			out = append(out, s)
		}
	}
	return out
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
//
// If applying p itself fails, it is up to the caller to try again. A held patch
// that fails stays in the buffer, see Retry.
func (b *CausalBuffer) Apply(p *crdt.Patch) (applied []*crdt.Patch, err error) {
	if err := CheckDependencies(b.model, p); err != nil {
		if b.Strict || !errors.Is(err, ErrMissingDependency) {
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
	b.held = slices.DeleteFunc(b.held, func(h *crdt.Patch) bool { return h.ID == p.ID })
	unblocked, err := b.Retry()
	return append([]*crdt.Patch{p}, unblocked...), err
}

// Retry applies all held patches whose dependencies have arrived, and returns them
// in order. Apply does this too, so it is only needed after an error.
//
// A patch that fails is kept for the next call of Apply or Retry, unless the error
// wraps ErrRejected: then it is refused for good and dropped.
func (b *CausalBuffer) Retry() (applied []*crdt.Patch, err error) {
	failed := make(map[crdt.ID]bool) // once per call is enough
	for progress := true; progress; {
		progress = false
		for i := 0; i < len(b.held); i++ {
			next := b.held[i]
			if failed[next.ID] || CheckDependencies(b.model, next) != nil {
				continue
			}
			if applyErr := b.apply(next); applyErr != nil {
				err = errors.Join(err, fmt.Errorf("patch %v: %w", next.ID, applyErr))
				if !errors.Is(applyErr, ErrRejected) {
					failed[next.ID] = true
					continue
				}
			} else {
				applied = append(applied, next)
				progress = true
			}
			b.held = slices.Delete(b.held, i, i+1)
			i--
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
				if overlaps(m.from, crdt.IDSpan{ID: id, Length: 1}) {
					return crdt.NewID(id.SessionID, m.to+id.Seq-m.from.ID.Seq)
				}
			}
			return id
		})
	}
	return out
}

// idsOf returns the IDs that a patch has used up.
func idsOf(p *crdt.Patch) crdt.IDSpan { return crdt.IDSpan{ID: p.ID, Length: p.TotalSpan()} }

// dependsOn reports whether p refers to any of the IDs in spans, which must be
// normalized.
func dependsOn(p *crdt.Patch, spans []crdt.IDSpan) bool {
	if len(spans) == 0 {
		return false
	}
	in := func(id crdt.ID) bool { return overlapsAny(crdt.IDSpan{ID: id, Length: 1}, spans) }
	for i := range p.Ops {
		op := &p.Ops[i]
		constant, _ := op.Value.(crdt.ID)
		if in(op.Node) || in(op.Ref) || in(op.InsValID) || in(op.UpdArrID) || in(constant) ||
			slices.ContainsFunc(op.ObjEntries, func(e crdt.ObjEntry) bool { return in(e.Value) }) ||
			slices.ContainsFunc(op.VecEntries, func(e crdt.VecEntry) bool { return in(e.Value) }) ||
			slices.ContainsFunc(op.ArrData, in) ||
			slices.ContainsFunc(op.Spans, func(s crdt.IDSpan) bool { return overlapsAny(s, spans) }) {
			return true
		}
	}
	return false
}
