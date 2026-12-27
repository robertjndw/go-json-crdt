package crdt

import "fmt"

// Tx collects the operations of one atomic patch. It is a PatchBuilder with
// additional helpers that address content by key or by offset. These helpers
// see the effect of the operations already added to the transaction.
//
// A Tx is only valid inside the function it is passed to, and Flush must not be
// called on it.
type Tx struct {
	*PatchBuilder
	model *Model

	// Nodes are edited in place by Model.Apply, so the document's own nodes are
	// left alone until the patch is complete. A node that was already edited in
	// this transaction is copied into scratch as soon as it is read again.
	scratch  *Model
	replayed int          // number of ops looked at so far
	pending  map[ID][]int // ops on nodes that are not in scratch
}

// BuildPatch runs fn and returns the resulting patch without applying it.
// If fn returns an error, or adds no operations, the patch is nil. The document,
// including its clock, is never changed.
//
// Apply the patch, or throw it away, before making the next local edit: until
// then, that edit would get the same IDs, and one of the two would be lost.
func (d *Document) BuildPatch(fn func(tx *Tx) error) (*Patch, error) {
	clock, tick := *d.model.Clock, d.model.Tick
	tx := &Tx{
		PatchBuilder: NewPatchBuilder(&clock),
		model:        d.model,
		scratch:      &Model{Index: NewIndex()},
		pending:      make(map[ID][]int),
	}
	start := tx.startID
	if err := fn(tx); err != nil {
		return nil, err
	}
	if tx.startID != start || d.model.Clock.CurrentID() != start || d.model.Tick != tick {
		return nil, ErrTxInterference
	}
	return tx.Flush(), nil
}

// Transaction runs fn and applies everything it did as a single patch. If fn
// returns an error, nothing is applied and no clock ticks are consumed. The
// returned patch is nil if fn added no operations.
func (d *Document) Transaction(fn func(tx *Tx) error) (*Patch, error) {
	patch, err := d.BuildPatch(fn)
	if err != nil || patch == nil {
		return nil, err
	}
	if err := d.model.Apply(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

// Model returns the document as it was before the transaction. It must not be
// modified.
func (tx *Tx) Model() *Model { return tx.model }

// node returns the node as it is after the operations added so far.
func (tx *Tx) node(id ID) Node {
	for ; tx.replayed < len(tx.ops); tx.replayed++ {
		op := &tx.ops[tx.replayed]
		if op.Op <= OpNewArr || tx.scratch.Index.Has(op.Node) {
			tx.scratch.applyOp(op)
		} else {
			tx.pending[op.Node] = append(tx.pending[op.Node], tx.replayed)
		}
	}
	if n := tx.scratch.Index.Get(id); n != nil {
		return n
	}
	n := tx.model.Index.Get(id)
	if n == nil || len(tx.pending[id]) == 0 {
		return n
	}
	n = cloneNode(n)
	tx.scratch.Index.Set(id, n)
	for _, i := range tx.pending[id] {
		tx.scratch.applyOp(&tx.ops[i])
	}
	delete(tx.pending, id)
	return n
}

func txNode[N Node](tx *Tx, id ID) (N, error) {
	n := tx.node(id)
	typed, ok := n.(N)
	switch {
	case n == nil:
		return typed, fmt.Errorf("node %v: %w", id, ErrNodeNotFound)
	case !ok:
		return typed, fmt.Errorf("node %v is a %s node: %w", id, n.NodeType(), ErrWrongNodeType)
	}
	return typed, nil
}

// ObjSet sets a key in an object to a constant value.
// Use SetObj to store other nodes, such as the result of JSON.
func (tx *Tx) ObjSet(objID ID, key string, value any) error {
	if _, err := txNode[*ObjNode](tx, objID); err != nil {
		return err
	}
	tx.SetObj(objID, []ObjEntry{{Key: key, Value: tx.Con(value)}})
	return nil
}

// ObjDelete deletes a key from an object by setting it to undefined.
func (tx *Tx) ObjDelete(objID ID, key string) error {
	return tx.ObjSet(objID, key, Undefined{})
}

// StrInsertAt inserts text at an offset counted in UTF-16 code units.
func (tx *Tx) StrInsertAt(strID ID, offset int, text string) error {
	if text == "" {
		return ErrEmptyInput
	}
	return tx.StrReplaceRange(strID, offset, 0, text)
}

// StrDeleteRange deletes length UTF-16 code units starting at offset.
func (tx *Tx) StrDeleteRange(strID ID, offset, length int) error {
	return tx.StrReplaceRange(strID, offset, length, "")
}

// StrReplaceRange replaces length UTF-16 code units starting at offset by text.
// Neither end of the range may lie inside a surrogate pair.
func (tx *Tx) StrReplaceRange(strID ID, offset, length int, text string) error {
	n, err := txNode[*StrNode](tx, strID)
	if err != nil {
		return err
	}
	ref, spans, err := rgaResolveRange(strID, n.Chunks, offset, length)
	if err != nil {
		return err
	}
	if n.insideSurrogatePair(offset) || length > 0 && n.insideSurrogatePair(offset+length) {
		return ErrSurrogateBoundary
	}
	if len(spans) > 0 {
		tx.Del(strID, spans)
	}
	tx.InsStr(strID, ref, text)
	return nil
}

// BinInsertAt inserts data at a byte offset.
func (tx *Tx) BinInsertAt(binID ID, offset int, data []byte) error {
	if len(data) == 0 {
		return ErrEmptyInput
	}
	return tx.binReplace(binID, offset, 0, data)
}

// BinDeleteRange deletes length bytes starting at offset.
func (tx *Tx) BinDeleteRange(binID ID, offset, length int) error {
	return tx.binReplace(binID, offset, length, nil)
}

func (tx *Tx) binReplace(binID ID, offset, length int, data []byte) error {
	n, err := txNode[*BinNode](tx, binID)
	if err != nil {
		return err
	}
	ref, spans, err := rgaResolveRange(binID, n.Chunks, offset, length)
	if err != nil {
		return err
	}
	if len(spans) > 0 {
		tx.Del(binID, spans)
	}
	tx.InsBin(binID, ref, data)
	return nil
}

// ArrInsertAt inserts nodes as array elements at an index. It returns
// ErrNodeTooOld for nodes that were created before the array.
func (tx *Tx) ArrInsertAt(arrID ID, index int, nodeIDs []ID) error {
	if len(nodeIDs) == 0 {
		return ErrEmptyInput
	}
	return tx.arrReplace(arrID, index, 0, nodeIDs)
}

// ArrDeleteRange deletes length array elements starting at index.
func (tx *Tx) ArrDeleteRange(arrID ID, index, length int) error {
	return tx.arrReplace(arrID, index, length, nil)
}

func (tx *Tx) arrReplace(arrID ID, index, length int, nodeIDs []ID) error {
	n, err := txNode[*ArrNode](tx, arrID)
	if err != nil {
		return err
	}
	ref, spans, err := rgaResolveRange(arrID, n.Chunks, index, length)
	if err != nil {
		return err
	}
	for _, id := range nodeIDs {
		if !id.GreaterThan(arrID) {
			return fmt.Errorf("node %v: %w", id, ErrNodeTooOld)
		}
	}
	if len(spans) > 0 {
		tx.Del(arrID, spans)
	}
	tx.InsArr(arrID, ref, nodeIDs)
	return nil
}

// The methods below run a single Tx helper as its own transaction. Deleting an
// empty range is allowed and yields a nil patch.

// StrInsertAt inserts text at an offset counted in UTF-16 code units.
func (d *Document) StrInsertAt(strID ID, offset int, text string) (*Patch, error) {
	return d.Transaction(func(tx *Tx) error { return tx.StrInsertAt(strID, offset, text) })
}

// StrDeleteRange deletes length UTF-16 code units starting at offset.
func (d *Document) StrDeleteRange(strID ID, offset, length int) (*Patch, error) {
	return d.Transaction(func(tx *Tx) error { return tx.StrDeleteRange(strID, offset, length) })
}

// StrReplaceRange replaces length UTF-16 code units starting at offset by text.
func (d *Document) StrReplaceRange(strID ID, offset, length int, text string) (*Patch, error) {
	return d.Transaction(func(tx *Tx) error { return tx.StrReplaceRange(strID, offset, length, text) })
}

// BinInsertAt inserts data at a byte offset.
func (d *Document) BinInsertAt(binID ID, offset int, data []byte) (*Patch, error) {
	return d.Transaction(func(tx *Tx) error { return tx.BinInsertAt(binID, offset, data) })
}

// BinDeleteRange deletes length bytes starting at offset.
func (d *Document) BinDeleteRange(binID ID, offset, length int) (*Patch, error) {
	return d.Transaction(func(tx *Tx) error { return tx.BinDeleteRange(binID, offset, length) })
}

// ArrInsertAt inserts nodes as array elements at an index.
func (d *Document) ArrInsertAt(arrID ID, index int, nodeIDs []ID) (*Patch, error) {
	return d.Transaction(func(tx *Tx) error { return tx.ArrInsertAt(arrID, index, nodeIDs) })
}

// ArrDeleteRange deletes length array elements starting at index.
func (d *Document) ArrDeleteRange(arrID ID, index, length int) (*Patch, error) {
	return d.Transaction(func(tx *Tx) error { return tx.ArrDeleteRange(arrID, index, length) })
}
