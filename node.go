package crdt

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Undefined is a sentinel type representing the JSON CRDT "undefined" value.
// It is distinct from JSON null, which is represented by Go's nil.
// Use IsUndefined() to test whether a View() result is undefined.
type Undefined struct{}

// String implements fmt.Stringer for Undefined.
func (u Undefined) String() string { return "undefined" }

// IsUndefined returns true if the given value is the CRDT undefined sentinel.
// Use this to distinguish undefined (no value set) from JSON null in View() output.
func IsUndefined(v any) bool {
	_, ok := v.(Undefined)
	return ok
}

// utf16Len returns the number of UTF-16 code units needed to encode a Go string.
// Characters outside the Basic Multilingual Plane (U+10000 and above) require
// two UTF-16 code units (a surrogate pair). A lone surrogate half (see
// RGAChunk) counts as one.
func utf16Len(s string) int {
	n := 0
	for i := 0; i < len(s); {
		size, units := utf16Width(s[i:])
		i += size
		n += units
	}
	return n
}

// utf16Width returns the size in bytes and in UTF-16 code units of the first
// character of a non-empty string.
func utf16Width(s string) (size, units int) {
	if s[0] < utf8.RuneSelf {
		return 1, 1
	}
	r, size := utf8.DecodeRuneInString(s)
	if r >= 0x10000 {
		return size, 2
	}
	if size == 1 && surrogateAt(s) != 0 {
		return 3, 1
	}
	return size, 1
}

// surrogateAt returns the lone surrogate half encoded at the start of s, or 0.
func surrogateAt(s string) rune {
	if len(s) < 3 || s[0] != 0xED || s[1] < 0xA0 || s[1] > 0xBF || s[2]&0xC0 != 0x80 {
		return 0
	}
	return 0xD000 | rune(s[1]&0x3F)<<6 | rune(s[2]&0x3F)
}

// encodeSurrogate is the inverse of surrogateAt.
func encodeSurrogate(r rune) string {
	return string([]byte{0xED, 0x80 | byte(r>>6)&0x3F, 0x80 | byte(r)&0x3F})
}

// splitStringAtUTF16Offset splits a Go string at the given UTF-16 code unit offset.
// Returns the left and right parts of the string. Splitting inside a surrogate
// pair leaves one half on each side; joinStrings restores the character.
func splitStringAtUTF16Offset(s string, utf16Offset int) (string, string) {
	for i := 0; i < len(s); {
		if utf16Offset == 0 {
			return s[:i], s[i:]
		}
		size, units := utf16Width(s[i:])
		if units > utf16Offset {
			r, _ := utf8.DecodeRuneInString(s[i:])
			hi, lo := utf16.EncodeRune(r)
			return s[:i] + encodeSurrogate(hi), encodeSurrogate(lo) + s[i+size:]
		}
		utf16Offset -= units
		i += size
	}
	return s, ""
}

// joinStrings concatenates two strings, recombining a surrogate pair that was
// split across them.
func joinStrings(l, r string) string {
	if n := len(l); n >= 3 {
		if c := utf16.DecodeRune(surrogateAt(l[n-3:]), surrogateAt(r)); c != utf8.RuneError {
			return l[:n-3] + string(c) + r[3:]
		}
	}
	return l + r
}

// replaceLoneSurrogates replaces each lone surrogate half by U+FFFD, which also
// is one UTF-16 code unit long, so offsets are unaffected.
func replaceLoneSurrogates(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		size, _ := utf16Width(s[i:])
		if surrogateAt(s[i:]) != 0 {
			b.WriteRune(utf8.RuneError)
		} else {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// toValidUTF8 replaces every invalid byte by U+FFFD, exactly like encoding/json
// does, so that a patch has the same effect before and after serialization.
func toValidUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return string([]rune(s))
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
	View(index *Index) any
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

// Nodes returns the internal map of all nodes in the index.
// The returned map must not be modified by callers.
func (idx *Index) Nodes() map[ID]Node {
	return idx.nodes
}

// ---------- con (Constant) Node ----------

// ConNode represents an immutable constant value.
// The value is set at creation time and cannot be changed.
type ConNode struct {
	ID    ID
	Value any // Any JSON/CBOR value, nil for JSON null, or Undefined{} for undefined
}

func (n *ConNode) NodeID() ID       { return n.ID }
func (n *ConNode) NodeType() string { return "con" }
func (n *ConNode) View(_ *Index) any {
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
func (n *ValNode) View(index *Index) any {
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
func (n *ObjNode) View(index *Index) any {
	result := make(map[string]any)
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
func (n *VecNode) View(index *Index) any {
	if len(n.Map) == 0 {
		return []any{}
	}
	maxIdx := 0
	for idx := range n.Map {
		if idx > maxIdx {
			maxIdx = idx
		}
	}
	result := make([]any, maxIdx+1)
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
func (n *StrNode) View(_ *Index) any {
	var b strings.Builder
	pending := "" // held back until it is known not to end in half a surrogate pair
	for _, chunk := range n.Chunks {
		if chunk.IsDeleted {
			continue
		}
		joined := chunk.Data
		if surrogateAt(chunk.Data) != 0 {
			joined = joinStrings(pending, chunk.Data)
		} else {
			b.WriteString(pending)
		}
		pending = joined
	}
	b.WriteString(pending)
	return replaceLoneSurrogates(b.String())
}

// Len returns the number of visible (non-deleted) UTF-16 code units.
func (n *StrNode) Len() int {
	count := 0
	for _, chunk := range n.Chunks {
		if !chunk.IsDeleted {
			count += chunk.Span
		}
	}
	return count
}

// insideSurrogatePair reports whether the offset separates the two halves of a
// visible character.
func (n *StrNode) insideSurrogatePair(offset int) bool {
	before := "" // live chunk that ends at the offset
	for _, c := range n.Chunks {
		if c.IsDeleted {
			continue
		}
		if offset == 0 {
			// Each half may be in a chunk of its own.
			return len(before) >= 3 &&
				utf16.DecodeRune(surrogateAt(before[len(before)-3:]), surrogateAt(c.Data)) != utf8.RuneError
		}
		if offset < c.Span {
			// Only cutting a character in half produces bytes that were not there.
			left, _ := splitStringAtUTF16Offset(c.Data, offset)
			return !strings.HasPrefix(c.Data, left)
		}
		offset -= c.Span
		before = c.Data
	}
	return false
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
func (n *BinNode) View(_ *Index) any {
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
func (n *ArrNode) View(index *Index) any {
	var result []any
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
		return []any{}
	}
	return result
}
