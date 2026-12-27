package crdt

import "fmt"

// Document provides a high-level, user-friendly API for working with
// JSON CRDT documents. It wraps the underlying Model and provides
// convenient methods for common operations like setting values,
// manipulating objects, arrays, and strings.
type Document struct {
	model *Model
}

// NewDocument creates a new empty JSON CRDT document with the given session ID.
// Panics if sessionID is below MinSessionID (reserved for internal use).
func NewDocument(sessionID uint64) *Document {
	return &Document{
		model: NewModel(sessionID),
	}
}

// NewServerDocument creates a new document using a centralized server clock
// (session ID 1), see NewServerModel.
func NewServerDocument(startTime uint64) *Document {
	return NewDocumentFromModel(NewServerModel(startTime))
}

// NewDocumentFromModel wraps an existing model, such as a decoded snapshot.
// The document takes ownership of the model.
func NewDocumentFromModel(m *Model) *Document {
	return &Document{model: m}
}

// Model returns the underlying Model for advanced operations.
func (d *Document) Model() *Model {
	return d.model
}

// View returns the current JSON-like view of the document.
func (d *Document) View() any {
	return d.model.View()
}

// ApplyPatch applies a patch to the document.
func (d *Document) ApplyPatch(patch *Patch) error {
	return d.model.Apply(patch)
}

// SessionID returns the session ID of this document.
func (d *Document) SessionID() uint64 {
	return d.model.Clock.SessionID
}

// SetRoot sets the root value of the document to a constant JSON value.
// Returns the patch that was applied.
func (d *Document) SetRoot(value any) (*Patch, error) {
	clock := d.model.Clock
	conOp := NewConOp(value)
	conID := clock.CurrentID()
	insOp := InsValOp(ZeroID, conID)
	patch := NewPatchFromClock(clock, []Operation{conOp, insOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// SetRootObj creates a new object as the root of the document and returns
// its ID and the patch that was applied.
func (d *Document) SetRootObj() (ID, *Patch, error) {
	clock := d.model.Clock
	objOp := NewObjOp()
	objID := clock.CurrentID()
	insOp := InsValOp(ZeroID, objID)
	patch := NewPatchFromClock(clock, []Operation{objOp, insOp})
	if err := d.model.Apply(patch); err != nil {
		return ZeroID, nil, err
	}
	return objID, patch, nil
}

// SetRootArr creates a new array as the root of the document and returns
// its ID and the patch that was applied.
func (d *Document) SetRootArr() (ID, *Patch, error) {
	clock := d.model.Clock
	arrOp := NewArrOp()
	arrID := clock.CurrentID()
	insOp := InsValOp(ZeroID, arrID)
	patch := NewPatchFromClock(clock, []Operation{arrOp, insOp})
	if err := d.model.Apply(patch); err != nil {
		return ZeroID, nil, err
	}
	return arrID, patch, nil
}

// SetRootStr creates a new string as the root of the document and returns
// its ID and the patch that was applied.
func (d *Document) SetRootStr() (ID, *Patch, error) {
	clock := d.model.Clock
	strOp := NewStrOp()
	strID := clock.CurrentID()
	insOp := InsValOp(ZeroID, strID)
	patch := NewPatchFromClock(clock, []Operation{strOp, insOp})
	if err := d.model.Apply(patch); err != nil {
		return ZeroID, nil, err
	}
	return strID, patch, nil
}

// ObjSet sets a key in an object node to a constant value.
// Returns the patch that was applied.
func (d *Document) ObjSet(objID ID, key string, value any) (*Patch, error) {
	n := d.model.Index.Get(objID)
	if n == nil {
		return nil, fmt.Errorf("obj node %v not found: %w", objID, ErrNodeNotFound)
	}
	if _, ok := n.(*ObjNode); !ok {
		return nil, fmt.Errorf("node %v is not an obj node: %w", objID, ErrWrongNodeType)
	}

	clock := d.model.Clock
	conOp := NewConOp(value)
	conID := clock.CurrentID()
	insOp := InsObjOp(objID, []ObjEntry{{Key: key, Value: conID}})
	patch := NewPatchFromClock(clock, []Operation{conOp, insOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// checkLink returns an error if a reference from parent to child would be ignored,
// or lead nowhere and beat all later ones. current is what it is going to replace,
// or ZeroID.
func (d *Document) checkLink(parent, child, current ID) error {
	if !d.model.Index.Has(child) {
		return fmt.Errorf("node %v: %w", child, ErrNodeNotFound)
	}
	if !child.GreaterThan(parent) || current.GreaterThan(child) {
		return fmt.Errorf("node %v: %w", child, ErrNodeTooOld)
	}
	return nil
}

// ObjSetNode sets a key in an object node to reference another node, which must
// be younger than the object and the current value.
// Returns the patch that was applied.
func (d *Document) ObjSetNode(objID ID, key string, nodeID ID) (*Patch, error) {
	n := d.model.Index.Get(objID)
	if n == nil {
		return nil, fmt.Errorf("obj node %v not found: %w", objID, ErrNodeNotFound)
	}
	obj, ok := n.(*ObjNode)
	if !ok {
		return nil, fmt.Errorf("node %v is not an obj node: %w", objID, ErrWrongNodeType)
	}

	if err := d.checkLink(objID, nodeID, obj.Map[key]); err != nil {
		return nil, err
	}

	clock := d.model.Clock
	insOp := InsObjOp(objID, []ObjEntry{{Key: key, Value: nodeID}})
	patch := NewPatchFromClock(clock, []Operation{insOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// ObjDelete deletes a key from an object by setting it to undefined.
func (d *Document) ObjDelete(objID ID, key string) (*Patch, error) {
	n := d.model.Index.Get(objID)
	if n == nil {
		return nil, fmt.Errorf("obj node %v not found: %w", objID, ErrNodeNotFound)
	}
	if _, ok := n.(*ObjNode); !ok {
		return nil, fmt.Errorf("node %v is not an obj node: %w", objID, ErrWrongNodeType)
	}

	clock := d.model.Clock
	// Create a con node with undefined value to mark key as deleted
	conOp := NewConOp(Undefined{})
	conID := clock.CurrentID()
	insOp := InsObjOp(objID, []ObjEntry{{Key: key, Value: conID}})
	patch := NewPatchFromClock(clock, []Operation{conOp, insOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// CreateObj creates a new object node and returns its ID and the patch.
func (d *Document) CreateObj() (ID, *Patch, error) {
	clock := d.model.Clock
	objOp := NewObjOp()
	objID := clock.CurrentID()
	patch := NewPatchFromClock(clock, []Operation{objOp})
	if err := d.model.Apply(patch); err != nil {
		return ZeroID, nil, err
	}
	return objID, patch, nil
}

// CreateStr creates a new string node and returns its ID and the patch.
func (d *Document) CreateStr() (ID, *Patch, error) {
	clock := d.model.Clock
	strOp := NewStrOp()
	strID := clock.CurrentID()
	patch := NewPatchFromClock(clock, []Operation{strOp})
	if err := d.model.Apply(patch); err != nil {
		return ZeroID, nil, err
	}
	return strID, patch, nil
}

// CreateArr creates a new array node and returns its ID and the patch.
func (d *Document) CreateArr() (ID, *Patch, error) {
	clock := d.model.Clock
	arrOp := NewArrOp()
	arrID := clock.CurrentID()
	patch := NewPatchFromClock(clock, []Operation{arrOp})
	if err := d.model.Apply(patch); err != nil {
		return ZeroID, nil, err
	}
	return arrID, patch, nil
}

// CreateCon creates a new constant node and returns its ID and the patch.
func (d *Document) CreateCon(value any) (ID, *Patch, error) {
	clock := d.model.Clock
	conOp := NewConOp(value)
	conID := clock.CurrentID()
	patch := NewPatchFromClock(clock, []Operation{conOp})
	if err := d.model.Apply(patch); err != nil {
		return ZeroID, nil, err
	}
	return conID, patch, nil
}

// StrInsert inserts text into a string node after the given reference position.
// If ref is the str node's own ID, text is inserted at the beginning.
func (d *Document) StrInsert(strID ID, ref ID, text string) (*Patch, error) {
	n := d.model.Index.Get(strID)
	if n == nil {
		return nil, fmt.Errorf("str node %v not found: %w", strID, ErrNodeNotFound)
	}
	if _, ok := n.(*StrNode); !ok {
		return nil, fmt.Errorf("node %v is not a str node: %w", strID, ErrWrongNodeType)
	}

	if text == "" {
		return nil, ErrEmptyInput
	}
	clock := d.model.Clock
	insOp := InsStrOp(strID, ref, text)
	patch := NewPatchFromClock(clock, []Operation{insOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// StrDelete deletes characters from a string node.
func (d *Document) StrDelete(strID ID, spans []IDSpan) (*Patch, error) {
	n := d.model.Index.Get(strID)
	if n == nil {
		return nil, fmt.Errorf("str node %v not found: %w", strID, ErrNodeNotFound)
	}
	if _, ok := n.(*StrNode); !ok {
		return nil, fmt.Errorf("node %v is not a str node: %w", strID, ErrWrongNodeType)
	}

	clock := d.model.Clock
	delOp := DelOp(strID, spans)
	patch := NewPatchFromClock(clock, []Operation{delOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// ArrInsert inserts elements into an array node after the given reference.
// If ref is the arr node's own ID, elements are inserted at the beginning.
// nodeIDs are the IDs of nodes to insert as array elements. They must be younger
// than the array.
func (d *Document) ArrInsert(arrID ID, ref ID, nodeIDs []ID) (*Patch, error) {
	n := d.model.Index.Get(arrID)
	if n == nil {
		return nil, fmt.Errorf("arr node %v not found: %w", arrID, ErrNodeNotFound)
	}
	if _, ok := n.(*ArrNode); !ok {
		return nil, fmt.Errorf("node %v is not an arr node: %w", arrID, ErrWrongNodeType)
	}

	if len(nodeIDs) == 0 {
		return nil, ErrEmptyInput
	}
	for _, id := range nodeIDs {
		if err := d.checkLink(arrID, id, ZeroID); err != nil {
			return nil, err
		}
	}
	clock := d.model.Clock
	insOp := InsArrOp(arrID, ref, nodeIDs)
	patch := NewPatchFromClock(clock, []Operation{insOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// ArrUpdate updates an existing array element identified by ref.
// ref must be the element ID inside the array RGA sequence; if there is no such
// element, or it was deleted, nothing changes. valueID must be younger than the
// array and the current value.
func (d *Document) ArrUpdate(arrID ID, ref ID, valueID ID) (*Patch, error) {
	n := d.model.Index.Get(arrID)
	if n == nil {
		return nil, fmt.Errorf("arr node %v not found: %w", arrID, ErrNodeNotFound)
	}
	arr, ok := n.(*ArrNode)
	if !ok {
		return nil, fmt.Errorf("node %v is not an arr node: %w", arrID, ErrWrongNodeType)
	}
	current := ZeroID
	for _, c := range arr.Chunks {
		if !c.IsDeleted && c.containsID(ref) {
			current = c.Data[ref.Seq-c.ID.Seq]
		}
	}
	if err := d.checkLink(arrID, valueID, current); err != nil {
		return nil, err
	}

	clock := d.model.Clock
	updOp := UpdArrOp(arrID, ref, valueID)
	patch := NewPatchFromClock(clock, []Operation{updOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// ArrDelete deletes elements from an array node.
func (d *Document) ArrDelete(arrID ID, spans []IDSpan) (*Patch, error) {
	n := d.model.Index.Get(arrID)
	if n == nil {
		return nil, fmt.Errorf("arr node %v not found: %w", arrID, ErrNodeNotFound)
	}
	if _, ok := n.(*ArrNode); !ok {
		return nil, fmt.Errorf("node %v is not an arr node: %w", arrID, ErrWrongNodeType)
	}

	clock := d.model.Clock
	delOp := DelOp(arrID, spans)
	patch := NewPatchFromClock(clock, []Operation{delOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// SetRootVec creates a new vector as the root of the document and returns
// its ID and the patch that was applied.
func (d *Document) SetRootVec() (ID, *Patch, error) {
	clock := d.model.Clock
	vecOp := NewVecOp()
	vecID := clock.CurrentID()
	insOp := InsValOp(ZeroID, vecID)
	patch := NewPatchFromClock(clock, []Operation{vecOp, insOp})
	if err := d.model.Apply(patch); err != nil {
		return ZeroID, nil, err
	}
	return vecID, patch, nil
}

// SetRootBin creates a new binary blob as the root of the document and returns
// its ID and the patch that was applied.
func (d *Document) SetRootBin() (ID, *Patch, error) {
	clock := d.model.Clock
	binOp := NewBinOp()
	binID := clock.CurrentID()
	insOp := InsValOp(ZeroID, binID)
	patch := NewPatchFromClock(clock, []Operation{binOp, insOp})
	if err := d.model.Apply(patch); err != nil {
		return ZeroID, nil, err
	}
	return binID, patch, nil
}

// CreateVec creates a new vector node and returns its ID and the patch.
func (d *Document) CreateVec() (ID, *Patch, error) {
	clock := d.model.Clock
	vecOp := NewVecOp()
	vecID := clock.CurrentID()
	patch := NewPatchFromClock(clock, []Operation{vecOp})
	if err := d.model.Apply(patch); err != nil {
		return ZeroID, nil, err
	}
	return vecID, patch, nil
}

// CreateBin creates a new binary blob node and returns its ID and the patch.
func (d *Document) CreateBin() (ID, *Patch, error) {
	clock := d.model.Clock
	binOp := NewBinOp()
	binID := clock.CurrentID()
	patch := NewPatchFromClock(clock, []Operation{binOp})
	if err := d.model.Apply(patch); err != nil {
		return ZeroID, nil, err
	}
	return binID, patch, nil
}

// VecSet sets an index in a vector node to a constant value.
// Returns the patch that was applied.
func (d *Document) VecSet(vecID ID, index int, value any) (*Patch, error) {
	n := d.model.Index.Get(vecID)
	if n == nil {
		return nil, fmt.Errorf("vec node %v not found: %w", vecID, ErrNodeNotFound)
	}
	if _, ok := n.(*VecNode); !ok {
		return nil, fmt.Errorf("node %v is not a vec node: %w", vecID, ErrWrongNodeType)
	}
	if index < 0 || index > 255 {
		return nil, fmt.Errorf("index %d: %w", index, ErrIndexOutOfRange)
	}
	clock := d.model.Clock
	conOp := NewConOp(value)
	conID := clock.CurrentID()
	insOp := InsVecOp(vecID, []VecEntry{{Index: index, Value: conID}})
	patch := NewPatchFromClock(clock, []Operation{conOp, insOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// VecSetNode sets an index in a vector node to reference another node, which must
// be younger than the vector and the current value.
// Returns the patch that was applied.
func (d *Document) VecSetNode(vecID ID, index int, nodeID ID) (*Patch, error) {
	n := d.model.Index.Get(vecID)
	if n == nil {
		return nil, fmt.Errorf("vec node %v not found: %w", vecID, ErrNodeNotFound)
	}
	if _, ok := n.(*VecNode); !ok {
		return nil, fmt.Errorf("node %v is not a vec node: %w", vecID, ErrWrongNodeType)
	}
	if index < 0 || index > 255 {
		return nil, fmt.Errorf("index %d: %w", index, ErrIndexOutOfRange)
	}
	if err := d.checkLink(vecID, nodeID, n.(*VecNode).Map[index]); err != nil {
		return nil, err
	}
	clock := d.model.Clock
	insOp := InsVecOp(vecID, []VecEntry{{Index: index, Value: nodeID}})
	patch := NewPatchFromClock(clock, []Operation{insOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// BinInsert inserts binary data into a binary node after the given reference position.
// If ref is the bin node's own ID, data is inserted at the beginning.
func (d *Document) BinInsert(binID ID, ref ID, data []byte) (*Patch, error) {
	n := d.model.Index.Get(binID)
	if n == nil {
		return nil, fmt.Errorf("bin node %v not found: %w", binID, ErrNodeNotFound)
	}
	if _, ok := n.(*BinNode); !ok {
		return nil, fmt.Errorf("node %v is not a bin node: %w", binID, ErrWrongNodeType)
	}
	if len(data) == 0 {
		return nil, ErrEmptyInput
	}
	clock := d.model.Clock
	insOp := InsBinOp(binID, ref, data)
	patch := NewPatchFromClock(clock, []Operation{insOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// BinDelete deletes bytes from a binary node.
func (d *Document) BinDelete(binID ID, spans []IDSpan) (*Patch, error) {
	n := d.model.Index.Get(binID)
	if n == nil {
		return nil, fmt.Errorf("bin node %v not found: %w", binID, ErrNodeNotFound)
	}
	if _, ok := n.(*BinNode); !ok {
		return nil, fmt.Errorf("node %v is not a bin node: %w", binID, ErrWrongNodeType)
	}
	clock := d.model.Clock
	delOp := DelOp(binID, spans)
	patch := NewPatchFromClock(clock, []Operation{delOp})
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// Fork creates a new document that is an independent copy of this document
// with a new session ID. Both documents share the same state but can be
// edited independently and later merged.
func (d *Document) Fork(newSessionID uint64) *Document {
	newDoc := NewDocument(newSessionID)
	// Copy the root
	newDoc.model.Root.Value = d.model.Root.Value
	// Copy all nodes from the index
	for id, node := range d.model.Index.Nodes() {
		newDoc.model.Index.Set(id, cloneNode(node))
	}
	// Set clock to be at least as advanced
	newDoc.model.Clock.Seq = d.model.Clock.Seq
	// Copy peer tracking
	for sid, seq := range d.model.Peers {
		newDoc.model.Peers[sid] = seq
	}
	// Record original session as a known peer
	newDoc.model.Peers[d.model.Clock.SessionID] = d.model.Clock.Seq - 1
	return newDoc
}

// cloneNode creates a deep copy of a node.
func cloneNode(n Node) Node {
	switch node := n.(type) {
	case *ConNode:
		return &ConNode{ID: node.ID, Value: node.Value}
	case *ValNode:
		return &ValNode{ID: node.ID, Value: node.Value}
	case *ObjNode:
		newMap := make(map[string]ID, len(node.Map))
		for k, v := range node.Map {
			newMap[k] = v
		}
		return &ObjNode{ID: node.ID, Map: newMap}
	case *VecNode:
		newMap := make(map[int]ID, len(node.Map))
		for k, v := range node.Map {
			newMap[k] = v
		}
		return &VecNode{ID: node.ID, Map: newMap}
	case *StrNode:
		chunks := make([]*RGAChunk[string], len(node.Chunks))
		for i, c := range node.Chunks {
			chunks[i] = &RGAChunk[string]{
				ID:        c.ID,
				Data:      c.Data,
				IsDeleted: c.IsDeleted,
				Span:      c.Span,
			}
		}
		return &StrNode{ID: node.ID, Chunks: chunks}
	case *BinNode:
		chunks := make([]*RGAChunk[[]byte], len(node.Chunks))
		for i, c := range node.Chunks {
			data := make([]byte, len(c.Data))
			copy(data, c.Data)
			chunks[i] = &RGAChunk[[]byte]{
				ID:        c.ID,
				Data:      data,
				IsDeleted: c.IsDeleted,
				Span:      c.Span,
			}
		}
		return &BinNode{ID: node.ID, Chunks: chunks}
	case *ArrNode:
		chunks := make([]*RGAChunk[[]ID], len(node.Chunks))
		for i, c := range node.Chunks {
			data := make([]ID, len(c.Data))
			copy(data, c.Data)
			chunks[i] = &RGAChunk[[]ID]{
				ID:        c.ID,
				Data:      data,
				IsDeleted: c.IsDeleted,
				Span:      c.Span,
			}
		}
		return &ArrNode{ID: node.ID, Chunks: chunks}
	default:
		return n
	}
}
