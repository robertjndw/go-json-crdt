package crdt

// Patch represents a JSON CRDT Patch document - the smallest atomic unit
// of change for JSON CRDT documents. A patch is applied as a whole: either
// all operations are applied, or none of them.
type Patch struct {
	// ID is the logical timestamp of the first operation in the patch.
	ID ID
	// Meta is optional application-specific metadata.
	Meta interface{}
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
