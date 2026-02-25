package crdt

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
)

const (
	compactBinMarker = "__crdt_bin__"
)

// EncodePatchCompact encodes a patch into a compact JSON-like structure.
//
// The returned value is compatible with JSON serialization and mirrors the
// compact JSON-CRDT patch shape used by json-joy:
//
//	[
//	  [[sid, time], meta?],
//	  [op, ...],
//	  ...
//	]
func EncodePatchCompact(patch *Patch) ([]interface{}, error) {
	if patch == nil {
		return nil, fmt.Errorf("patch is nil")
	}
	if len(patch.Ops) == 0 {
		return nil, fmt.Errorf("empty patch")
	}

	sid := patch.ID.SessionID
	header := []interface{}{[]interface{}{patch.ID.SessionID, patch.ID.Seq}}
	if patch.Meta != nil {
		header = append(header, patch.Meta)
	}

	result := make([]interface{}, 0, len(patch.Ops)+1)
	result = append(result, header)

	for _, op := range patch.Ops {
		encoded, err := encodeCompactOp(sid, op)
		if err != nil {
			return nil, err
		}
		result = append(result, encoded)
	}

	return result, nil
}

// DecodePatchCompact decodes a compact JSON-like patch payload into a Patch.
func DecodePatchCompact(data []interface{}) (*Patch, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("empty compact patch")
	}

	header, ok := data[0].([]interface{})
	if !ok || len(header) == 0 {
		return nil, fmt.Errorf("invalid compact patch header")
	}

	idRaw := header[0]
	idTuple, ok := idRaw.([]interface{})
	if !ok || len(idTuple) != 2 {
		return nil, fmt.Errorf("invalid compact patch id")
	}

	sid, err := asUint64(idTuple[0])
	if err != nil {
		return nil, fmt.Errorf("invalid patch session id: %w", err)
	}
	seq, err := asUint64(idTuple[1])
	if err != nil {
		return nil, fmt.Errorf("invalid patch sequence: %w", err)
	}
	startID := NewID(sid, seq)

	ops := make([]Operation, 0, len(data)-1)
	for i := 1; i < len(data); i++ {
		opRaw, ok := data[i].([]interface{})
		if !ok {
			return nil, fmt.Errorf("invalid operation at index %d", i)
		}
		op, err := decodeCompactOp(sid, opRaw)
		if err != nil {
			return nil, fmt.Errorf("decode op %d: %w", i, err)
		}
		ops = append(ops, op)
	}

	patch := NewPatch(startID, ops)
	if len(header) > 1 {
		patch.Meta = header[1]
	}
	return patch, nil
}

// MarshalPatchCompact serializes a compact patch payload into JSON bytes.
func MarshalPatchCompact(patch *Patch) ([]byte, error) {
	compact, err := EncodePatchCompact(patch)
	if err != nil {
		return nil, err
	}
	return json.Marshal(compact)
}

// UnmarshalPatchCompact deserializes JSON compact patch bytes into a Patch.
func UnmarshalPatchCompact(data []byte) (*Patch, error) {
	var compact []interface{}
	if err := json.Unmarshal(data, &compact); err != nil {
		return nil, err
	}
	return DecodePatchCompact(compact)
}

// EncodePatchBinary encodes a patch to a binary blob.
//
// The binary format is zlib-compressed compact JSON payload.
func EncodePatchBinary(patch *Patch) ([]byte, error) {
	compactJSON, err := MarshalPatchCompact(patch)
	if err != nil {
		return nil, err
	}

	var out bytes.Buffer
	zw := zlib.NewWriter(&out)
	if _, err := zw.Write(compactJSON); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// DecodePatchBinary decodes a patch from a binary blob created by EncodePatchBinary.
func DecodePatchBinary(data []byte) (*Patch, error) {
	zr, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer zr.Close()

	payload, err := io.ReadAll(zr)
	if err != nil {
		return nil, err
	}
	return UnmarshalPatchCompact(payload)
}

func encodeCompactOp(baseSID uint64, op Operation) ([]interface{}, error) {
	switch op.Op {
	case OpNewCon:
		if _, ok := op.Value.(Undefined); ok {
			return []interface{}{int(OpNewCon)}, nil
		}
		if idValue, ok := op.Value.(ID); ok {
			return []interface{}{int(OpNewCon), encodeCompactTimestamp(baseSID, idValue), true}, nil
		}
		return []interface{}{int(OpNewCon), encodeCompactConValue(op.Value)}, nil
	case OpNewVal, OpNewObj, OpNewVec, OpNewStr, OpNewBin, OpNewArr:
		return []interface{}{int(op.Op)}, nil
	case OpInsVal:
		return []interface{}{int(OpInsVal), encodeCompactTimestamp(baseSID, op.Node), encodeCompactTimestamp(baseSID, op.InsValID)}, nil
	case OpInsObj:
		tuples := make([]interface{}, 0, len(op.ObjEntries))
		for _, entry := range op.ObjEntries {
			tuples = append(tuples, []interface{}{entry.Key, encodeCompactTimestamp(baseSID, entry.Value)})
		}
		return []interface{}{int(OpInsObj), encodeCompactTimestamp(baseSID, op.Node), tuples}, nil
	case OpInsVec:
		tuples := make([]interface{}, 0, len(op.VecEntries))
		for _, entry := range op.VecEntries {
			tuples = append(tuples, []interface{}{entry.Index, encodeCompactTimestamp(baseSID, entry.Value)})
		}
		return []interface{}{int(OpInsVec), encodeCompactTimestamp(baseSID, op.Node), tuples}, nil
	case OpInsStr:
		return []interface{}{int(OpInsStr), encodeCompactTimestamp(baseSID, op.Node), encodeCompactTimestamp(baseSID, op.Ref), op.StrData}, nil
	case OpInsBin:
		return []interface{}{int(OpInsBin), encodeCompactTimestamp(baseSID, op.Node), encodeCompactTimestamp(baseSID, op.Ref), base64.StdEncoding.EncodeToString(op.BinData)}, nil
	case OpInsArr:
		elements := make([]interface{}, 0, len(op.ArrData))
		for _, id := range op.ArrData {
			elements = append(elements, encodeCompactTimestamp(baseSID, id))
		}
		return []interface{}{int(OpInsArr), encodeCompactTimestamp(baseSID, op.Node), encodeCompactTimestamp(baseSID, op.Ref), elements}, nil
	case OpUpdArr:
		return []interface{}{int(OpUpdArr), encodeCompactTimestamp(baseSID, op.Node), encodeCompactTimestamp(baseSID, op.Ref), encodeCompactTimestamp(baseSID, op.UpdArrID)}, nil
	case OpDel:
		spans := make([]interface{}, 0, len(op.Spans))
		for _, span := range op.Spans {
			spans = append(spans, []interface{}{encodeCompactTimestamp(baseSID, span.ID), span.Length})
		}
		return []interface{}{int(OpDel), encodeCompactTimestamp(baseSID, op.Node), spans}, nil
	case OpNop:
		return []interface{}{int(OpNop), op.NopLen}, nil
	default:
		return nil, fmt.Errorf("unsupported op type %d", op.Op)
	}
}

func decodeCompactOp(baseSID uint64, op []interface{}) (Operation, error) {
	if len(op) == 0 {
		return Operation{}, fmt.Errorf("empty operation")
	}

	opcode, err := asInt(op[0])
	if err != nil {
		return Operation{}, fmt.Errorf("invalid opcode: %w", err)
	}

	switch OpType(opcode) {
	case OpNewCon:
		if len(op) == 1 {
			return NewConOp(Undefined{}), nil
		}
		if len(op) >= 3 {
			isTS, _ := op[2].(bool)
			if isTS {
				idValue, err := decodeCompactTimestamp(baseSID, op[1])
				if err != nil {
					return Operation{}, err
				}
				return NewConOp(idValue), nil
			}
		}
		return NewConOp(decodeCompactConValue(op[1])), nil
	case OpNewVal:
		return NewValOp(), nil
	case OpNewObj:
		return NewObjOp(), nil
	case OpNewVec:
		return NewVecOp(), nil
	case OpNewStr:
		return NewStrOp(), nil
	case OpNewBin:
		return NewBinOp(), nil
	case OpNewArr:
		return NewArrOp(), nil
	case OpInsVal:
		if len(op) < 3 {
			return Operation{}, fmt.Errorf("ins_val requires 2 arguments")
		}
		node, err := decodeCompactTimestamp(baseSID, op[1])
		if err != nil {
			return Operation{}, err
		}
		val, err := decodeCompactTimestamp(baseSID, op[2])
		if err != nil {
			return Operation{}, err
		}
		return InsValOp(node, val), nil
	case OpInsObj:
		if len(op) < 3 {
			return Operation{}, fmt.Errorf("ins_obj requires tuples")
		}
		node, err := decodeCompactTimestamp(baseSID, op[1])
		if err != nil {
			return Operation{}, err
		}
		raw, ok := op[2].([]interface{})
		if !ok {
			return Operation{}, fmt.Errorf("ins_obj tuples must be an array")
		}
		entries := make([]ObjEntry, 0, len(raw))
		for _, item := range raw {
			tuple, ok := item.([]interface{})
			if !ok || len(tuple) != 2 {
				return Operation{}, fmt.Errorf("invalid ins_obj tuple")
			}
			key, ok := tuple[0].(string)
			if !ok {
				return Operation{}, fmt.Errorf("ins_obj key must be string")
			}
			value, err := decodeCompactTimestamp(baseSID, tuple[1])
			if err != nil {
				return Operation{}, err
			}
			entries = append(entries, ObjEntry{Key: key, Value: value})
		}
		return InsObjOp(node, entries), nil
	case OpInsVec:
		if len(op) < 3 {
			return Operation{}, fmt.Errorf("ins_vec requires tuples")
		}
		node, err := decodeCompactTimestamp(baseSID, op[1])
		if err != nil {
			return Operation{}, err
		}
		raw, ok := op[2].([]interface{})
		if !ok {
			return Operation{}, fmt.Errorf("ins_vec tuples must be an array")
		}
		entries := make([]VecEntry, 0, len(raw))
		for _, item := range raw {
			tuple, ok := item.([]interface{})
			if !ok || len(tuple) != 2 {
				return Operation{}, fmt.Errorf("invalid ins_vec tuple")
			}
			index, err := asInt(tuple[0])
			if err != nil {
				return Operation{}, err
			}
			value, err := decodeCompactTimestamp(baseSID, tuple[1])
			if err != nil {
				return Operation{}, err
			}
			entries = append(entries, VecEntry{Index: index, Value: value})
		}
		return InsVecOp(node, entries), nil
	case OpInsStr:
		if len(op) < 4 {
			return Operation{}, fmt.Errorf("ins_str requires node, ref, data")
		}
		node, err := decodeCompactTimestamp(baseSID, op[1])
		if err != nil {
			return Operation{}, err
		}
		ref, err := decodeCompactTimestamp(baseSID, op[2])
		if err != nil {
			return Operation{}, err
		}
		data, ok := op[3].(string)
		if !ok {
			return Operation{}, fmt.Errorf("ins_str data must be string")
		}
		return InsStrOp(node, ref, data), nil
	case OpInsBin:
		if len(op) < 4 {
			return Operation{}, fmt.Errorf("ins_bin requires node, ref, data")
		}
		node, err := decodeCompactTimestamp(baseSID, op[1])
		if err != nil {
			return Operation{}, err
		}
		ref, err := decodeCompactTimestamp(baseSID, op[2])
		if err != nil {
			return Operation{}, err
		}
		b64, ok := op[3].(string)
		if !ok {
			return Operation{}, fmt.Errorf("ins_bin data must be base64 string")
		}
		buf, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return Operation{}, err
		}
		return InsBinOp(node, ref, buf), nil
	case OpInsArr:
		if len(op) < 4 {
			return Operation{}, fmt.Errorf("ins_arr requires node, ref, values")
		}
		node, err := decodeCompactTimestamp(baseSID, op[1])
		if err != nil {
			return Operation{}, err
		}
		ref, err := decodeCompactTimestamp(baseSID, op[2])
		if err != nil {
			return Operation{}, err
		}
		raw, ok := op[3].([]interface{})
		if !ok {
			return Operation{}, fmt.Errorf("ins_arr values must be an array")
		}
		ids := make([]ID, 0, len(raw))
		for _, item := range raw {
			id, err := decodeCompactTimestamp(baseSID, item)
			if err != nil {
				return Operation{}, err
			}
			ids = append(ids, id)
		}
		return InsArrOp(node, ref, ids), nil
	case OpUpdArr:
		if len(op) < 4 {
			return Operation{}, fmt.Errorf("upd_arr requires node, ref, value")
		}
		node, err := decodeCompactTimestamp(baseSID, op[1])
		if err != nil {
			return Operation{}, err
		}
		ref, err := decodeCompactTimestamp(baseSID, op[2])
		if err != nil {
			return Operation{}, err
		}
		value, err := decodeCompactTimestamp(baseSID, op[3])
		if err != nil {
			return Operation{}, err
		}
		return UpdArrOp(node, ref, value), nil
	case OpDel:
		if len(op) < 3 {
			return Operation{}, fmt.Errorf("del requires node and spans")
		}
		node, err := decodeCompactTimestamp(baseSID, op[1])
		if err != nil {
			return Operation{}, err
		}
		raw, ok := op[2].([]interface{})
		if !ok {
			return Operation{}, fmt.Errorf("del spans must be an array")
		}
		spans := make([]IDSpan, 0, len(raw))
		for _, item := range raw {
			tuple, ok := item.([]interface{})
			if !ok || len(tuple) != 2 {
				return Operation{}, fmt.Errorf("invalid del span")
			}
			id, err := decodeCompactTimestamp(baseSID, tuple[0])
			if err != nil {
				return Operation{}, err
			}
			length, err := asInt(tuple[1])
			if err != nil {
				return Operation{}, err
			}
			spans = append(spans, IDSpan{ID: id, Length: length})
		}
		return DelOp(node, spans), nil
	case OpNop:
		if len(op) < 2 {
			return NopOp(1), nil
		}
		length, err := asInt(op[1])
		if err != nil {
			return Operation{}, err
		}
		return NopOp(length), nil
	default:
		return Operation{}, fmt.Errorf("unsupported opcode: %d", opcode)
	}
}

func encodeCompactTimestamp(baseSID uint64, id ID) interface{} {
	if id.SessionID == baseSID {
		return id.Seq
	}
	return []interface{}{id.SessionID, id.Seq}
}

func decodeCompactTimestamp(baseSID uint64, value interface{}) (ID, error) {
	switch v := value.(type) {
	case float64:
		seq, err := asUint64(v)
		if err != nil {
			return ZeroID, err
		}
		return NewID(baseSID, seq), nil
	case int:
		return NewID(baseSID, uint64(v)), nil
	case int64:
		return NewID(baseSID, uint64(v)), nil
	case uint64:
		return NewID(baseSID, v), nil
	case []interface{}:
		if len(v) != 2 {
			return ZeroID, fmt.Errorf("invalid timestamp tuple")
		}
		sid, err := asUint64(v[0])
		if err != nil {
			return ZeroID, err
		}
		seq, err := asUint64(v[1])
		if err != nil {
			return ZeroID, err
		}
		return NewID(sid, seq), nil
	default:
		return ZeroID, fmt.Errorf("invalid timestamp type %T", value)
	}
}

func encodeCompactConValue(value interface{}) interface{} {
	switch v := value.(type) {
	case []byte:
		return map[string]interface{}{compactBinMarker: base64.StdEncoding.EncodeToString(v)}
	default:
		return value
	}
}

func decodeCompactConValue(value interface{}) interface{} {
	obj, ok := value.(map[string]interface{})
	if !ok {
		return value
	}
	raw, ok := obj[compactBinMarker]
	if !ok {
		return value
	}
	s, ok := raw.(string)
	if !ok {
		return value
	}
	decoded, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return value
	}
	return decoded
}

func asInt(v interface{}) (int, error) {
	switch x := v.(type) {
	case int:
		return x, nil
	case int64:
		return int(x), nil
	case uint64:
		return int(x), nil
	case float64:
		return int(x), nil
	default:
		return 0, fmt.Errorf("expected number, got %T", v)
	}
}

func asUint64(v interface{}) (uint64, error) {
	switch x := v.(type) {
	case uint64:
		return x, nil
	case int:
		if x < 0 {
			return 0, fmt.Errorf("negative integer")
		}
		return uint64(x), nil
	case int64:
		if x < 0 {
			return 0, fmt.Errorf("negative integer")
		}
		return uint64(x), nil
	case float64:
		if x < 0 {
			return 0, fmt.Errorf("negative number")
		}
		return uint64(x), nil
	default:
		return 0, fmt.Errorf("expected number, got %T", v)
	}
}
