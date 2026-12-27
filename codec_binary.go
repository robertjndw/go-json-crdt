package crdt

// The binary patch format of the specification, see "JSON CRDT Patch > Encoding >
// Binary Format" in spec/json-crdt-patch.md.
//
// Where the specification is unclear or silent, this implementation decides:
//
//   - The example at the end of the specification (29 bytes for {"foo": "bar"})
//     contradicts the format description. It has the length in the upper bits of
//     an operation header instead of the lower ones, and the flag of an ID set
//     when there is no session ID instead of when there is one. The description
//     is detailed and consistent, so it takes precedence.
//   - A length of zero is written as an explicit vu57, since zero length bits mean
//     that a vu57 follows.
//   - upd_arr, an extension, has opcode 15 and three IDs: the array, the element,
//     and the new value.

// Encode implements PatchCodec.
func (SpecBinaryPatchCodec) Encode(p *Patch) ([]byte, error) {
	if p == nil {
		return nil, ErrNilPatch
	}
	w := &patchWriter{sid: p.ID.SessionID}
	w.vu57(p.ID.SessionID)
	w.vu57(p.ID.Seq)
	if p.Meta == nil {
		w.u8(cborUndefined)
	} else {
		w.cbor(p.Meta, 0)
	}
	w.vu57(uint64(len(p.Ops)))
	for i := range p.Ops {
		w.op(&p.Ops[i])
	}
	return w.b, w.err
}

type patchWriter struct {
	binWriter
	sid uint64
}

func (w *patchWriter) id(id ID) {
	w.b1vu56(id.SessionID != w.sid, id.Seq)
	if id.SessionID != w.sid {
		w.vu57(id.SessionID)
	}
}

func (w *patchWriter) header(op OpType, length int) {
	if length > 0 && length <= 7 {
		w.u8(byte(op)<<3 | byte(length))
		return
	}
	w.u8(byte(op) << 3)
	w.vu57(uint64(length))
}

func (w *patchWriter) op(op *Operation) {
	switch op.Op {
	case OpNewCon:
		if id, ok := op.Value.(ID); ok {
			w.u8(byte(OpNewCon)<<3 | 1)
			w.id(id)
			return
		}
		w.u8(byte(OpNewCon) << 3)
		w.cbor(op.Value, 0)
	case OpNewVal, OpNewObj, OpNewVec, OpNewStr, OpNewBin, OpNewArr:
		w.u8(byte(op.Op) << 3)
	case OpInsVal:
		w.u8(byte(OpInsVal) << 3)
		w.id(op.Node)
		w.id(op.InsValID)
	case OpInsObj:
		w.header(OpInsObj, len(op.ObjEntries))
		w.id(op.Node)
		for _, e := range op.ObjEntries {
			w.cborText(e.Key)
			w.id(e.Value)
		}
	case OpInsVec:
		w.header(OpInsVec, len(op.VecEntries))
		w.id(op.Node)
		for _, e := range op.VecEntries {
			if e.Index < 0 || e.Index > 255 {
				w.fail()
			}
			w.u8(byte(e.Index))
			w.id(e.Value)
		}
	case OpInsStr:
		text := toValidUTF8(op.StrData)
		w.header(OpInsStr, len(text))
		w.id(op.Node)
		w.id(op.Ref)
		w.b = append(w.b, text...)
	case OpInsBin:
		w.header(OpInsBin, len(op.BinData))
		w.id(op.Node)
		w.id(op.Ref)
		w.b = append(w.b, op.BinData...)
	case OpInsArr:
		w.header(OpInsArr, len(op.ArrData))
		w.id(op.Node)
		w.id(op.Ref)
		for _, id := range op.ArrData {
			w.id(id)
		}
	case OpUpdArr:
		w.u8(byte(OpUpdArr) << 3)
		w.id(op.Node)
		w.id(op.Ref)
		w.id(op.UpdArrID)
	case OpDel:
		w.header(OpDel, len(op.Spans))
		w.id(op.Node)
		for _, s := range op.Spans {
			w.id(s.ID)
			w.vu57(uint64(s.Length))
		}
	case OpNop:
		w.header(OpNop, op.Span())
	default:
		w.fail()
	}
}

// Decode implements PatchCodec.
func (SpecBinaryPatchCodec) Decode(data []byte) (*Patch, error) {
	r := &patchReader{binReader: binReader{b: data}}
	r.sid = r.vu57()
	id := NewID(r.sid, r.vu57())
	meta := r.cbor(0)
	n := r.count(r.vu57(), 1)
	ops := make([]Operation, 0, min(n, maxPrealloc))
	for i := 0; i < n && r.err == nil; i++ {
		ops = append(ops, r.op())
	}
	if len(r.b) > 0 {
		r.fail()
	}
	if r.err != nil {
		return nil, r.err
	}
	p := NewPatch(id, ops)
	if !IsUndefined(meta) {
		p.Meta = meta
	}
	return p, nil
}

type patchReader struct {
	binReader
	sid uint64
}

func (r *patchReader) id() ID {
	foreign, seq := r.b1vu56()
	if foreign {
		return NewID(r.vu57(), seq)
	}
	return NewID(r.sid, seq)
}

func (r *patchReader) op() Operation {
	first := r.u8()
	opcode, length := OpType(first>>3), uint64(first&7)
	switch opcode {
	case OpInsObj, OpInsVec, OpInsStr, OpInsBin, OpInsArr, OpDel, OpNop:
		if length == 0 {
			length = r.vu57()
		}
	}
	switch opcode {
	case OpNewCon:
		if length == 1 {
			return NewConOp(r.id())
		}
		return NewConOp(r.cbor(0))
	case OpNewVal, OpNewObj, OpNewVec, OpNewStr, OpNewBin, OpNewArr:
		return Operation{Op: opcode}
	case OpInsVal:
		node := r.id()
		return InsValOp(node, r.id())
	case OpInsObj:
		node := r.id()
		entries := make([]ObjEntry, 0, r.count(length, 2))
		for range cap(entries) {
			key := r.cborText()
			entries = append(entries, ObjEntry{Key: key, Value: r.id()})
		}
		return InsObjOp(node, entries)
	case OpInsVec:
		node := r.id()
		entries := make([]VecEntry, 0, r.count(length, 2))
		for range cap(entries) {
			index := int(r.u8())
			entries = append(entries, VecEntry{Index: index, Value: r.id()})
		}
		return InsVecOp(node, entries)
	case OpInsStr:
		node, ref := r.id(), r.id()
		return InsStrOp(node, ref, toValidUTF8(string(r.bytes(r.count(length, 1)))))
	case OpInsBin:
		node, ref := r.id(), r.id()
		return InsBinOp(node, ref, append([]byte{}, r.bytes(r.count(length, 1))...))
	case OpInsArr:
		node, ref := r.id(), r.id()
		return InsArrOp(node, ref, r.ids(length))
	case OpUpdArr:
		node, ref := r.id(), r.id()
		return UpdArrOp(node, ref, r.id())
	case OpDel:
		node := r.id()
		spans := make([]IDSpan, 0, r.count(length, 2))
		for range cap(spans) {
			id := r.id()
			spans = append(spans, IDSpan{ID: id, Length: r.span(r.vu57())})
		}
		return DelOp(node, spans)
	case OpNop:
		return NopOp(r.span(length))
	}
	r.fail()
	return Operation{}
}

func (r *patchReader) ids(n uint64) []ID {
	ids := make([]ID, 0, r.count(n, 1))
	for range cap(ids) {
		ids = append(ids, r.id())
	}
	return ids
}
