package crdt

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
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
func EncodePatchCompact(patch *Patch) ([]any, error) {
	if patch == nil {
		return nil, fmt.Errorf("patch is nil")
	}
	if len(patch.Ops) == 0 {
		return nil, fmt.Errorf("empty patch")
	}

	sid := patch.ID.SessionID
	header := []any{[]any{patch.ID.SessionID, patch.ID.Seq}}
	if patch.Meta != nil {
		header = append(header, patch.Meta)
	}

	result := make([]any, 0, len(patch.Ops)+1)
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
func DecodePatchCompact(data []any) (*Patch, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("empty compact patch")
	}

	header, ok := data[0].([]any)
	if !ok || len(header) == 0 {
		return nil, fmt.Errorf("invalid compact patch header")
	}

	idRaw := header[0]
	idTuple, ok := idRaw.([]any)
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
		opRaw, ok := data[i].([]any)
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
	var compact []any
	if err := unmarshalJSON(data, &compact); err != nil {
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

// --- Verbose Patch Codec ---
// The verbose format uses human-readable JSON objects with named fields.

// opNames maps OpType to the verbose string name used in encoding.
var opNames = map[OpType]string{
	OpNewCon: "new_con",
	OpNewVal: "new_val",
	OpNewObj: "new_obj",
	OpNewVec: "new_vec",
	OpNewStr: "new_str",
	OpNewBin: "new_bin",
	OpNewArr: "new_arr",
	OpInsVal: "ins_val",
	OpInsObj: "ins_obj",
	OpInsVec: "ins_vec",
	OpInsStr: "ins_str",
	OpInsBin: "ins_bin",
	OpInsArr: "ins_arr",
	OpUpdArr: "upd_arr",
	OpDel:    "del",
	OpNop:    "nop",
}

// opFromName maps verbose string name back to OpType.
var opFromName = map[string]OpType{
	"new_con": OpNewCon,
	"new_val": OpNewVal,
	"new_obj": OpNewObj,
	"new_vec": OpNewVec,
	"new_str": OpNewStr,
	"new_bin": OpNewBin,
	"new_arr": OpNewArr,
	"ins_val": OpInsVal,
	"ins_obj": OpInsObj,
	"ins_vec": OpInsVec,
	"ins_str": OpInsStr,
	"ins_bin": OpInsBin,
	"ins_arr": OpInsArr,
	"upd_arr": OpUpdArr,
	"del":     OpDel,
	"nop":     OpNop,
}

// EncodePatchVerbose encodes a patch into a human-readable JSON structure.
//
// Format:
//
//	{
//	  "id": [sid, seq],
//	  "ops": [
//	    {"op": "new_con", "value": 42},
//	    {"op": "ins_val", "obj": [sid, seq], "value": [sid, seq]},
//	    ...
//	  ]
//	}
func EncodePatchVerbose(patch *Patch) (map[string]any, error) {
	if patch == nil {
		return nil, fmt.Errorf("patch is nil")
	}

	ops := make([]any, 0, len(patch.Ops))
	for _, op := range patch.Ops {
		encoded, err := encodeVerboseOp(op)
		if err != nil {
			return nil, err
		}
		ops = append(ops, encoded)
	}

	result := map[string]any{
		"id":  encodeVerboseID(patch.ID),
		"ops": ops,
	}
	if patch.Meta != nil {
		result["meta"] = patch.Meta
	}
	return result, nil
}

// DecodePatchVerbose decodes a verbose JSON patch structure into a Patch.
func DecodePatchVerbose(data map[string]any) (*Patch, error) {
	idRaw, ok := data["id"]
	if !ok {
		return nil, fmt.Errorf("missing 'id' field")
	}
	patchID, err := decodeVerboseID(idRaw)
	if err != nil {
		return nil, fmt.Errorf("invalid patch id: %w", err)
	}

	opsRaw, ok := data["ops"]
	if !ok {
		return nil, fmt.Errorf("missing 'ops' field")
	}
	opsArr, ok := opsRaw.([]any)
	if !ok {
		return nil, fmt.Errorf("'ops' must be an array")
	}

	ops := make([]Operation, 0, len(opsArr))
	for i, raw := range opsArr {
		opMap, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("op %d must be an object", i)
		}
		op, err := decodeVerboseOp(opMap)
		if err != nil {
			return nil, fmt.Errorf("decode op %d: %w", i, err)
		}
		ops = append(ops, op)
	}

	patch := NewPatch(patchID, ops)
	if meta, ok := data["meta"]; ok {
		patch.Meta = meta
	}
	return patch, nil
}

// MarshalPatchVerbose serializes a patch to verbose JSON bytes.
func MarshalPatchVerbose(patch *Patch) ([]byte, error) {
	verbose, err := EncodePatchVerbose(patch)
	if err != nil {
		return nil, err
	}
	return json.Marshal(verbose)
}

// UnmarshalPatchVerbose deserializes verbose JSON bytes into a Patch.
func UnmarshalPatchVerbose(data []byte) (*Patch, error) {
	var verbose map[string]any
	if err := unmarshalJSON(data, &verbose); err != nil {
		return nil, err
	}
	return DecodePatchVerbose(verbose)
}

func encodeVerboseID(id ID) []any {
	return []any{id.SessionID, id.Seq}
}

func decodeVerboseID(v any) (ID, error) {
	arr, ok := v.([]any)
	if !ok || len(arr) != 2 {
		return ZeroID, fmt.Errorf("ID must be [sid, seq]")
	}
	sid, err := asUint64(arr[0])
	if err != nil {
		return ZeroID, err
	}
	seq, err := asUint64(arr[1])
	if err != nil {
		return ZeroID, err
	}
	return NewID(sid, seq), nil
}

func encodeVerboseOp(op Operation) (map[string]any, error) {
	name, ok := opNames[op.Op]
	if !ok {
		return nil, fmt.Errorf("unsupported op type %d", op.Op)
	}
	result := map[string]any{
		"op": name,
	}

	switch op.Op {
	case OpNewCon:
		if _, ok := op.Value.(Undefined); ok {
			// undefined: no value field
		} else if idValue, ok := op.Value.(ID); ok {
			result["timestamp"] = encodeVerboseID(idValue)
		} else if b, ok := op.Value.([]byte); ok {
			result["value"] = base64.StdEncoding.EncodeToString(b)
			result["encoding"] = "base64"
		} else {
			result["value"] = op.Value
		}
	case OpNewVal, OpNewObj, OpNewVec, OpNewStr, OpNewBin, OpNewArr:
		// no extra fields
	case OpInsVal:
		result["obj"] = encodeVerboseID(op.Node)
		result["value"] = encodeVerboseID(op.InsValID)
	case OpInsObj:
		result["obj"] = encodeVerboseID(op.Node)
		tuples := make([]any, 0, len(op.ObjEntries))
		for _, e := range op.ObjEntries {
			tuples = append(tuples, []any{e.Key, encodeVerboseID(e.Value)})
		}
		result["value"] = tuples
	case OpInsVec:
		result["obj"] = encodeVerboseID(op.Node)
		tuples := make([]any, 0, len(op.VecEntries))
		for _, e := range op.VecEntries {
			tuples = append(tuples, []any{e.Index, encodeVerboseID(e.Value)})
		}
		result["value"] = tuples
	case OpInsStr:
		result["obj"] = encodeVerboseID(op.Node)
		result["after"] = encodeVerboseID(op.Ref)
		result["value"] = op.StrData
	case OpInsBin:
		result["obj"] = encodeVerboseID(op.Node)
		result["after"] = encodeVerboseID(op.Ref)
		result["value"] = base64.StdEncoding.EncodeToString(op.BinData)
	case OpInsArr:
		result["obj"] = encodeVerboseID(op.Node)
		result["after"] = encodeVerboseID(op.Ref)
		elements := make([]any, 0, len(op.ArrData))
		for _, id := range op.ArrData {
			elements = append(elements, encodeVerboseID(id))
		}
		result["value"] = elements
	case OpUpdArr:
		result["obj"] = encodeVerboseID(op.Node)
		result["ref"] = encodeVerboseID(op.Ref)
		result["value"] = encodeVerboseID(op.UpdArrID)
	case OpDel:
		result["obj"] = encodeVerboseID(op.Node)
		spans := make([]any, 0, len(op.Spans))
		for _, s := range op.Spans {
			spans = append(spans, []any{encodeVerboseID(s.ID), s.Length})
		}
		result["what"] = spans
	case OpNop:
		if op.NopLen > 1 {
			result["len"] = op.NopLen
		}
	}

	return result, nil
}

func decodeVerboseOp(obj map[string]any) (Operation, error) {
	nameRaw, ok := obj["op"]
	if !ok {
		return Operation{}, fmt.Errorf("missing 'op' field")
	}
	name, ok := nameRaw.(string)
	if !ok {
		return Operation{}, fmt.Errorf("'op' must be a string")
	}
	opType, ok := opFromName[name]
	if !ok {
		return Operation{}, fmt.Errorf("unknown op: %s", name)
	}

	switch opType {
	case OpNewCon:
		if ts, ok := obj["timestamp"]; ok {
			id, err := decodeVerboseID(ts)
			if err != nil {
				return Operation{}, err
			}
			return NewConOp(id), nil
		}
		val, hasVal := obj["value"]
		if !hasVal {
			return NewConOp(Undefined{}), nil
		}
		// Handle base64-encoded binary
		if enc, ok := obj["encoding"]; ok {
			if encStr, ok := enc.(string); ok && encStr == "base64" {
				if s, ok := val.(string); ok {
					decoded, err := base64.StdEncoding.DecodeString(s)
					if err != nil {
						return Operation{}, err
					}
					return NewConOp(decoded), nil
				}
			}
		}
		return NewConOp(val), nil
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
		node, err := decodeVerboseID(obj["obj"])
		if err != nil {
			return Operation{}, fmt.Errorf("ins_val obj: %w", err)
		}
		val, err := decodeVerboseID(obj["value"])
		if err != nil {
			return Operation{}, fmt.Errorf("ins_val value: %w", err)
		}
		return InsValOp(node, val), nil
	case OpInsObj:
		node, err := decodeVerboseID(obj["obj"])
		if err != nil {
			return Operation{}, fmt.Errorf("ins_obj obj: %w", err)
		}
		rawTuples, ok := obj["value"].([]any)
		if !ok {
			return Operation{}, fmt.Errorf("ins_obj value must be array")
		}
		entries := make([]ObjEntry, 0, len(rawTuples))
		for _, item := range rawTuples {
			tuple, ok := item.([]any)
			if !ok || len(tuple) != 2 {
				return Operation{}, fmt.Errorf("invalid ins_obj tuple")
			}
			key, ok := tuple[0].(string)
			if !ok {
				return Operation{}, fmt.Errorf("ins_obj key must be string")
			}
			value, err := decodeVerboseID(tuple[1])
			if err != nil {
				return Operation{}, err
			}
			entries = append(entries, ObjEntry{Key: key, Value: value})
		}
		return InsObjOp(node, entries), nil
	case OpInsVec:
		node, err := decodeVerboseID(obj["obj"])
		if err != nil {
			return Operation{}, fmt.Errorf("ins_vec obj: %w", err)
		}
		rawTuples, ok := obj["value"].([]any)
		if !ok {
			return Operation{}, fmt.Errorf("ins_vec value must be array")
		}
		entries := make([]VecEntry, 0, len(rawTuples))
		for _, item := range rawTuples {
			tuple, ok := item.([]any)
			if !ok || len(tuple) != 2 {
				return Operation{}, fmt.Errorf("invalid ins_vec tuple")
			}
			idx, err := asInt(tuple[0])
			if err != nil {
				return Operation{}, err
			}
			value, err := decodeVerboseID(tuple[1])
			if err != nil {
				return Operation{}, err
			}
			entries = append(entries, VecEntry{Index: idx, Value: value})
		}
		return InsVecOp(node, entries), nil
	case OpInsStr:
		node, err := decodeVerboseID(obj["obj"])
		if err != nil {
			return Operation{}, fmt.Errorf("ins_str obj: %w", err)
		}
		ref, err := decodeVerboseID(obj["after"])
		if err != nil {
			return Operation{}, fmt.Errorf("ins_str after: %w", err)
		}
		data, ok := obj["value"].(string)
		if !ok {
			return Operation{}, fmt.Errorf("ins_str value must be string")
		}
		return InsStrOp(node, ref, data), nil
	case OpInsBin:
		node, err := decodeVerboseID(obj["obj"])
		if err != nil {
			return Operation{}, fmt.Errorf("ins_bin obj: %w", err)
		}
		ref, err := decodeVerboseID(obj["after"])
		if err != nil {
			return Operation{}, fmt.Errorf("ins_bin after: %w", err)
		}
		b64, ok := obj["value"].(string)
		if !ok {
			return Operation{}, fmt.Errorf("ins_bin value must be base64 string")
		}
		buf, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return Operation{}, err
		}
		return InsBinOp(node, ref, buf), nil
	case OpInsArr:
		node, err := decodeVerboseID(obj["obj"])
		if err != nil {
			return Operation{}, fmt.Errorf("ins_arr obj: %w", err)
		}
		ref, err := decodeVerboseID(obj["after"])
		if err != nil {
			return Operation{}, fmt.Errorf("ins_arr after: %w", err)
		}
		rawElems, ok := obj["value"].([]any)
		if !ok {
			return Operation{}, fmt.Errorf("ins_arr value must be array")
		}
		ids := make([]ID, 0, len(rawElems))
		for _, item := range rawElems {
			id, err := decodeVerboseID(item)
			if err != nil {
				return Operation{}, err
			}
			ids = append(ids, id)
		}
		return InsArrOp(node, ref, ids), nil
	case OpUpdArr:
		node, err := decodeVerboseID(obj["obj"])
		if err != nil {
			return Operation{}, fmt.Errorf("upd_arr obj: %w", err)
		}
		ref, err := decodeVerboseID(obj["ref"])
		if err != nil {
			return Operation{}, fmt.Errorf("upd_arr ref: %w", err)
		}
		val, err := decodeVerboseID(obj["value"])
		if err != nil {
			return Operation{}, fmt.Errorf("upd_arr value: %w", err)
		}
		return UpdArrOp(node, ref, val), nil
	case OpDel:
		node, err := decodeVerboseID(obj["obj"])
		if err != nil {
			return Operation{}, fmt.Errorf("del obj: %w", err)
		}
		rawSpans, ok := obj["what"].([]any)
		if !ok {
			return Operation{}, fmt.Errorf("del what must be array")
		}
		spans := make([]IDSpan, 0, len(rawSpans))
		for _, item := range rawSpans {
			tuple, ok := item.([]any)
			if !ok || len(tuple) != 2 {
				return Operation{}, fmt.Errorf("invalid del span")
			}
			id, err := decodeVerboseID(tuple[0])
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
		length := 1
		if l, ok := obj["len"]; ok {
			n, err := asInt(l)
			if err != nil {
				return Operation{}, err
			}
			length = n
		}
		return NopOp(length), nil
	default:
		return Operation{}, fmt.Errorf("unhandled op: %s", name)
	}
}

func encodeCompactOp(baseSID uint64, op Operation) ([]any, error) {
	switch op.Op {
	case OpNewCon:
		if _, ok := op.Value.(Undefined); ok {
			return []any{int(OpNewCon)}, nil
		}
		if idValue, ok := op.Value.(ID); ok {
			return []any{int(OpNewCon), encodeCompactTimestamp(baseSID, idValue), true}, nil
		}
		return []any{int(OpNewCon), encodeCompactConValue(op.Value)}, nil
	case OpNewVal, OpNewObj, OpNewVec, OpNewStr, OpNewBin, OpNewArr:
		return []any{int(op.Op)}, nil
	case OpInsVal:
		return []any{int(OpInsVal), encodeCompactTimestamp(baseSID, op.Node), encodeCompactTimestamp(baseSID, op.InsValID)}, nil
	case OpInsObj:
		tuples := make([]any, 0, len(op.ObjEntries))
		for _, entry := range op.ObjEntries {
			tuples = append(tuples, []any{entry.Key, encodeCompactTimestamp(baseSID, entry.Value)})
		}
		return []any{int(OpInsObj), encodeCompactTimestamp(baseSID, op.Node), tuples}, nil
	case OpInsVec:
		tuples := make([]any, 0, len(op.VecEntries))
		for _, entry := range op.VecEntries {
			tuples = append(tuples, []any{entry.Index, encodeCompactTimestamp(baseSID, entry.Value)})
		}
		return []any{int(OpInsVec), encodeCompactTimestamp(baseSID, op.Node), tuples}, nil
	case OpInsStr:
		return []any{int(OpInsStr), encodeCompactTimestamp(baseSID, op.Node), encodeCompactTimestamp(baseSID, op.Ref), op.StrData}, nil
	case OpInsBin:
		return []any{int(OpInsBin), encodeCompactTimestamp(baseSID, op.Node), encodeCompactTimestamp(baseSID, op.Ref), base64.StdEncoding.EncodeToString(op.BinData)}, nil
	case OpInsArr:
		elements := make([]any, 0, len(op.ArrData))
		for _, id := range op.ArrData {
			elements = append(elements, encodeCompactTimestamp(baseSID, id))
		}
		return []any{int(OpInsArr), encodeCompactTimestamp(baseSID, op.Node), encodeCompactTimestamp(baseSID, op.Ref), elements}, nil
	case OpUpdArr:
		return []any{int(OpUpdArr), encodeCompactTimestamp(baseSID, op.Node), encodeCompactTimestamp(baseSID, op.Ref), encodeCompactTimestamp(baseSID, op.UpdArrID)}, nil
	case OpDel:
		spans := make([]any, 0, len(op.Spans))
		for _, span := range op.Spans {
			spans = append(spans, []any{encodeCompactTimestamp(baseSID, span.ID), span.Length})
		}
		return []any{int(OpDel), encodeCompactTimestamp(baseSID, op.Node), spans}, nil
	case OpNop:
		return []any{int(OpNop), op.NopLen}, nil
	default:
		return nil, fmt.Errorf("unsupported op type %d", op.Op)
	}
}

func decodeCompactOp(baseSID uint64, op []any) (Operation, error) {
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
		raw, ok := op[2].([]any)
		if !ok {
			return Operation{}, fmt.Errorf("ins_obj tuples must be an array")
		}
		entries := make([]ObjEntry, 0, len(raw))
		for _, item := range raw {
			tuple, ok := item.([]any)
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
		raw, ok := op[2].([]any)
		if !ok {
			return Operation{}, fmt.Errorf("ins_vec tuples must be an array")
		}
		entries := make([]VecEntry, 0, len(raw))
		for _, item := range raw {
			tuple, ok := item.([]any)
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
		raw, ok := op[3].([]any)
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
		raw, ok := op[2].([]any)
		if !ok {
			return Operation{}, fmt.Errorf("del spans must be an array")
		}
		spans := make([]IDSpan, 0, len(raw))
		for _, item := range raw {
			tuple, ok := item.([]any)
			if ok && len(tuple) == 3 { // [sid, seq, length] as in the specification
				tuple = []any{tuple[:2], tuple[2]}
			}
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

func encodeCompactTimestamp(baseSID uint64, id ID) any {
	if id.SessionID == baseSID {
		return id.Seq
	}
	return []any{id.SessionID, id.Seq}
}

func decodeCompactTimestamp(baseSID uint64, value any) (ID, error) {
	switch v := value.(type) {
	case float64, int, int64, uint64:
		seq, err := asUint64(v)
		if err != nil {
			return ZeroID, err
		}
		return NewID(baseSID, seq), nil
	case []any:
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

func encodeCompactConValue(value any) any {
	switch v := value.(type) {
	case []byte:
		return map[string]any{compactBinMarker: base64.StdEncoding.EncodeToString(v)}
	default:
		return value
	}
}

func decodeCompactConValue(value any) any {
	obj, ok := value.(map[string]any)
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

// unmarshalJSON is json.Unmarshal, but keeps integers exact that a float64 cannot
// represent: they become an int64 or uint64. All other numbers are float64.
func unmarshalJSON[T []any | map[string]any](data []byte, out *T) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("unexpected data after the JSON value")
	}
	_, err := convertNumbers(any(*out))
	return err
}

// convertNumbers replaces every json.Number in a value, in place if possible.
func convertNumbers(v any) (_ any, err error) {
	switch v := v.(type) {
	case json.Number:
		const exact = 1 << 53
		if n, err := strconv.ParseInt(string(v), 10, 64); err == nil && (n >= exact || n <= -exact) {
			return n, nil
		}
		if n, err := strconv.ParseUint(string(v), 10, 64); err == nil && n >= exact {
			return n, nil
		}
		return v.Float64()
	case []any:
		for i := range v {
			if v[i], err = convertNumbers(v[i]); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		for key := range v {
			if v[key], err = convertNumbers(v[key]); err != nil {
				return nil, err
			}
		}
	}
	return v, nil
}

func asInt(v any) (int, error) {
	switch x := v.(type) {
	case int:
		return x, nil
	case int64:
		return int(x), nil
	case uint64:
		if x > math.MaxInt {
			return 0, fmt.Errorf("%d is out of range", x)
		}
		return int(x), nil
	case float64:
		return int(x), nil
	default:
		return 0, fmt.Errorf("expected number, got %T", v)
	}
}

func asUint64(v any) (uint64, error) {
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
		if x < 0 || x >= 1<<64 {
			return 0, fmt.Errorf("number out of range")
		}
		return uint64(x), nil
	default:
		return 0, fmt.Errorf("expected number, got %T", v)
	}
}

// MarshalJSON encodes the anchor as [node sid, node seq, elem sid, elem seq, bias].
func (a Anchor) MarshalJSON() ([]byte, error) {
	return json.Marshal([5]uint64{a.NodeID.SessionID, a.NodeID.Seq, a.ElemID.SessionID, a.ElemID.Seq, uint64(a.Bias)})
}

// UnmarshalJSON decodes the format written by MarshalJSON.
func (a *Anchor) UnmarshalJSON(data []byte) error {
	var v []uint64
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if len(v) != 5 || v[4] > uint64(BiasRight) {
		return errInvalidAnchor
	}
	*a = Anchor{NodeID: NewID(v[0], v[1]), ElemID: NewID(v[2], v[3]), Bias: AnchorBias(v[4])}
	return nil
}

// MarshalJSON encodes the selection as [anchor, head].
func (s Selection) MarshalJSON() ([]byte, error) {
	return json.Marshal([2]Anchor{s.Anchor, s.Head})
}

// UnmarshalJSON decodes the format written by MarshalJSON.
func (s *Selection) UnmarshalJSON(data []byte) error {
	var v []Anchor
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if len(v) != 2 {
		return errInvalidAnchor
	}
	*s = Selection{Anchor: v[0], Head: v[1]}
	return nil
}
