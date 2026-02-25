package crdt

// Undefined is a sentinel type representing the JSON CRDT "undefined" value.
// It is distinct from JSON null, which is represented by Go's nil.
// Use IsUndefined() to test whether a View() result is undefined.
type Undefined struct{}

// String implements fmt.Stringer for Undefined.
func (u Undefined) String() string { return "undefined" }

// IsUndefined returns true if the given value is the CRDT undefined sentinel.
// Use this to distinguish undefined (no value set) from JSON null in View() output.
func IsUndefined(v interface{}) bool {
	_, ok := v.(Undefined)
	return ok
}

// utf16Len returns the number of UTF-16 code units needed to encode a Go string.
// Characters outside the Basic Multilingual Plane (U+10000 and above) require
// two UTF-16 code units (a surrogate pair).
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// splitStringAtUTF16Offset splits a Go string at the given UTF-16 code unit offset.
// Returns the left and right parts of the string.
func splitStringAtUTF16Offset(s string, utf16Offset int) (string, string) {
	count := 0
	for i, r := range s {
		if count == utf16Offset {
			return s[:i], s[i:]
		}
		if r >= 0x10000 {
			count += 2
		} else {
			count++
		}
	}
	return s, ""
}

// Node is the interface that all JSON CRDT node types implement.
// Each node is a CRDT powered by one of three algorithms:
// Constant, Last-Write-Wins (LWW), or Replicated Growable Array (RGA).
type Node interface {
	// NodeID returns the unique identifier of this node.
	NodeID() ID
	// NodeType returns the type name of this node ("con", "val", "obj", "vec", "str", "bin", "arr").
	NodeType() string
	// View returns the JSON-like view of this node, resolving references through the index.
	View(index *Index) interface{}
}

// Index maps logical timestamps to CRDT nodes, enabling fast lookup by ID.
type Index struct {
	nodes map[ID]Node
}

// NewIndex creates a new empty index.
func NewIndex() *Index {
	return &Index{
		nodes: make(map[ID]Node),
	}
}

// Get retrieves a node by its ID. Returns nil if not found.
func (idx *Index) Get(id ID) Node {
	return idx.nodes[id]
}

// Set adds or replaces a node in the index.
func (idx *Index) Set(id ID, node Node) {
	idx.nodes[id] = node
}

// Has returns true if a node with the given ID exists in the index.
func (idx *Index) Has(id ID) bool {
	_, ok := idx.nodes[id]
	return ok
}

// Len returns the number of nodes in the index.
func (idx *Index) Len() int {
	return len(idx.nodes)
}

// Delete removes a node from the index by its ID.
func (idx *Index) Delete(id ID) {
	delete(idx.nodes, id)
}

// Nodes returns an iterator function over all nodes in the index.
// Usage: for id, node := range idx.Nodes() { ... }
func (idx *Index) Nodes() map[ID]Node {
	return idx.nodes
}

// ---------- con (Constant) Node ----------

// ConNode represents an immutable constant value.
// The value is set at creation time and cannot be changed.
type ConNode struct {
	ID    ID
	Value interface{} // Any JSON/CBOR value, nil for JSON null, or Undefined{} for undefined
}

func (n *ConNode) NodeID() ID       { return n.ID }
func (n *ConNode) NodeType() string { return "con" }
func (n *ConNode) View(_ *Index) interface{} {
	// Undefined{} is returned as-is so callers can distinguish it from JSON null (nil).
	// JSON null is represented by Go nil.
	return n.Value
}

// ---------- val (LWW-Value) Node ----------

// ValNode represents a mutable last-write-wins value.
// It stores a reference (ID) to another CRDT node.
type ValNode struct {
	ID    ID
	Value ID // Reference to another node
}

func (n *ValNode) NodeID() ID       { return n.ID }
func (n *ValNode) NodeType() string { return "val" }
func (n *ValNode) View(index *Index) interface{} {
	if n.Value.IsZero() {
		return Undefined{} // points to virtual con 0.0 {undefined}
	}
	target := index.Get(n.Value)
	if target == nil {
		return Undefined{} // referenced node not found, treat as undefined
	}
	return target.View(index)
}

// ---------- obj (LWW-Object) Node ----------

// ObjNode represents a mutable map of string keys to node references.
// Each key is an independent LWW register.
type ObjNode struct {
	ID  ID
	Map map[string]ID // key -> node ID
}

func NewObjNode(id ID) *ObjNode {
	return &ObjNode{
		ID:  id,
		Map: make(map[string]ID),
	}
}

func (n *ObjNode) NodeID() ID       { return n.ID }
func (n *ObjNode) NodeType() string { return "obj" }
func (n *ObjNode) View(index *Index) interface{} {
	result := make(map[string]interface{})
	for key, nodeID := range n.Map {
		target := index.Get(nodeID)
		if target == nil {
			continue
		}
		v := target.View(index)
		// Omit undefined values (distinct from JSON null)
		if IsUndefined(v) {
			continue
		}
		result[key] = v
	}
	return result
}

// ---------- vec (LWW-Vector) Node ----------

// VecNode represents a mutable vector (fixed-size array without gaps).
// Indices are 0-255. Each index is an independent LWW register.
type VecNode struct {
	ID  ID
	Map map[int]ID // index -> node ID
}

func NewVecNode(id ID) *VecNode {
	return &VecNode{
		ID:  id,
		Map: make(map[int]ID),
	}
}

func (n *VecNode) NodeID() ID       { return n.ID }
func (n *VecNode) NodeType() string { return "vec" }
func (n *VecNode) View(index *Index) interface{} {
	if len(n.Map) == 0 {
		return []interface{}{}
	}
	maxIdx := 0
	for idx := range n.Map {
		if idx > maxIdx {
			maxIdx = idx
		}
	}
	result := make([]interface{}, maxIdx+1)
	for i := range result {
		if nodeID, ok := n.Map[i]; ok {
			target := index.Get(nodeID)
			if target != nil {
				result[i] = target.View(index)
			}
		}
		// gaps remain nil (undefined)
	}
	return result
}

// ---------- str (RGA-String) Node ----------

// StrNode represents a mutable string using the RGA algorithm.
// Each element is a UTF-16 code unit per the spec.
type StrNode struct {
	ID     ID
	Chunks []*RGAChunk[string] // Sorted list of RGA chunks
}

func NewStrNode(id ID) *StrNode {
	return &StrNode{
		ID:     id,
		Chunks: nil,
	}
}

func (n *StrNode) NodeID() ID       { return n.ID }
func (n *StrNode) NodeType() string { return "str" }
func (n *StrNode) View(_ *Index) interface{} {
	var result string
	for _, chunk := range n.Chunks {
		if !chunk.IsDeleted {
			result += chunk.Data
		}
	}
	return result
}

// Len returns the number of visible (non-deleted) UTF-16 code units.
func (n *StrNode) Len() int {
	count := 0
	for _, chunk := range n.Chunks {
		if !chunk.IsDeleted {
			count += utf16Len(chunk.Data)
		}
	}
	return count
}

// ---------- bin (RGA-Binary) Node ----------

// BinNode represents a mutable binary blob using the RGA algorithm.
// Each element is a single octet (byte).
type BinNode struct {
	ID     ID
	Chunks []*RGAChunk[[]byte]
}

func NewBinNode(id ID) *BinNode {
	return &BinNode{
		ID:     id,
		Chunks: nil,
	}
}

func (n *BinNode) NodeID() ID       { return n.ID }
func (n *BinNode) NodeType() string { return "bin" }
func (n *BinNode) View(_ *Index) interface{} {
	var result []byte
	for _, chunk := range n.Chunks {
		if !chunk.IsDeleted {
			result = append(result, chunk.Data...)
		}
	}
	return result
}

// ---------- arr (RGA-Array) Node ----------

// ArrNode represents a mutable ordered list of node references using the RGA algorithm.
// Each element is a logical timestamp referencing another CRDT node.
type ArrNode struct {
	ID     ID
	Chunks []*RGAChunk[[]ID]
}

func NewArrNode(id ID) *ArrNode {
	return &ArrNode{
		ID:     id,
		Chunks: nil,
	}
}

func (n *ArrNode) NodeID() ID       { return n.ID }
func (n *ArrNode) NodeType() string { return "arr" }
func (n *ArrNode) View(index *Index) interface{} {
	var result []interface{}
	for _, chunk := range n.Chunks {
		if !chunk.IsDeleted {
			for _, elemID := range chunk.Data {
				target := index.Get(elemID)
				if target != nil {
					result = append(result, target.View(index))
				} else {
					result = append(result, nil)
				}
			}
		}
	}
	if result == nil {
		return []interface{}{}
	}
	return result
}
