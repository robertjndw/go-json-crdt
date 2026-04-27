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

// View returns the JSON-like view of the document.
func (m *Model) View() any {
	return m.Root.View(m.Index)
}

// Apply applies a JSON CRDT Patch to the model. The patch is applied
// atomically (all-or-none): if any operation fails, the entire patch is
// rolled back and the model state is unchanged.
// Apply is idempotent - applying the same patch multiple times produces
// the same result.
func (m *Model) Apply(patch *Patch) error {
	if m.OnBeforePatch != nil {
		m.OnBeforePatch(patch)
	}

	// Snapshot state for rollback (all-or-none atomicity per spec)
	savedRootValue := m.Root.Value
	savedSeq := m.Clock.Seq
	savedTick := m.Tick
	savedNodes := make(map[ID]Node, m.Index.Len())
	for id, node := range m.Index.Nodes() {
		savedNodes[id] = cloneNode(node)
	}
	savedPeers := make(map[uint64]uint64, len(m.Peers))
	for sid, seq := range m.Peers {
		savedPeers[sid] = seq
	}

	for _, op := range patch.Ops {
		if err := m.applyOp(&op); err != nil {
			// Rollback all changes
			m.Root.Value = savedRootValue
			m.Clock.Seq = savedSeq
			m.Tick = savedTick
			m.Index.nodes = savedNodes
			m.Peers = savedPeers
			return fmt.Errorf("applying op %s (ID %s): %w", opName(op.Op), op.ID.String(), err)
		}
		// Update clock to observe this operation
		opEnd := op.ID.Tick(uint64(op.Span() - 1))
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
func (m *Model) applyOp(op *Operation) error {
	switch op.Op {
	case OpNewCon:
		return m.applyNewCon(op)
	case OpNewVal:
		return m.applyNewVal(op)
	case OpNewObj:
		return m.applyNewObj(op)
	case OpNewVec:
		return m.applyNewVec(op)
	case OpNewStr:
		return m.applyNewStr(op)
	case OpNewBin:
		return m.applyNewBin(op)
	case OpNewArr:
		return m.applyNewArr(op)
	case OpInsVal:
		return m.applyInsVal(op)
	case OpInsObj:
		return m.applyInsObj(op)
	case OpInsVec:
		return m.applyInsVec(op)
	case OpInsStr:
		return m.applyInsStr(op)
	case OpInsBin:
		return m.applyInsBin(op)
	case OpInsArr:
		return m.applyInsArr(op)
	case OpUpdArr:
		return m.applyUpdArr(op)
	case OpDel:
		return m.applyDel(op)
	case OpNop:
		return nil // nop does nothing
	default:
		return fmt.Errorf("unknown operation type: %d", op.Op)
	}
}

// --- new operations ---

func (m *Model) applyNewCon(op *Operation) error {
	if m.Index.Has(op.ID) {
		return nil // idempotent
	}
	node := &ConNode{
		ID:    op.ID,
		Value: op.Value,
	}
	m.Index.Set(op.ID, node)
	return nil
}

func (m *Model) applyNewVal(op *Operation) error {
	if m.Index.Has(op.ID) {
		return nil
	}
	node := &ValNode{
		ID:    op.ID,
		Value: ZeroID, // initial value points to virtual con 0.0
	}
	m.Index.Set(op.ID, node)
	return nil
}

func (m *Model) applyNewObj(op *Operation) error {
	if m.Index.Has(op.ID) {
		return nil
	}
	node := NewObjNode(op.ID)
	m.Index.Set(op.ID, node)
	return nil
}

func (m *Model) applyNewVec(op *Operation) error {
	if m.Index.Has(op.ID) {
		return nil
	}
	node := NewVecNode(op.ID)
	m.Index.Set(op.ID, node)
	return nil
}

func (m *Model) applyNewStr(op *Operation) error {
	if m.Index.Has(op.ID) {
		return nil
	}
	node := NewStrNode(op.ID)
	m.Index.Set(op.ID, node)
	return nil
}

func (m *Model) applyNewBin(op *Operation) error {
	if m.Index.Has(op.ID) {
		return nil
	}
	node := NewBinNode(op.ID)
	m.Index.Set(op.ID, node)
	return nil
}

func (m *Model) applyNewArr(op *Operation) error {
	if m.Index.Has(op.ID) {
		return nil
	}
	node := NewArrNode(op.ID)
	m.Index.Set(op.ID, node)
	return nil
}

// --- ins operations ---

func (m *Model) applyInsVal(op *Operation) error {
	// Special case: the root node (0.0) is not in the index
	if op.Node.Equal(ZeroID) {
		return m.applyInsValRoot(op)
	}
	n := m.Index.Get(op.Node)
	if n == nil {
		return nil // node not found, ignore
	}
	valNode, ok := n.(*ValNode)
	if !ok {
		return nil // wrong type, ignore
	}
	// LWW: new value must be greater than current value AND greater than node ID
	if op.InsValID.GreaterThan(valNode.Value) && op.InsValID.GreaterThan(valNode.ID) {
		valNode.Value = op.InsValID
	}
	return nil
}

// applyInsValRoot applies an ins_val specifically to the root node (ID 0.0).
func (m *Model) applyInsValRoot(op *Operation) error {
	// LWW: new value must be greater than current value AND greater than node ID
	if op.InsValID.GreaterThan(m.Root.Value) && op.InsValID.GreaterThan(m.Root.ID) {
		m.Root.Value = op.InsValID
	}
	return nil
}

func (m *Model) applyInsObj(op *Operation) error {
	n := m.Index.Get(op.Node)
	if n == nil {
		return nil
	}
	objNode, ok := n.(*ObjNode)
	if !ok {
		return nil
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
	return nil
}

func (m *Model) applyInsVec(op *Operation) error {
	n := m.Index.Get(op.Node)
	if n == nil {
		return nil
	}
	vecNode, ok := n.(*VecNode)
	if !ok {
		return nil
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
	return nil
}

func (m *Model) applyInsStr(op *Operation) error {
	n := m.Index.Get(op.Node)
	if n == nil {
		return nil
	}
	strNode, ok := n.(*StrNode)
	if !ok {
		return nil
	}
	RGAInsertStr(strNode, op.Ref, op.ID, op.StrData)
	return nil
}

func (m *Model) applyInsBin(op *Operation) error {
	n := m.Index.Get(op.Node)
	if n == nil {
		return nil
	}
	binNode, ok := n.(*BinNode)
	if !ok {
		return nil
	}
	RGAInsertBin(binNode, op.Ref, op.ID, op.BinData)
	return nil
}

func (m *Model) applyInsArr(op *Operation) error {
	n := m.Index.Get(op.Node)
	if n == nil {
		return nil
	}
	arrNode, ok := n.(*ArrNode)
	if !ok {
		return nil
	}
	// Filter out elements with IDs <= arr.id
	filteredData := make([]ID, 0, len(op.ArrData))
	for _, elemID := range op.ArrData {
		if elemID.GreaterThan(arrNode.ID) {
			filteredData = append(filteredData, elemID)
		}
	}
	if len(filteredData) == 0 {
		return nil
	}
	RGAInsertArr(arrNode, op.Ref, op.ID, filteredData)
	return nil
}

func (m *Model) applyUpdArr(op *Operation) error {
	n := m.Index.Get(op.Node)
	if n == nil {
		return nil
	}
	arrNode, ok := n.(*ArrNode)
	if !ok {
		return nil
	}
	if !op.UpdArrID.GreaterThan(arrNode.ID) {
		return nil
	}
	if m.Index.Get(op.UpdArrID) == nil {
		return nil
	}

	for _, chunk := range arrNode.Chunks {
		if chunk.IsDeleted {
			continue
		}
		if !chunk.containsID(op.Ref) {
			continue
		}
		offset := int(op.Ref.Seq - chunk.ID.Seq)
		if offset < 0 || offset >= len(chunk.Data) {
			return nil
		}
		chunk.Data[offset] = op.UpdArrID
		return nil
	}

	return nil
}

func (m *Model) applyDel(op *Operation) error {
	n := m.Index.Get(op.Node)
	if n == nil {
		return nil
	}
	switch node := n.(type) {
	case *StrNode:
		RGADeleteStr(node, op.Spans)
	case *BinNode:
		RGADeleteBin(node, op.Spans)
	case *ArrNode:
		RGADeleteArr(node, op.Spans)
	default:
		return nil // del only works on RGA nodes
	}
	return nil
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
