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
//	  "root": { "type": "val", "id": [0, 0], "value": {...} }
//	}

// EncodeModelVerbose encodes a Model into a verbose structural JSON map.
func EncodeModelVerbose(m *Model) (map[string]interface{}, error) {
	result := map[string]interface{}{
		"time": encodeModelClock(m),
		"root": encodeNodeVerbose(m.Root, m.Index, make(map[ID]bool)),
	}
	return result, nil
}

// DecodeModelVerbose decodes a verbose structural JSON map into a Model.
// The sessionID is used for the local clock.
func DecodeModelVerbose(data map[string]interface{}, sessionID uint64) (*Model, error) {
	m := NewModel(sessionID)

	// Decode clock vector
	if timeRaw, ok := data["time"]; ok {
		if err := decodeModelClock(m, timeRaw); err != nil {
			return nil, fmt.Errorf("decode time: %w", err)
		}
	}

	// Decode root
	rootRaw, ok := data["root"]
	if !ok {
		return nil, fmt.Errorf("missing 'root' field")
	}
	rootMap, ok := rootRaw.(map[string]interface{})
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
	var verbose map[string]interface{}
	if err := json.Unmarshal(data, &verbose); err != nil {
		return nil, err
	}
	return DecodeModelVerbose(verbose, sessionID)
}

func encodeModelClock(m *Model) []interface{} {
	clocks := []interface{}{
		[]interface{}{m.Clock.SessionID, m.Clock.Seq},
	}
	// Sort peer session IDs for deterministic output
	sids := make([]uint64, 0, len(m.Peers))
	for sid := range m.Peers {
		sids = append(sids, sid)
	}
	sort.Slice(sids, func(i, j int) bool { return sids[i] < sids[j] })
	for _, sid := range sids {
		clocks = append(clocks, []interface{}{sid, m.Peers[sid]})
	}
	return clocks
}

func decodeModelClock(m *Model, raw interface{}) error {
	arr, ok := raw.([]interface{})
	if !ok {
		return fmt.Errorf("time must be an array")
	}
	if len(arr) == 0 {
		return nil
	}
	// First entry is local clock
	localArr, ok := arr[0].([]interface{})
	if !ok || len(localArr) != 2 {
		return fmt.Errorf("invalid local clock entry")
	}
	seq, err := asUint64(localArr[1])
	if err != nil {
		return err
	}
	m.Clock.Seq = seq
	// Remaining entries are peers
	for i := 1; i < len(arr); i++ {
		peerArr, ok := arr[i].([]interface{})
		if !ok || len(peerArr) != 2 {
			return fmt.Errorf("invalid peer clock entry %d", i)
		}
		sid, err := asUint64(peerArr[0])
		if err != nil {
			return err
		}
		peerSeq, err := asUint64(peerArr[1])
		if err != nil {
			return err
		}
		m.Peers[sid] = peerSeq
	}
	return nil
}

func encodeNodeVerbose(node Node, index *Index, visited map[ID]bool) map[string]interface{} {
	if node == nil {
		return nil
	}

	id := node.NodeID()
	if visited[id] {
		// Prevent infinite recursion — return a reference
		return map[string]interface{}{
			"ref": encodeVerboseID(id),
		}
	}
	visited[id] = true

	switch n := node.(type) {
	case *ConNode:
		result := map[string]interface{}{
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
		result := map[string]interface{}{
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
		result := map[string]interface{}{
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
			mapObj := make(map[string]interface{}, len(n.Map))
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
		result := map[string]interface{}{
			"type": "vec",
			"id":   encodeVerboseID(n.ID),
		}
		if len(n.Map) > 0 {
			entries := make([]interface{}, 0, len(n.Map))
			// Sort indices
			indices := make([]int, 0, len(n.Map))
			for idx := range n.Map {
				indices = append(indices, idx)
			}
			sort.Ints(indices)
			for _, idx := range indices {
				childID := n.Map[idx]
				target := index.Get(childID)
				var encoded interface{}
				if target != nil {
					encoded = encodeNodeVerbose(target, index, visited)
				} else {
					encoded = encodeVerboseID(childID)
				}
				entries = append(entries, []interface{}{idx, encoded})
			}
			result["entries"] = entries
		}
		return result

	case *StrNode:
		result := map[string]interface{}{
			"type": "str",
			"id":   encodeVerboseID(n.ID),
		}
		if len(n.Chunks) > 0 {
			chunks := make([]interface{}, 0, len(n.Chunks))
			for _, c := range n.Chunks {
				chunk := map[string]interface{}{
					"id": encodeVerboseID(c.ID),
				}
				if c.IsDeleted {
					chunk["span"] = c.Span
				} else {
					chunk["value"] = c.Data
				}
				chunks = append(chunks, chunk)
			}
			result["chunks"] = chunks
		}
		return result

	case *BinNode:
		result := map[string]interface{}{
			"type": "bin",
			"id":   encodeVerboseID(n.ID),
		}
		if len(n.Chunks) > 0 {
			chunks := make([]interface{}, 0, len(n.Chunks))
			for _, c := range n.Chunks {
				chunk := map[string]interface{}{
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
		result := map[string]interface{}{
			"type": "arr",
			"id":   encodeVerboseID(n.ID),
		}
		if len(n.Chunks) > 0 {
			chunks := make([]interface{}, 0, len(n.Chunks))
			for _, c := range n.Chunks {
				chunk := map[string]interface{}{
					"id": encodeVerboseID(c.ID),
				}
				if c.IsDeleted {
					chunk["span"] = c.Span
				} else {
					elements := make([]interface{}, 0, len(c.Data))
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

func decodeNodeVerbose(data map[string]interface{}, index *Index) (Node, error) {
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

func decodeConNodeVerbose(id ID, data map[string]interface{}, index *Index) (*ConNode, error) {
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

func decodeValNodeVerbose(id ID, data map[string]interface{}, index *Index) (*ValNode, error) {
	node := &ValNode{ID: id}
	if valRaw, ok := data["value"]; ok {
		if valMap, ok := valRaw.(map[string]interface{}); ok {
			child, err := decodeNodeVerbose(valMap, index)
			if err != nil {
				return nil, fmt.Errorf("decode val child: %w", err)
			}
			node.Value = child.NodeID()
		}
	}
	if !id.IsZero() {
		index.Set(id, node)
	}
	return node, nil
}

func decodeObjNodeVerbose(id ID, data map[string]interface{}, index *Index) (*ObjNode, error) {
	node := NewObjNode(id)
	if mapRaw, ok := data["map"]; ok {
		mapObj, ok := mapRaw.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("obj map must be an object")
		}
		for key, childRaw := range mapObj {
			childMap, ok := childRaw.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("obj map value must be a node object")
			}
			child, err := decodeNodeVerbose(childMap, index)
			if err != nil {
				return nil, fmt.Errorf("decode obj child %q: %w", key, err)
			}
			node.Map[key] = child.NodeID()
		}
	}
	index.Set(id, node)
	return node, nil
}

func decodeVecNodeVerbose(id ID, data map[string]interface{}, index *Index) (*VecNode, error) {
	node := NewVecNode(id)
	if entriesRaw, ok := data["entries"]; ok {
		entries, ok := entriesRaw.([]interface{})
		if !ok {
			return nil, fmt.Errorf("vec entries must be an array")
		}
		for _, entryRaw := range entries {
			tuple, ok := entryRaw.([]interface{})
			if !ok || len(tuple) != 2 {
				return nil, fmt.Errorf("vec entry must be [index, node]")
			}
			idx, err := asInt(tuple[0])
			if err != nil {
				return nil, err
			}
			childMap, ok := tuple[1].(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("vec entry value must be a node object")
			}
			child, err := decodeNodeVerbose(childMap, index)
			if err != nil {
				return nil, fmt.Errorf("decode vec child %d: %w", idx, err)
			}
			node.Map[idx] = child.NodeID()
		}
	}
	index.Set(id, node)
	return node, nil
}

func decodeStrNodeVerbose(id ID, data map[string]interface{}, index *Index) (*StrNode, error) {
	node := NewStrNode(id)
	if chunksRaw, ok := data["chunks"]; ok {
		chunks, ok := chunksRaw.([]interface{})
		if !ok {
			return nil, fmt.Errorf("str chunks must be an array")
		}
		for _, chunkRaw := range chunks {
			chunkMap, ok := chunkRaw.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("str chunk must be an object")
			}
			chunkID, err := decodeVerboseID(chunkMap["id"])
			if err != nil {
				return nil, err
			}
			c := &RGAChunk[string]{ID: chunkID}
			if spanRaw, ok := chunkMap["span"]; ok {
				span, err := asInt(spanRaw)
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
				c.Data = s
				c.Span = utf16Len(s)
			}
			node.Chunks = append(node.Chunks, c)
		}
	}
	index.Set(id, node)
	return node, nil
}

func decodeBinNodeVerbose(id ID, data map[string]interface{}, index *Index) (*BinNode, error) {
	node := NewBinNode(id)
	if chunksRaw, ok := data["chunks"]; ok {
		chunks, ok := chunksRaw.([]interface{})
		if !ok {
			return nil, fmt.Errorf("bin chunks must be an array")
		}
		for _, chunkRaw := range chunks {
			chunkMap, ok := chunkRaw.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("bin chunk must be an object")
			}
			chunkID, err := decodeVerboseID(chunkMap["id"])
			if err != nil {
				return nil, err
			}
			c := &RGAChunk[[]byte]{ID: chunkID}
			if spanRaw, ok := chunkMap["span"]; ok {
				span, err := asInt(spanRaw)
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

func decodeArrNodeVerbose(id ID, data map[string]interface{}, index *Index) (*ArrNode, error) {
	node := NewArrNode(id)
	if chunksRaw, ok := data["chunks"]; ok {
		chunks, ok := chunksRaw.([]interface{})
		if !ok {
			return nil, fmt.Errorf("arr chunks must be an array")
		}
		for _, chunkRaw := range chunks {
			chunkMap, ok := chunkRaw.(map[string]interface{})
			if !ok {
				return nil, fmt.Errorf("arr chunk must be an object")
			}
			chunkID, err := decodeVerboseID(chunkMap["id"])
			if err != nil {
				return nil, err
			}
			c := &RGAChunk[[]ID]{ID: chunkID}
			if spanRaw, ok := chunkMap["span"]; ok {
				span, err := asInt(spanRaw)
				if err != nil {
					return nil, err
				}
				c.IsDeleted = true
				c.Span = span
			} else if valRaw, ok := chunkMap["value"]; ok {
				elements, ok := valRaw.([]interface{})
				if !ok {
					return nil, fmt.Errorf("arr chunk value must be array")
				}
				ids := make([]ID, 0, len(elements))
				for _, elemRaw := range elements {
					elemMap, ok := elemRaw.(map[string]interface{})
					if !ok {
						return nil, fmt.Errorf("arr chunk element must be a node object")
					}
					child, err := decodeNodeVerbose(elemMap, index)
					if err != nil {
						return nil, err
					}
					ids = append(ids, child.NodeID())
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
