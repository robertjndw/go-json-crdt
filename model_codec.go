package crdt

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
)

// --- Verbose Model Structural Codec ---
// Encodes/decodes the full CRDT document state as a human-readable JSON structure.
//
// Format:
//
//	{
//	  "time": [[sid, seq], ...],
//	  "root": { "type": "val", "id": [0, 0], "value": {...} },
//	  "detached": [{...}, ...]
//	}
//
// "detached" is an extension to the specification and absent if empty. It holds
// the nodes that cannot be reached from the root: created but not linked yet, or
// replaced. Patches that are still under way may refer to them, and nobody knows
// when the last one has arrived. Snapshots therefore grow with every value that
// was ever written.
//
// WARNING: whoever can read a snapshot can also read replaced and deleted values.
// Only elements that were deleted from a str or bin node are really gone. To get
// rid of old values for good, create a new document from the view.

// EncodeModelVerbose encodes a Model into a verbose structural JSON map.
func EncodeModelVerbose(m *Model) (map[string]any, error) {
	if m == nil {
		return nil, ErrNilModel
	}
	if err := checkConstants(m, ErrNotEncodable); err != nil {
		return nil, err
	}
	visited := make(map[ID]bool)
	result := map[string]any{
		"time": encodeModelClock(m),
		"root": encodeNodeVerbose(m.Root, m.Index, visited),
	}
	var detached []any
	for _, id := range detachedNodes(m, visited) {
		if !visited[id] {
			detached = append(detached, encodeNodeVerbose(m.Index.Get(id), m.Index, visited))
		}
	}
	if len(detached) > 0 {
		result["detached"] = detached
	}
	return result, nil
}

// DecodeModelVerbose decodes a verbose structural JSON map into a Model.
// The sessionID is used for the local clock; it may differ from the session that
// encoded the model, which then becomes a known peer. SessionServer yields a
// server model.
func DecodeModelVerbose(data map[string]any, sessionID uint64) (*Model, error) {
	if sessionID != SessionServer && sessionID < MinSessionID {
		return nil, fmt.Errorf("%w: %d", ErrReservedSession, sessionID)
	}

	// Decode clock vector
	var clocks []ID
	if timeRaw, ok := data["time"]; ok {
		arr, ok := timeRaw.([]any)
		if !ok {
			return nil, fmt.Errorf("time must be an array")
		}
		for _, raw := range arr {
			id, err := decodeVerboseID(raw)
			if err != nil {
				return nil, fmt.Errorf("decode time: %w", err)
			}
			clocks = append(clocks, id)
		}
	}
	m := newDecodedModel(sessionID, clocks)

	// Decode root
	rootRaw, ok := data["root"]
	if !ok {
		return nil, fmt.Errorf("missing 'root' field")
	}
	rootMap, ok := rootRaw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("'root' must be an object")
	}

	rootNode, err := decodeNodeVerbose(rootMap, m.Index)
	if err != nil {
		return nil, fmt.Errorf("decode root: %w", err)
	}
	valNode, ok := rootNode.(*ValNode)
	if !ok {
		return nil, fmt.Errorf("root must be a val node")
	}
	m.Root = valNode

	if raw, ok := data["detached"]; ok {
		nodes, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("'detached' must be an array")
		}
		for _, node := range nodes {
			if _, err := decodeChildVerbose(ZeroID, node, m.Index); err != nil {
				return nil, fmt.Errorf("decode detached: %w", err)
			}
		}
	}
	if err := checkConstants(m, ErrInvalidEncoding); err != nil {
		return nil, err
	}
	return m, nil
}

// MarshalModelVerbose serializes a Model to verbose JSON bytes.
func MarshalModelVerbose(m *Model) ([]byte, error) {
	verbose, err := EncodeModelVerbose(m)
	if err != nil {
		return nil, err
	}
	return json.Marshal(verbose)
}

// UnmarshalModelVerbose deserializes verbose JSON bytes into a Model.
func UnmarshalModelVerbose(data []byte, sessionID uint64) (*Model, error) {
	var verbose map[string]any
	if err := unmarshalJSON(data, &verbose); err != nil {
		return nil, err
	}
	return DecodeModelVerbose(verbose, sessionID)
}

// checkConstants returns err if there is a constant that is nested more deeply than
// the binary format allows. Reading it could overflow the stack.
func checkConstants(m *Model, err error) error {
	for _, node := range m.Index.nodes {
		if n, ok := node.(*ConNode); ok && tooDeep(n.Value, 0) {
			return err
		}
	}
	return nil
}

func tooDeep(v any, depth int) bool {
	if depth > maxCBORNesting {
		return true
	}
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			if tooDeep(item, depth+1) {
				return true
			}
		}
	case map[string]any:
		for _, item := range v {
			if tooDeep(item, depth+1) {
				return true
			}
		}
	}
	return false
}

func encodeModelClock(m *Model) []any {
	clocks := []any{
		[]any{m.Clock.SessionID, m.Clock.Seq},
	}
	if len(m.Peers) > 0 {
		sids := make([]uint64, 0, len(m.Peers))
		for sid := range m.Peers {
			sids = append(sids, sid)
		}
		sort.Slice(sids, func(i, j int) bool { return sids[i] < sids[j] })
		for _, sid := range sids {
			clocks = append(clocks, []any{sid, m.Peers[sid]})
		}
	}
	return clocks
}

func encodeNodeVerbose(node Node, index *Index, visited map[ID]bool) map[string]any {
	if node == nil {
		return nil
	}

	id := node.NodeID()
	if visited[id] {
		// Prevent infinite recursion — return a reference
		return map[string]any{
			"ref": encodeVerboseID(id),
		}
	}
	visited[id] = true

	switch n := node.(type) {
	case *ConNode:
		result := map[string]any{
			"type": "con",
			"id":   encodeVerboseID(n.ID),
		}
		if _, ok := n.Value.(Undefined); ok {
			// undefined: no value field
		} else if idValue, ok := n.Value.(ID); ok {
			result["timestamp"] = encodeVerboseID(idValue)
		} else if b, ok := n.Value.([]byte); ok {
			result["value"] = base64.StdEncoding.EncodeToString(b)
			result["encoding"] = "base64"
		} else {
			result["value"] = n.Value
		}
		return result

	case *ValNode:
		result := map[string]any{
			"type": "val",
			"id":   encodeVerboseID(n.ID),
		}
		if !n.Value.IsZero() {
			target := index.Get(n.Value)
			if target != nil {
				result["value"] = encodeNodeVerbose(target, index, visited)
			} else {
				result["value"] = encodeVerboseID(n.Value)
			}
		}
		return result

	case *ObjNode:
		result := map[string]any{
			"type": "obj",
			"id":   encodeVerboseID(n.ID),
		}
		if len(n.Map) > 0 {
			// Sort keys for deterministic output
			keys := make([]string, 0, len(n.Map))
			for k := range n.Map {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			mapObj := make(map[string]any, len(n.Map))
			for _, key := range keys {
				childID := n.Map[key]
				target := index.Get(childID)
				if target != nil {
					mapObj[key] = encodeNodeVerbose(target, index, visited)
				} else {
					mapObj[key] = encodeVerboseID(childID)
				}
			}
			result["map"] = mapObj
		}
		return result

	case *VecNode:
		result := map[string]any{
			"type": "vec",
			"id":   encodeVerboseID(n.ID),
		}
		if len(n.Map) > 0 {
			entries := make([]any, 0, len(n.Map))
			// Sort indices
			indices := make([]int, 0, len(n.Map))
			for idx := range n.Map {
				indices = append(indices, idx)
			}
			sort.Ints(indices)
			for _, idx := range indices {
				childID := n.Map[idx]
				target := index.Get(childID)
				var encoded any
				if target != nil {
					encoded = encodeNodeVerbose(target, index, visited)
				} else {
					encoded = encodeVerboseID(childID)
				}
				entries = append(entries, []any{idx, encoded})
			}
			result["entries"] = entries
		}
		return result

	case *StrNode:
		result := map[string]any{
			"type": "str",
			"id":   encodeVerboseID(n.ID),
		}
		if len(n.Chunks) > 0 {
			chunks := make([]any, 0, len(n.Chunks))
			for _, c := range n.Chunks {
				chunk := map[string]any{
					"id": encodeVerboseID(c.ID),
				}
				if c.IsDeleted {
					chunk["span"] = c.Span
				} else {
					chunk["value"] = replaceLoneSurrogates(c.Data)
					if chunk["value"] != c.Data {
						// JSON text cannot carry half a surrogate pair.
						chunk["wtf8"] = base64.StdEncoding.EncodeToString([]byte(c.Data))
					}
				}
				chunks = append(chunks, chunk)
			}
			result["chunks"] = chunks
		}
		return result

	case *BinNode:
		result := map[string]any{
			"type": "bin",
			"id":   encodeVerboseID(n.ID),
		}
		if len(n.Chunks) > 0 {
			chunks := make([]any, 0, len(n.Chunks))
			for _, c := range n.Chunks {
				chunk := map[string]any{
					"id": encodeVerboseID(c.ID),
				}
				if c.IsDeleted {
					chunk["span"] = c.Span
				} else {
					chunk["value"] = base64.StdEncoding.EncodeToString(c.Data)
				}
				chunks = append(chunks, chunk)
			}
			result["chunks"] = chunks
		}
		return result

	case *ArrNode:
		result := map[string]any{
			"type": "arr",
			"id":   encodeVerboseID(n.ID),
		}
		if len(n.Chunks) > 0 {
			chunks := make([]any, 0, len(n.Chunks))
			for _, c := range n.Chunks {
				chunk := map[string]any{
					"id": encodeVerboseID(c.ID),
				}
				if c.IsDeleted {
					chunk["span"] = c.Span
				} else {
					elements := make([]any, 0, len(c.Data))
					for _, elemID := range c.Data {
						target := index.Get(elemID)
						if target != nil {
							elements = append(elements, encodeNodeVerbose(target, index, visited))
						} else {
							elements = append(elements, encodeVerboseID(elemID))
						}
					}
					chunk["value"] = elements
				}
				chunks = append(chunks, chunk)
			}
			result["chunks"] = chunks
		}
		return result
	}

	return nil
}

// decodeChildVerbose decodes a child node, or the bare ID that stands for a node
// that did not exist when the model was encoded.
func decodeChildVerbose(parent ID, raw any, index *Index) (ID, error) {
	var id ID
	if data, ok := raw.(map[string]any); ok {
		node, err := decodeNodeVerbose(data, index)
		if err != nil {
			return ZeroID, err
		}
		id = node.NodeID()
	} else {
		var err error
		if id, err = decodeVerboseID(raw); err != nil {
			return ZeroID, err
		}
	}
	// The virtual con 0.0 stands for undefined and is never in the index.
	if id.IsZero() && !index.Has(id) {
		return id, nil
	}
	// This is always the case, and rules out cycles.
	if !id.GreaterThan(parent) {
		return ZeroID, fmt.Errorf("node %v is older than its parent %v", id, parent)
	}
	return id, nil
}

func decodeSpanVerbose(raw any) (int, error) {
	span, err := asInt(raw)
	if err == nil && span < 0 {
		err = fmt.Errorf("negative span")
	}
	return span, err
}

func decodeNodeVerbose(data map[string]any, index *Index) (Node, error) {
	if refRaw, ok := data["ref"]; ok {
		refID, err := decodeVerboseID(refRaw)
		if err != nil {
			return nil, fmt.Errorf("invalid ref id: %w", err)
		}
		node := index.Get(refID)
		if node == nil {
			return nil, fmt.Errorf("ref to unknown node %v", refID)
		}
		return node, nil
	}

	typeRaw, ok := data["type"]
	if !ok {
		return nil, fmt.Errorf("missing 'type' field")
	}
	typeName, ok := typeRaw.(string)
	if !ok {
		return nil, fmt.Errorf("'type' must be a string")
	}

	idRaw, ok := data["id"]
	if !ok {
		return nil, fmt.Errorf("missing 'id' field")
	}
	id, err := decodeVerboseID(idRaw)
	if err != nil {
		return nil, fmt.Errorf("invalid node id: %w", err)
	}

	switch typeName {
	case "con":
		return decodeConNodeVerbose(id, data, index)
	case "val":
		return decodeValNodeVerbose(id, data, index)
	case "obj":
		return decodeObjNodeVerbose(id, data, index)
	case "vec":
		return decodeVecNodeVerbose(id, data, index)
	case "str":
		return decodeStrNodeVerbose(id, data, index)
	case "bin":
		return decodeBinNodeVerbose(id, data, index)
	case "arr":
		return decodeArrNodeVerbose(id, data, index)
	default:
		return nil, fmt.Errorf("unknown node type: %s", typeName)
	}
}

func decodeConNodeVerbose(id ID, data map[string]any, index *Index) (*ConNode, error) {
	node := &ConNode{ID: id}
	if ts, ok := data["timestamp"]; ok {
		tsID, err := decodeVerboseID(ts)
		if err != nil {
			return nil, err
		}
		node.Value = tsID
	} else if val, ok := data["value"]; ok {
		if enc, ok := data["encoding"]; ok {
			if encStr, ok := enc.(string); ok && encStr == "base64" {
				if s, ok := val.(string); ok {
					decoded, err := base64.StdEncoding.DecodeString(s)
					if err != nil {
						return nil, err
					}
					node.Value = decoded
				}
			}
		} else {
			node.Value = val
		}
	} else {
		node.Value = Undefined{}
	}
	if !id.IsZero() {
		index.Set(id, node)
	}
	return node, nil
}

func decodeValNodeVerbose(id ID, data map[string]any, index *Index) (*ValNode, error) {
	node := &ValNode{ID: id}
	if valRaw, ok := data["value"]; ok {
		child, err := decodeChildVerbose(id, valRaw, index)
		if err != nil {
			return nil, fmt.Errorf("decode val child: %w", err)
		}
		node.Value = child
	}
	if !id.IsZero() {
		index.Set(id, node)
	}
	return node, nil
}

func decodeObjNodeVerbose(id ID, data map[string]any, index *Index) (*ObjNode, error) {
	node := NewObjNode(id)
	if mapRaw, ok := data["map"]; ok {
		mapObj, ok := mapRaw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("obj map must be an object")
		}
		// Same order as the encoder, so that a "ref" always follows its target.
		keys := make([]string, 0, len(mapObj))
		for key := range mapObj {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			child, err := decodeChildVerbose(id, mapObj[key], index)
			if err != nil {
				return nil, fmt.Errorf("decode obj child %q: %w", key, err)
			}
			node.Map[key] = child
		}
	}
	index.Set(id, node)
	return node, nil
}

func decodeVecNodeVerbose(id ID, data map[string]any, index *Index) (*VecNode, error) {
	node := NewVecNode(id)
	if entriesRaw, ok := data["entries"]; ok {
		entries, ok := entriesRaw.([]any)
		if !ok {
			return nil, fmt.Errorf("vec entries must be an array")
		}
		for _, entryRaw := range entries {
			tuple, ok := entryRaw.([]any)
			if !ok || len(tuple) != 2 {
				return nil, fmt.Errorf("vec entry must be [index, node]")
			}
			idx, err := asInt(tuple[0])
			if err != nil {
				return nil, err
			}
			if idx < 0 || idx > 255 {
				return nil, ErrIndexOutOfRange
			}
			child, err := decodeChildVerbose(id, tuple[1], index)
			if err != nil {
				return nil, fmt.Errorf("decode vec child %d: %w", idx, err)
			}
			node.Map[idx] = child
		}
	}
	index.Set(id, node)
	return node, nil
}

func decodeStrNodeVerbose(id ID, data map[string]any, index *Index) (*StrNode, error) {
	node := NewStrNode(id)
	if chunksRaw, ok := data["chunks"]; ok {
		chunks, ok := chunksRaw.([]any)
		if !ok {
			return nil, fmt.Errorf("str chunks must be an array")
		}
		for _, chunkRaw := range chunks {
			chunkMap, ok := chunkRaw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("str chunk must be an object")
			}
			chunkID, err := decodeVerboseID(chunkMap["id"])
			if err != nil {
				return nil, err
			}
			c := &RGAChunk[string]{ID: chunkID}
			if spanRaw, ok := chunkMap["span"]; ok {
				span, err := decodeSpanVerbose(spanRaw)
				if err != nil {
					return nil, err
				}
				c.IsDeleted = true
				c.Span = span
			} else if valRaw, ok := chunkMap["value"]; ok {
				s, ok := valRaw.(string)
				if !ok {
					return nil, fmt.Errorf("str chunk value must be string")
				}
				if raw, ok := chunkMap["wtf8"].(string); ok {
					b, err := base64.StdEncoding.DecodeString(raw)
					if err != nil {
						return nil, fmt.Errorf("str chunk wtf8: %w", err)
					}
					s = string(b)
				}
				c.Data = s
				c.Span = utf16Len(s)
			}
			node.Chunks = append(node.Chunks, textBlocks(c)...)
		}
	}
	index.Set(id, node)
	return node, nil
}

func decodeBinNodeVerbose(id ID, data map[string]any, index *Index) (*BinNode, error) {
	node := NewBinNode(id)
	if chunksRaw, ok := data["chunks"]; ok {
		chunks, ok := chunksRaw.([]any)
		if !ok {
			return nil, fmt.Errorf("bin chunks must be an array")
		}
		for _, chunkRaw := range chunks {
			chunkMap, ok := chunkRaw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("bin chunk must be an object")
			}
			chunkID, err := decodeVerboseID(chunkMap["id"])
			if err != nil {
				return nil, err
			}
			c := &RGAChunk[[]byte]{ID: chunkID}
			if spanRaw, ok := chunkMap["span"]; ok {
				span, err := decodeSpanVerbose(spanRaw)
				if err != nil {
					return nil, err
				}
				c.IsDeleted = true
				c.Span = span
			} else if valRaw, ok := chunkMap["value"]; ok {
				b64, ok := valRaw.(string)
				if !ok {
					return nil, fmt.Errorf("bin chunk value must be base64 string")
				}
				decoded, err := base64.StdEncoding.DecodeString(b64)
				if err != nil {
					return nil, err
				}
				c.Data = decoded
				c.Span = len(decoded)
			}
			node.Chunks = append(node.Chunks, c)
		}
	}
	index.Set(id, node)
	return node, nil
}

func decodeArrNodeVerbose(id ID, data map[string]any, index *Index) (*ArrNode, error) {
	node := NewArrNode(id)
	if chunksRaw, ok := data["chunks"]; ok {
		chunks, ok := chunksRaw.([]any)
		if !ok {
			return nil, fmt.Errorf("arr chunks must be an array")
		}
		for _, chunkRaw := range chunks {
			chunkMap, ok := chunkRaw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("arr chunk must be an object")
			}
			chunkID, err := decodeVerboseID(chunkMap["id"])
			if err != nil {
				return nil, err
			}
			c := &RGAChunk[[]ID]{ID: chunkID}
			if spanRaw, ok := chunkMap["span"]; ok {
				span, err := decodeSpanVerbose(spanRaw)
				if err != nil {
					return nil, err
				}
				c.IsDeleted = true
				c.Span = span
			} else if valRaw, ok := chunkMap["value"]; ok {
				elements, ok := valRaw.([]any)
				if !ok {
					return nil, fmt.Errorf("arr chunk value must be array")
				}
				ids := make([]ID, 0, len(elements))
				for _, elemRaw := range elements {
					child, err := decodeChildVerbose(id, elemRaw, index)
					if err != nil {
						return nil, err
					}
					ids = append(ids, child)
				}
				c.Data = ids
				c.Span = len(ids)
			}
			node.Chunks = append(node.Chunks, c)
		}
	}
	index.Set(id, node)
	return node, nil
}
