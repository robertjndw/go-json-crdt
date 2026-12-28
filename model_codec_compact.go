package crdt

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
)

// EncodeModelCompact encodes a model in the compact structural format of the
// specification, as a JSON-compatible value:
//
//	[[sid, seq, ...], node]
//
// The comment in model_codec_binary.go explains the clock table, and the same
// extensions apply: [7, id] refers to a node that is encoded elsewhere or does
// not exist, a third element of the document lists the nodes that cannot be
// reached from the root, and the third element 1 of a text chunk marks it as
// Base64 of WTF-8. JSON has no binary type, so bytes are Base64 strings.
func EncodeModelCompact(m *Model) ([]any, error) {
	table, err := newClockTable(m)
	if err != nil {
		return nil, err
	}
	if err := checkConstants(m, ErrNotEncodable); err != nil {
		return nil, err
	}
	e := &compactModelEncoder{m: m, clocks: table, visited: make(map[ID]bool)}
	var clocks []any
	for _, c := range table.clocks {
		clocks = append(clocks, c.SessionID, c.Seq)
	}
	doc := []any{clocks, e.node(m.Root.Value)}
	var detached []any
	for _, id := range detachedNodes(m, e.visited) {
		if !e.visited[id] {
			detached = append(detached, e.node(id))
		}
	}
	if len(detached) > 0 {
		doc = append(doc, detached)
	}
	return doc, nil
}

// MarshalModelCompact serializes a model to JSON, see EncodeModelCompact.
func MarshalModelCompact(m *Model) ([]byte, error) {
	doc, err := EncodeModelCompact(m)
	if err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}

// UnmarshalModelCompact is the inverse of MarshalModelCompact. See
// DecodeModelVerbose for the session ID.
func UnmarshalModelCompact(data []byte, sessionID uint64) (*Model, error) {
	var doc []any
	if err := unmarshalJSON(data, &doc); err != nil {
		return nil, err
	}
	return DecodeModelCompact(doc, sessionID)
}

type compactModelEncoder struct {
	m       *Model
	clocks  *clockTable
	visited map[ID]bool
}

func (e *compactModelEncoder) id(id ID) []any {
	index, distance := e.clocks.relative(id)
	return []any{-int(index), distance}
}

func (e *compactModelEncoder) node(id ID) []any {
	if id.IsZero() {
		return []any{nodeCon, e.id(id), 0, 0}
	}
	node := e.m.Index.Get(id)
	if node == nil || e.visited[id] {
		return []any{nodeRef, e.id(id)}
	}
	e.visited[id] = true

	switch n := node.(type) {
	case *ValNode:
		return []any{nodeVal, e.id(id), e.node(n.Value)}
	case *ObjNode:
		keys := make([]string, 0, len(n.Map))
		for key := range n.Map {
			keys = append(keys, key)
		}
		slices.Sort(keys) // defines which use of a shared node comes first
		fields := make(map[string]any, len(keys))
		for _, key := range keys {
			fields[key] = e.node(n.Map[key])
		}
		return []any{nodeObj, e.id(id), fields}
	case *VecNode:
		items := []any{}
		for i := 0; i < 256 && len(n.Map) > 0; i++ {
			if child, ok := n.Map[i]; ok {
				for len(items) < i {
					items = append(items, nil)
				}
				items = append(items, e.node(child))
			}
		}
		return []any{nodeVec, e.id(id), items}
	case *StrNode:
		return []any{nodeStr, e.id(id), encodeCompactChunks(e, n.Chunks, func(s string) []any {
			if replaceLoneSurrogates(s) != s {
				return []any{base64.StdEncoding.EncodeToString([]byte(s)), 1}
			}
			return []any{s}
		})}
	case *BinNode:
		return []any{nodeBin, e.id(id), encodeCompactChunks(e, n.Chunks, func(b []byte) []any {
			return []any{base64.StdEncoding.EncodeToString(b)}
		})}
	case *ArrNode:
		return []any{nodeArr, e.id(id), encodeCompactChunks(e, n.Chunks, func(ids []ID) []any {
			items := make([]any, len(ids))
			for i, id := range ids {
				items[i] = e.node(id)
			}
			return []any{items}
		})}
	default:
		switch v := n.(*ConNode).Value.(type) {
		case Undefined:
			return []any{nodeCon, e.id(id), 0, 0}
		case ID:
			return []any{nodeCon, e.id(id), 0, e.id(v)}
		default:
			return []any{nodeCon, e.id(id), encodeCompactConValue(v)}
		}
	}
}

func encodeCompactChunks[T any](e *compactModelEncoder, chunks []*RGAChunk[T], data func(T) []any) []any {
	out := make([]any, len(chunks))
	for i, c := range chunks {
		if c.IsDeleted {
			out[i] = []any{e.id(c.ID), c.Span}
		} else {
			out[i] = append([]any{e.id(c.ID)}, data(c.Data)...)
		}
	}
	return out
}

// DecodeModelCompact is the inverse of EncodeModelCompact, for a value that has
// been through JSON. See DecodeModelVerbose for the session ID.
func DecodeModelCompact(doc []any, sessionID uint64) (*Model, error) {
	if sessionID != SessionServer && sessionID < MinSessionID {
		return nil, ErrReservedSession
	}
	if len(doc) != 2 && len(doc) != 3 {
		return nil, fmt.Errorf("compact model must be [clocks, root]")
	}
	table, ok := doc[0].([]any)
	if !ok || len(table)%2 != 0 {
		return nil, fmt.Errorf("invalid clock table")
	}
	d := &compactModelDecoder{}
	for i := 0; i < len(table); i += 2 {
		id, err := decodeVerboseID(table[i : i+2])
		if err != nil {
			return nil, fmt.Errorf("invalid clock table: %w", err)
		}
		if !d.clocks.decoded(id) {
			return nil, fmt.Errorf("invalid clock table: %v is out of range", id)
		}
	}
	d.m = newDecodedModel(sessionID, d.clocks.clocks)
	var err error
	if d.m.Root.Value, err = d.node(doc[1], ZeroID); err != nil {
		return nil, err
	}
	if len(doc) == 3 {
		detached, ok := doc[2].([]any)
		if !ok {
			return nil, fmt.Errorf("detached nodes must be an array")
		}
		for _, raw := range detached {
			if _, err := d.node(raw, ZeroID); err != nil {
				return nil, err
			}
		}
	}
	if err := checkConstants(d.m, ErrInvalidEncoding); err != nil {
		return nil, err
	}
	return d.m, nil
}

type compactModelDecoder struct {
	m      *Model
	clocks clockTable
}

func (d *compactModelDecoder) id(raw any) (ID, error) {
	pair, ok := raw.([]any)
	if !ok || len(pair) != 2 {
		return ZeroID, fmt.Errorf("timestamp must be [session index, difference]")
	}
	index, err := asInt(pair[0])
	if err != nil {
		return ZeroID, err
	}
	distance, err := asUint64(pair[1])
	if err != nil {
		return ZeroID, err
	}
	if index <= 0 {
		if id, ok := d.clocks.absolute(uint64(-index), distance); ok {
			return id, nil
		}
	}
	return ZeroID, fmt.Errorf("timestamp %v is not in the clock table", pair)
}

// node decodes a node and everything below it, and returns its ID.
func (d *compactModelDecoder) node(raw any, parent ID) (ID, error) {
	node, ok := raw.([]any)
	if !ok || len(node) < 2 {
		return ZeroID, fmt.Errorf("node must be an array")
	}
	nodeType, err := asInt(node[0])
	if err != nil {
		return ZeroID, err
	}
	id, err := d.id(node[1])
	if err != nil || id.IsZero() {
		return ZeroID, err
	}
	if !d.clocks.covers(id, 1) {
		return ZeroID, fmt.Errorf("node %v is ahead of its clock", id)
	}
	// Children are younger than their parents, so there are no cycles.
	if !id.GreaterThan(parent) {
		return ZeroID, fmt.Errorf("node %v is older than its parent %v", id, parent)
	}
	if nodeType == nodeRef {
		return id, nil
	}
	if d.m.Index.Has(id) {
		return ZeroID, fmt.Errorf("duplicate node %v", id)
	}
	if len(node) < 3 {
		return ZeroID, fmt.Errorf("node %v has no value", id)
	}
	items, isArray := node[2].([]any)
	if !isArray && nodeType >= nodeVec {
		return ZeroID, fmt.Errorf("content of node %v must be an array", id)
	}

	switch nodeType {
	case nodeCon:
		n := &ConNode{ID: id, Value: decodeCompactConValue(node[2])}
		d.m.Index.Set(id, n)
		if len(node) > 3 {
			n.Value = Undefined{}
			if _, ok := node[3].([]any); ok {
				n.Value, err = d.id(node[3])
			}
		}
	case nodeVal:
		n := &ValNode{ID: id}
		d.m.Index.Set(id, n)
		n.Value, err = d.node(node[2], id)
	case nodeObj:
		n := NewObjNode(id)
		d.m.Index.Set(id, n)
		fields, ok := node[2].(map[string]any)
		if !ok {
			return ZeroID, fmt.Errorf("content of node %v must be an object", id)
		}
		for key, child := range fields {
			if n.Map[key], err = d.node(child, id); err != nil {
				break
			}
		}
	case nodeVec:
		n := NewVecNode(id)
		d.m.Index.Set(id, n)
		if len(items) > 256 {
			return ZeroID, ErrIndexOutOfRange
		}
		for i, child := range items {
			if child == nil {
				continue
			}
			if n.Map[i], err = d.node(child, id); err != nil {
				break
			}
		}
	case nodeStr:
		n := NewStrNode(id)
		d.m.Index.Set(id, n)
		n.Chunks, err = decodeCompactChunks(d, items, func(chunk []any) (string, int, error) {
			s, ok := chunk[1].(string)
			if !ok {
				return "", 0, fmt.Errorf("text chunk must be a string")
			}
			if len(chunk) > 2 {
				b, err := base64.StdEncoding.DecodeString(s)
				if s = string(b); err != nil || !isWTF8(s) {
					return "", 0, fmt.Errorf("invalid WTF-8 chunk")
				}
			}
			return s, utf16Len(s), nil
		})
		n.Chunks = inTextBlocks(n.Chunks)
	case nodeBin:
		n := NewBinNode(id)
		d.m.Index.Set(id, n)
		n.Chunks, err = decodeCompactChunks(d, items, func(chunk []any) ([]byte, int, error) {
			s, ok := chunk[1].(string)
			if !ok {
				return nil, 0, fmt.Errorf("binary chunk must be a string")
			}
			b, err := base64.StdEncoding.DecodeString(s)
			return b, len(b), err
		})
	case nodeArr:
		n := NewArrNode(id)
		d.m.Index.Set(id, n)
		n.Chunks, err = decodeCompactChunks(d, items, func(chunk []any) ([]ID, int, error) {
			nodes, ok := chunk[1].([]any)
			if !ok {
				return nil, 0, fmt.Errorf("array chunk must be an array")
			}
			ids := make([]ID, len(nodes))
			for i, child := range nodes {
				var err error
				if ids[i], err = d.node(child, id); err != nil {
					return nil, 0, err
				}
			}
			return ids, len(ids), nil
		})
	default:
		return ZeroID, fmt.Errorf("unknown node type %d", nodeType)
	}
	return id, err
}

func decodeCompactChunks[T any](d *compactModelDecoder, items []any, data func(chunk []any) (T, int, error)) ([]*RGAChunk[T], error) {
	var out []*RGAChunk[T]
	for _, raw := range items {
		chunk, ok := raw.([]any)
		if !ok || len(chunk) < 2 {
			return nil, fmt.Errorf("chunk must be an array")
		}
		id, err := d.id(chunk[0])
		if err != nil {
			return nil, err
		}
		c := &RGAChunk[T]{ID: id}
		if _, ok := chunk[1].(float64); ok {
			c.IsDeleted = true
			if c.Span, err = asInt(chunk[1]); c.Span < 0 {
				err = fmt.Errorf("negative span")
			}
		} else {
			c.Data, c.Span, err = data(chunk)
		}
		if err == nil && !d.clocks.covers(id, c.Span) {
			err = fmt.Errorf("chunk %v is ahead of its clock", id)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}
