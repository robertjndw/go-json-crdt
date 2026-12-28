package crdt

import (
	"slices"
	"sort"
)

// PatchBuilder provides an ergonomic API for constructing JSON CRDT patches.
// It wraps a Clock and accumulates operations, automatically assigning IDs
// and advancing the clock as operations are added. Slices passed to it are copied
// and can be used again.
//
// Usage:
//
//	b := NewPatchBuilder(clock)
//	objID := b.Obj()
//	conID := b.Con("hello")
//	b.SetObj(objID, []ObjEntry{{Key: "greeting", Value: conID}})
//	b.SetVal(ZeroID, objID)
//	patch := b.Flush()
type PatchBuilder struct {
	startID ID
	clock   *Clock
	ops     []Operation
}

// NewPatchBuilder creates a new PatchBuilder that uses the given clock to
// generate operation IDs. The clock is advanced as operations are added.
func NewPatchBuilder(clock *Clock) *PatchBuilder {
	return &PatchBuilder{
		startID: clock.CurrentID(),
		clock:   clock,
	}
}

// Len returns the number of operations accumulated so far.
func (b *PatchBuilder) Len() int {
	return len(b.ops)
}

// nextID advances the clock by span ticks and returns the starting ID.
func (b *PatchBuilder) nextID(span int) ID {
	return b.clock.Advance(uint64(span))
}

// --- new operations ---

// Con creates a new constant node with the given value.
// Returns the ID of the new con node.
func (b *PatchBuilder) Con(value any) ID {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpNewCon, ID: id, Value: value})
	return id
}

// Val creates a new LWW-Value node.
// Returns the ID of the new val node.
func (b *PatchBuilder) Val() ID {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpNewVal, ID: id})
	return id
}

// Obj creates a new LWW-Object node.
// Returns the ID of the new obj node.
func (b *PatchBuilder) Obj() ID {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpNewObj, ID: id})
	return id
}

// Vec creates a new LWW-Vector node.
// Returns the ID of the new vec node.
func (b *PatchBuilder) Vec() ID {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpNewVec, ID: id})
	return id
}

// Str creates a new RGA-String node.
// Returns the ID of the new str node.
func (b *PatchBuilder) Str() ID {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpNewStr, ID: id})
	return id
}

// Bin creates a new RGA-Binary node.
// Returns the ID of the new bin node.
func (b *PatchBuilder) Bin() ID {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpNewBin, ID: id})
	return id
}

// Arr creates a new RGA-Array node.
// Returns the ID of the new arr node.
func (b *PatchBuilder) Arr() ID {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpNewArr, ID: id})
	return id
}

// --- ins operations ---

// SetVal updates the value of a val node (LWW semantics).
// node is the target val node ID, value is the new value reference.
func (b *PatchBuilder) SetVal(node ID, value ID) {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpInsVal, ID: id, Node: node, InsValID: value})
}

// SetObj inserts or updates key-value pairs in an obj node.
func (b *PatchBuilder) SetObj(node ID, entries []ObjEntry) {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpInsObj, ID: id, Node: node, ObjEntries: slices.Clone(entries)})
}

// SetVec inserts or updates index-value pairs in a vec node.
func (b *PatchBuilder) SetVec(node ID, entries []VecEntry) {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpInsVec, ID: id, Node: node, VecEntries: slices.Clone(entries)})
}

// InsStr inserts text into a str node after the given reference.
// Returns the ID of the first inserted character, or ref if data is empty, in which
// case no operation is added.
func (b *PatchBuilder) InsStr(node ID, ref ID, data string) ID {
	data = toValidUTF8(data)
	span := utf16Len(data)
	if span == 0 {
		return ref
	}
	id := b.nextID(span)
	b.ops = append(b.ops, Operation{Op: OpInsStr, ID: id, Node: node, Ref: ref, StrData: data})
	return id
}

// InsBin inserts binary data into a bin node after the given reference.
// Returns the ID of the first inserted byte, or ref if data is empty, in which
// case no operation is added.
func (b *PatchBuilder) InsBin(node ID, ref ID, data []byte) ID {
	span := len(data)
	if span == 0 {
		return ref
	}
	id := b.nextID(span)
	b.ops = append(b.ops, Operation{Op: OpInsBin, ID: id, Node: node, Ref: ref, BinData: slices.Clone(data)})
	return id
}

// InsArr inserts element references into an arr node after the given reference.
// Returns the ID of the first inserted element, or ref if data is empty, in which
// case no operation is added.
func (b *PatchBuilder) InsArr(node ID, ref ID, data []ID) ID {
	span := len(data)
	if span == 0 {
		return ref
	}
	id := b.nextID(span)
	b.ops = append(b.ops, Operation{Op: OpInsArr, ID: id, Node: node, Ref: ref, ArrData: slices.Clone(data)})
	return id
}

// UpdArr updates an existing array element in-place.
func (b *PatchBuilder) UpdArr(node ID, ref ID, value ID) {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpUpdArr, ID: id, Node: node, Ref: ref, UpdArrID: value})
}

// Del deletes elements from an RGA node (str, bin, or arr).
func (b *PatchBuilder) Del(node ID, spans []IDSpan) {
	id := b.nextID(1)
	b.ops = append(b.ops, Operation{Op: OpDel, ID: id, Node: node, Spans: slices.Clone(spans)})
}

// Nop advances the clock without performing any operation.
func (b *PatchBuilder) Nop(length int) {
	if length < 1 {
		length = 1
	}
	id := b.nextID(length)
	b.ops = append(b.ops, Operation{Op: OpNop, ID: id, NopLen: length})
}

// --- convenience methods ---

// NodeKind selects how JSONWithOptions represents a value.
type NodeKind int

const (
	// KindDefault maps objects to obj, arrays to arr and everything else to con.
	KindDefault NodeKind = iota
	// KindCon stores the whole value, even an object or array, as one constant.
	KindCon
	// KindStr makes a string collaboratively editable. Other values are treated
	// as KindDefault.
	KindStr
	// KindVal wraps the default representation in a val register.
	KindVal
)

// JSONOptions configures JSONWithOptions.
type JSONOptions struct {
	// Kind is called for every value, containers included, with its path: string
	// object keys and int array indices. The path is only valid during the call.
	Kind func(path []any, value any) NodeKind
}

// JSON recursively encodes a Go value as CRDT nodes.
// Supported types: map[string]any -> obj, []any -> arr,
// all other types -> con.
// Returns the ID of the top-level node created.
func (b *PatchBuilder) JSON(value any) ID {
	return b.JSONWithOptions(value, JSONOptions{})
}

// JSONWithOptions is like JSON but lets the caller choose the representation of
// individual values, for example to make free-text fields collaborative while
// IDs, dates and numbers remain constants.
func (b *PatchBuilder) JSONWithOptions(value any, opts JSONOptions) ID {
	return b.json(nil, value, opts)
}

func (b *PatchBuilder) json(path []any, value any, opts JSONOptions) ID {
	kind := KindDefault
	if opts.Kind != nil {
		kind = opts.Kind(path, value)
	}
	switch kind {
	case KindCon:
		return b.Con(value)
	case KindStr:
		if s, ok := value.(string); ok {
			strID := b.Str()
			b.InsStr(strID, strID, s)
			return strID
		}
	case KindVal:
		valID := b.Val()
		b.SetVal(valID, b.jsonDefault(path, value, opts))
		return valID
	}
	return b.jsonDefault(path, value, opts)
}

func (b *PatchBuilder) jsonDefault(path []any, value any, opts JSONOptions) ID {
	switch v := value.(type) {
	case map[string]any:
		objID := b.Obj()
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys) // equal input yields an equal patch
		entries := make([]ObjEntry, 0, len(v))
		for _, key := range keys {
			entries = append(entries, ObjEntry{Key: key, Value: b.json(append(path, key), v[key], opts)})
		}
		if len(entries) > 0 {
			b.SetObj(objID, entries)
		}
		return objID
	case []any:
		arrID := b.Arr()
		elemIDs := make([]ID, 0, len(v))
		for i, item := range v {
			elemIDs = append(elemIDs, b.json(append(path, i), item, opts))
		}
		b.InsArr(arrID, arrID, elemIDs)
		return arrID
	default:
		return b.Con(value)
	}
}

// Root is a convenience that creates a node from a JSON value and sets it
// as the document root value. Returns the ID of the created node.
func (b *PatchBuilder) Root(value any) ID {
	nodeID := b.JSON(value)
	b.SetVal(ZeroID, nodeID)
	return nodeID
}

// Flush returns the accumulated patch and resets the builder for the next batch.
// Returns nil if no operations were accumulated, for example because all inserted
// text was empty. Do not apply that: Model.Apply returns ErrNilPatch.
func (b *PatchBuilder) Flush() *Patch {
	if len(b.ops) == 0 {
		return nil
	}
	p := &Patch{
		ID:  b.startID,
		Ops: b.ops,
	}
	b.ops = nil
	b.startID = b.clock.CurrentID()
	return p
}
