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
func NewDocument(sessionID uint64) *Document {
	return &Document{
		model: NewModel(sessionID),
	}
}

// Model returns the underlying Model for advanced operations.
func (d *Document) Model() *Model {
	return d.model
}

// View returns the current JSON-like view of the document.
func (d *Document) View() interface{} {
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
func (d *Document) SetRoot(value interface{}) (*Patch, error) {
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
func (d *Document) ObjSet(objID ID, key string, value interface{}) (*Patch, error) {
	n := d.model.Index.Get(objID)
	if n == nil {
		return nil, fmt.Errorf("object node %s not found", objID.String())
	}
	if _, ok := n.(*ObjNode); !ok {
		return nil, fmt.Errorf("node %s is not an obj node", objID.String())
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

// ObjSetNode sets a key in an object node to reference another node.
// Returns the patch that was applied.
func (d *Document) ObjSetNode(objID ID, key string, nodeID ID) (*Patch, error) {
	n := d.model.Index.Get(objID)
	if n == nil {
		return nil, fmt.Errorf("object node %s not found", objID.String())
	}
	if _, ok := n.(*ObjNode); !ok {
		return nil, fmt.Errorf("node %s is not an obj node", objID.String())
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
		return nil, fmt.Errorf("object node %s not found", objID.String())
	}
	if _, ok := n.(*ObjNode); !ok {
		return nil, fmt.Errorf("node %s is not an obj node", objID.String())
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
func (d *Document) CreateCon(value interface{}) (ID, *Patch, error) {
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
		return nil, fmt.Errorf("str node %s not found", strID.String())
	}
	if _, ok := n.(*StrNode); !ok {
		return nil, fmt.Errorf("node %s is not a str node", strID.String())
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
		return nil, fmt.Errorf("str node %s not found", strID.String())
	}
	if _, ok := n.(*StrNode); !ok {
		return nil, fmt.Errorf("node %s is not a str node", strID.String())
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
// nodeIDs are the IDs of nodes to insert as array elements.
func (d *Document) ArrInsert(arrID ID, ref ID, nodeIDs []ID) (*Patch, error) {
	n := d.model.Index.Get(arrID)
	if n == nil {
		return nil, fmt.Errorf("arr node %s not found", arrID.String())
	}
	if _, ok := n.(*ArrNode); !ok {
		return nil, fmt.Errorf("node %s is not an arr node", arrID.String())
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
// ref must be the element ID inside the array RGA sequence.
func (d *Document) ArrUpdate(arrID ID, ref ID, valueID ID) (*Patch, error) {
	n := d.model.Index.Get(arrID)
	if n == nil {
		return nil, fmt.Errorf("arr node %s not found", arrID.String())
	}
	if _, ok := n.(*ArrNode); !ok {
		return nil, fmt.Errorf("node %s is not an arr node", arrID.String())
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
		return nil, fmt.Errorf("arr node %s not found", arrID.String())
	}
	if _, ok := n.(*ArrNode); !ok {
		return nil, fmt.Errorf("node %s is not an arr node", arrID.String())
	}

	clock := d.model.Clock
	delOp := DelOp(arrID, spans)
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
