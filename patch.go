package crdt

// Patch represents a JSON CRDT Patch document - the smallest atomic unit
// of change for JSON CRDT documents. A patch is applied as a whole: either
// all operations are applied, or none of them.
type Patch struct {
	// ID is the logical timestamp of the first operation in the patch.
	ID ID
	// Meta is optional application-specific metadata.
	Meta any
	// Ops is the list of operations in this patch.
	Ops []Operation
}

// NewPatch creates a new patch with the given starting ID and operations.
// Operation IDs are automatically assigned based on the patch ID and
// each operation's span.
func NewPatch(id ID, ops []Operation) *Patch {
	p := &Patch{
		ID:  id,
		Ops: make([]Operation, len(ops)),
	}
	currentID := id
	for i, op := range ops {
		op.ID = currentID
		p.Ops[i] = op
		currentID = currentID.Tick(uint64(op.Span()))
	}
	return p
}

// NewPatchFromClock creates a new patch using the given clock to generate IDs.
// The clock is advanced by the total span of all operations.
func NewPatchFromClock(clock *Clock, ops []Operation) *Patch {
	startID := clock.CurrentID()
	p := &Patch{
		ID:  startID,
		Ops: make([]Operation, len(ops)),
	}
	for i, op := range ops {
		op.ID = clock.CurrentID()
		p.Ops[i] = op
		clock.Advance(uint64(op.Span()))
	}
	return p
}

// EndID returns the ID after the last operation in the patch.
// This is useful for determining the next available sequence number.
func (p *Patch) EndID() ID {
	if len(p.Ops) == 0 {
		return p.ID
	}
	lastOp := p.Ops[len(p.Ops)-1]
	return lastOp.ID.Tick(uint64(lastOp.Span()))
}

// TotalSpan returns the total number of clock cycles consumed by all operations.
func (p *Patch) TotalSpan() int {
	total := 0
	for _, op := range p.Ops {
		total += op.Span()
	}
	return total
}

// Clone creates a deep copy of the patch.
func (p *Patch) Clone() *Patch {
	ops := make([]Operation, len(p.Ops))
	for i, op := range p.Ops {
		ops[i] = op // struct copy
		// Deep copy slices
		if len(op.ObjEntries) > 0 {
			entries := make([]ObjEntry, len(op.ObjEntries))
			copy(entries, op.ObjEntries)
			ops[i].ObjEntries = entries
		}
		if len(op.VecEntries) > 0 {
			entries := make([]VecEntry, len(op.VecEntries))
			copy(entries, op.VecEntries)
			ops[i].VecEntries = entries
		}
		if len(op.ArrData) > 0 {
			data := make([]ID, len(op.ArrData))
			copy(data, op.ArrData)
			ops[i].ArrData = data
		}
		if len(op.BinData) > 0 {
			data := make([]byte, len(op.BinData))
			copy(data, op.BinData)
			ops[i].BinData = data
		}
		if len(op.Spans) > 0 {
			spans := make([]IDSpan, len(op.Spans))
			copy(spans, op.Spans)
			ops[i].Spans = spans
		}
	}
	return &Patch{
		ID:   p.ID,
		Meta: p.Meta,
		Ops:  ops,
	}
}

// Rebase shifts all timestamps in the patch that belong to the patch's session
// to start at newSeq. This is used for conflict resolution when the local
// clock falls behind a remote clock. newSeq should be >= p.ID.Seq; if it is
// less, shifted sequence numbers are clamped to 0.
func (p *Patch) Rebase(newSeq uint64) *Patch {
	if newSeq == p.ID.Seq {
		return p
	}
	sid := p.ID.SessionID
	delta := int64(newSeq) - int64(p.ID.Seq)

	shiftID := func(id ID) ID {
		if id.SessionID == sid {
			shifted := int64(id.Seq) + delta
			if shifted < 0 {
				shifted = 0
			}
			return NewID(sid, uint64(shifted))
		}
		return id
	}

	cloned := p.Clone()
	cloned.ID = shiftID(p.ID)
	for i, op := range cloned.Ops {
		cloned.Ops[i].ID = shiftID(op.ID)
		cloned.Ops[i].Node = shiftID(op.Node)
		cloned.Ops[i].Ref = shiftID(op.Ref)
		cloned.Ops[i].InsValID = shiftID(op.InsValID)
		cloned.Ops[i].UpdArrID = shiftID(op.UpdArrID)
		for j, entry := range cloned.Ops[i].ObjEntries {
			cloned.Ops[i].ObjEntries[j].Value = shiftID(entry.Value)
		}
		for j, entry := range cloned.Ops[i].VecEntries {
			cloned.Ops[i].VecEntries[j].Value = shiftID(entry.Value)
		}
		for j, elemID := range cloned.Ops[i].ArrData {
			cloned.Ops[i].ArrData[j] = shiftID(elemID)
		}
		for j, span := range cloned.Ops[i].Spans {
			cloned.Ops[i].Spans[j].ID = shiftID(span.ID)
		}
		if id, ok := op.Value.(ID); ok {
			cloned.Ops[i].Value = shiftID(id)
		}
	}
	return cloned
}

// RewriteTime applies a transformation function to every timestamp in the patch.
// This is a generalized version of Rebase.
func (p *Patch) RewriteTime(fn func(ID) ID) *Patch {
	cloned := p.Clone()
	cloned.ID = fn(p.ID)
	for i, op := range cloned.Ops {
		cloned.Ops[i].ID = fn(op.ID)
		cloned.Ops[i].Node = fn(op.Node)
		cloned.Ops[i].Ref = fn(op.Ref)
		cloned.Ops[i].InsValID = fn(op.InsValID)
		cloned.Ops[i].UpdArrID = fn(op.UpdArrID)
		for j, entry := range cloned.Ops[i].ObjEntries {
			cloned.Ops[i].ObjEntries[j].Value = fn(entry.Value)
		}
		for j, entry := range cloned.Ops[i].VecEntries {
			cloned.Ops[i].VecEntries[j].Value = fn(entry.Value)
		}
		for j, elemID := range cloned.Ops[i].ArrData {
			cloned.Ops[i].ArrData[j] = fn(elemID)
		}
		for j, span := range cloned.Ops[i].Spans {
			cloned.Ops[i].Spans[j].ID = fn(span.ID)
		}
		if id, ok := op.Value.(ID); ok {
			cloned.Ops[i].Value = fn(id)
		}
	}
	return cloned
}
