package crdt

import "fmt"

// Model represents a JSON CRDT document model. It contains the root node,
// the node index, the logical clock, and provides the apply method for
// applying patches.
//
// Root, Index, Clock, and Peers are exported for advanced use (e.g., custom
// serialization and fork logic), but must not be set to nil or replaced with
// incompatible values while the model is in use — doing so will cause panics
// in Apply. Use the provided constructors and Document methods for normal use.
type Model struct {
	// Root is the root val node with ID 0.0.
	Root *ValNode
	// Index maps logical timestamps to CRDT nodes.
	Index *Index
	// Clock is the logical clock for this document.
	Clock *Clock

	// Tick is incremented after each successful patch application.
	// It can be used for change detection or view cache invalidation.
	Tick uint64

	// Peers tracks the latest observed sequence number for each remote session.
	// This enables causality validation in multi-peer scenarios.
	Peers map[uint64]uint64

	// OnBeforePatch is called before a patch is applied. It may be nil.
	OnBeforePatch func(*Patch)
	// OnPatch is called after a patch is successfully applied. It may be nil.
	OnPatch func(*Patch)
}

// NewModel creates a new empty JSON CRDT document with the given session ID.
// Panics if sessionID is below MinSessionID (reserved for internal use).
// The document starts with:
// - A root val node at ID 0.0 pointing to the default con 0.0 {undefined}
// - An empty index
// - A clock starting at sequence 1
func NewModel(sessionID uint64) *Model {
	m := &Model{
		Root: &ValNode{
			ID:    ZeroID,
			Value: ZeroID, // points to virtual con 0.0 {undefined}
		},
		Index: NewIndex(),
		Clock: NewClock(sessionID),
		Peers: make(map[uint64]uint64),
	}
	return m
}

// NewServerModel creates a new model using a centralized server clock (SID=1).
func NewServerModel(startTime uint64) *Model {
	return &Model{
		Root: &ValNode{
			ID:    ZeroID,
			Value: ZeroID,
		},
		Index: NewIndex(),
		Clock: NewServerClock(startTime),
		Peers: make(map[uint64]uint64),
	}
}

// Clone returns an independent copy of the model with the same session ID and
// clock. Hooks are not copied, and Tick restarts at zero.
func (m *Model) Clone() *Model {
	c := &Model{
		Root:  &ValNode{ID: m.Root.ID, Value: m.Root.Value},
		Index: &Index{nodes: make(map[ID]Node, m.Index.Len())},
		Clock: &Clock{SessionID: m.Clock.SessionID, Seq: m.Clock.Seq},
		Peers: make(map[uint64]uint64, len(m.Peers)),
	}
	for id, node := range m.Index.nodes {
		c.Index.nodes[id] = cloneNode(node)
	}
	for sid, seq := range m.Peers {
		c.Peers[sid] = seq
	}
	return c
}

// View returns the JSON-like view of the document.
func (m *Model) View() any {
	return m.Root.View(m.Index)
}

// Apply applies a JSON CRDT Patch to the model. The patch is applied
// atomically (all-or-none): it is validated up front, and applying a valid
// operation cannot fail, so an error means the model is unchanged.
// Apply is idempotent - applying the same patch multiple times produces
// the same result.
func (m *Model) Apply(patch *Patch) error {
	if patch == nil {
		return ErrNilPatch
	}
	for _, op := range patch.Ops {
		if opName(op.Op) == "unknown" {
			return fmt.Errorf("applying op (ID %s): unknown operation type: %d", op.ID.String(), op.Op)
		}
	}

	if m.OnBeforePatch != nil {
		m.OnBeforePatch(patch)
	}

	for i := range patch.Ops {
		op := &patch.Ops[i]
		m.applyOp(op)
		span := op.Span()
		if span == 0 {
			continue // empty insert: consumes no IDs, so there is nothing to observe
		}
		// Update clock to observe this operation
		opEnd := op.ID.Tick(uint64(span - 1))
		m.Clock.Observe(opEnd)
		// Track remote peers
		if op.ID.SessionID != m.Clock.SessionID {
			if current, ok := m.Peers[op.ID.SessionID]; !ok || opEnd.Seq > current {
				m.Peers[op.ID.SessionID] = opEnd.Seq
			}
		}
	}

	m.Tick++

	if m.OnPatch != nil {
		m.OnPatch(patch)
	}

	return nil
}

// applyOp applies a single operation to the model.
func (m *Model) applyOp(op *Operation) {
	switch op.Op {
	case OpNewCon:
		m.applyNewCon(op)
	case OpNewVal:
		m.applyNewVal(op)
	case OpNewObj:
		m.applyNewObj(op)
	case OpNewVec:
		m.applyNewVec(op)
	case OpNewStr:
		m.applyNewStr(op)
	case OpNewBin:
		m.applyNewBin(op)
	case OpNewArr:
		m.applyNewArr(op)
	case OpInsVal:
		m.applyInsVal(op)
	case OpInsObj:
		m.applyInsObj(op)
	case OpInsVec:
		m.applyInsVec(op)
	case OpInsStr:
		m.applyInsStr(op)
	case OpInsBin:
		m.applyInsBin(op)
	case OpInsArr:
		m.applyInsArr(op)
	case OpUpdArr:
		m.applyUpdArr(op)
	case OpDel:
		m.applyDel(op)
	case OpNop:
		// nop does nothing
	}
}

// --- new operations ---

func (m *Model) applyNewCon(op *Operation) {
	if m.Index.Has(op.ID) {
		return // idempotent
	}
	node := &ConNode{
		ID:    op.ID,
		Value: op.Value,
	}
	m.Index.Set(op.ID, node)
}

func (m *Model) applyNewVal(op *Operation) {
	if m.Index.Has(op.ID) {
		return
	}
	node := &ValNode{
		ID:    op.ID,
		Value: ZeroID, // initial value points to virtual con 0.0
	}
	m.Index.Set(op.ID, node)
}

func (m *Model) applyNewObj(op *Operation) {
	if m.Index.Has(op.ID) {
		return
	}
	node := NewObjNode(op.ID)
	m.Index.Set(op.ID, node)
}

func (m *Model) applyNewVec(op *Operation) {
	if m.Index.Has(op.ID) {
		return
	}
	node := NewVecNode(op.ID)
	m.Index.Set(op.ID, node)
}

func (m *Model) applyNewStr(op *Operation) {
	if m.Index.Has(op.ID) {
		return
	}
	node := NewStrNode(op.ID)
	m.Index.Set(op.ID, node)
}

func (m *Model) applyNewBin(op *Operation) {
	if m.Index.Has(op.ID) {
		return
	}
	node := NewBinNode(op.ID)
	m.Index.Set(op.ID, node)
}

func (m *Model) applyNewArr(op *Operation) {
	if m.Index.Has(op.ID) {
		return
	}
	node := NewArrNode(op.ID)
	m.Index.Set(op.ID, node)
}

// --- ins operations ---

func (m *Model) applyInsVal(op *Operation) {
	// Special case: the root node (0.0) is not in the index
	if op.Node.Equal(ZeroID) {
		m.applyInsValRoot(op)
		return
	}
	n := m.Index.Get(op.Node)
	if n == nil {
		return // node not found, ignore
	}
	valNode, ok := n.(*ValNode)
	if !ok {
		return // wrong type, ignore
	}
	// LWW: new value must be greater than current value AND greater than node ID
	if op.InsValID.GreaterThan(valNode.Value) && op.InsValID.GreaterThan(valNode.ID) {
		valNode.Value = op.InsValID
	}
}

// applyInsValRoot applies an ins_val specifically to the root node (ID 0.0).
func (m *Model) applyInsValRoot(op *Operation) {
	// LWW: new value must be greater than current value AND greater than node ID
	if op.InsValID.GreaterThan(m.Root.Value) && op.InsValID.GreaterThan(m.Root.ID) {
		m.Root.Value = op.InsValID
	}
}

func (m *Model) applyInsObj(op *Operation) {
	n := m.Index.Get(op.Node)
	if n == nil {
		return
	}
	objNode, ok := n.(*ObjNode)
	if !ok {
		return
	}
	for _, entry := range op.ObjEntries {
		// Value must be greater than the node ID
		if !entry.Value.GreaterThan(objNode.ID) {
			continue
		}
		// If key doesn't exist, add it
		current, exists := objNode.Map[entry.Key]
		if !exists {
			objNode.Map[entry.Key] = entry.Value
		} else if entry.Value.GreaterThan(current) {
			// If key exists, update only if new value is greater
			objNode.Map[entry.Key] = entry.Value
		}
	}
}

func (m *Model) applyInsVec(op *Operation) {
	n := m.Index.Get(op.Node)
	if n == nil {
		return
	}
	vecNode, ok := n.(*VecNode)
	if !ok {
		return
	}
	for _, entry := range op.VecEntries {
		// Index must be in range [0, 255]
		if entry.Index < 0 || entry.Index > 255 {
			continue
		}
		// Value must be greater than the node ID
		if !entry.Value.GreaterThan(vecNode.ID) {
			continue
		}
		current, exists := vecNode.Map[entry.Index]
		if !exists {
			vecNode.Map[entry.Index] = entry.Value
		} else if entry.Value.GreaterThan(current) {
			vecNode.Map[entry.Index] = entry.Value
		}
	}
}

func (m *Model) applyInsStr(op *Operation) {
	n := m.Index.Get(op.Node)
	if n == nil {
		return
	}
	strNode, ok := n.(*StrNode)
	if !ok {
		return
	}
	RGAInsertStr(strNode, op.Ref, op.ID, op.StrData)
}

func (m *Model) applyInsBin(op *Operation) {
	n := m.Index.Get(op.Node)
	if n == nil {
		return
	}
	binNode, ok := n.(*BinNode)
	if !ok {
		return
	}
	RGAInsertBin(binNode, op.Ref, op.ID, op.BinData)
}

func (m *Model) applyInsArr(op *Operation) {
	n := m.Index.Get(op.Node)
	if n == nil {
		return
	}
	arrNode, ok := n.(*ArrNode)
	if !ok {
		return
	}
	// Drop elements with IDs <= arr.id. Per the spec's ins_arr routine they are
	// removed *before* rga.insert() numbers the list, so the survivors take
	// consecutive IDs from op.ID and the tail of the op's span stays unused.
	// The outcome depends only on the op, so every replica agrees on it.
	filteredData := make([]ID, 0, len(op.ArrData))
	for _, elemID := range op.ArrData {
		if elemID.GreaterThan(arrNode.ID) {
			filteredData = append(filteredData, elemID)
		}
	}
	if len(filteredData) == 0 {
		return
	}
	RGAInsertArr(arrNode, op.Ref, op.ID, filteredData)
}

// applyUpdArr handles upd_arr (opcode 15), an extension that is not part of the
// JSON CRDT specification. Each array element is treated as an LWW register
// under the same rule the spec uses for val, obj and vec: the greater value ID
// wins. An element can therefore not be pointed back at an older node; create a
// new node instead. Updating a deleted element has no effect.
//
// Documents that must stay within the spec can insert val nodes as elements and
// update those with ins_val.
func (m *Model) applyUpdArr(op *Operation) {
	arrNode, ok := m.Index.Get(op.Node).(*ArrNode)
	if !ok || !op.UpdArrID.GreaterThan(arrNode.ID) {
		return
	}
	for _, chunk := range arrNode.Chunks {
		if chunk.IsDeleted || !chunk.containsID(op.Ref) {
			continue
		}
		if current := &chunk.Data[op.Ref.Seq-chunk.ID.Seq]; op.UpdArrID.GreaterThan(*current) {
			*current = op.UpdArrID
		}
		return
	}
}

func (m *Model) applyDel(op *Operation) {
	n := m.Index.Get(op.Node)
	if n == nil {
		return
	}
	switch node := n.(type) {
	case *StrNode:
		RGADeleteStr(node, op.Spans)
	case *BinNode:
		RGADeleteBin(node, op.Spans)
	case *ArrNode:
		RGADeleteArr(node, op.Spans)
	}
}

// opName returns the mnemonic name for an operation type.
func opName(op OpType) string {
	switch op {
	case OpNewCon:
		return "new_con"
	case OpNewVal:
		return "new_val"
	case OpNewObj:
		return "new_obj"
	case OpNewVec:
		return "new_vec"
	case OpNewStr:
		return "new_str"
	case OpNewBin:
		return "new_bin"
	case OpNewArr:
		return "new_arr"
	case OpInsVal:
		return "ins_val"
	case OpInsObj:
		return "ins_obj"
	case OpInsVec:
		return "ins_vec"
	case OpInsStr:
		return "ins_str"
	case OpInsBin:
		return "ins_bin"
	case OpInsArr:
		return "ins_arr"
	case OpUpdArr:
		return "upd_arr"
	case OpDel:
		return "del"
	case OpNop:
		return "nop"
	default:
		return "unknown"
	}
}
