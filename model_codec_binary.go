package crdt

import "slices"

// The binary structural format of the specification, see "JSON CRDT > Encoding >
// Structural Encoding > Binary Structural Format" in spec/json-crdt.md.
//
// Where the specification is unclear or silent, this implementation decides:
//
//   - The first clock in the table has the session index 1. Index 0 stands for
//     the system session, whose only ID is 0.0. The specification needs that ID
//     for the undefined value of a val node, represents gaps in a vec by a zero
//     byte, and negates indices in the compact format, where 0 would be
//     ambiguous.
//   - The first clock holds the next unused sequence number of the local session,
//     the others hold the latest one of each peer.
//   - The flag of an ID that does not fit into one byte is set.
//
// Extensions, which are absent from documents that do not need them:
//
//   - A node of type 7, without a value, refers to a node that is used in several
//     places and has been encoded before, or that does not exist (yet).
//   - Nodes that cannot be reached from the root follow the clock table: a vu57
//     with their number, then the nodes. Patches under way may refer to them.
//   - A chunk of text that contains half of a surrogate pair is a CBOR byte string
//     with the text in WTF-8.

const (
	nodeCon = iota
	nodeVal
	nodeObj
	nodeVec
	nodeStr
	nodeBin
	nodeArr
	nodeRef
)

// clockTable translates between IDs and pairs of session index and distance to
// the clock of that session.
type clockTable struct {
	clocks []ID
	index  map[uint64]int    // only for encoding
	latest map[uint64]uint64 // only for decoding
}

// newClockTable makes sure that no ID in the model is ahead of its clock. It fails
// if there are nodes or elements of the system session, which cannot create any,
// and if a clock is beyond what the decoders accept.
func newClockTable(m *Model) (*clockTable, error) {
	if m == nil {
		return nil, ErrNilModel
	}
	system := false
	latest := make(map[uint64]uint64, len(m.Peers)+1)
	for sid, seq := range m.Peers {
		latest[sid] = seq
	}
	see := func(ids ...ID) {
		for _, id := range ids {
			latest[id.SessionID] = max(latest[id.SessionID], id.Seq)
			system = system || id.SessionID == SessionSystem && !id.IsZero()
		}
	}
	see(m.Root.Value)
	for id, node := range m.Index.nodes {
		see(id)
		switch n := node.(type) {
		case *ConNode:
			// Any timestamp, even one of the system session.
			if id, ok := n.Value.(ID); ok && id.SessionID != SessionSystem {
				see(id)
			}
		case *ValNode:
			see(n.Value)
		case *ObjNode:
			for _, child := range n.Map {
				see(child)
			}
		case *VecNode:
			for _, child := range n.Map {
				see(child)
			}
		case *StrNode:
			system = seeChunks(n.Chunks, see) || system
		case *BinNode:
			system = seeChunks(n.Chunks, see) || system
		case *ArrNode:
			system = seeChunks(n.Chunks, see) || system
			for _, c := range n.Chunks {
				see(c.Data...)
			}
		}
	}

	if system {
		return nil, ErrNotEncodable
	}

	local := m.Clock.CurrentID()
	if seq, ok := latest[local.SessionID]; ok {
		local.Seq = max(local.Seq, seq+1)
	}
	delete(latest, local.SessionID)
	delete(latest, SessionSystem)
	t := &clockTable{clocks: []ID{local}, index: map[uint64]int{local.SessionID: 1}}
	sids := make([]uint64, 0, len(latest))
	for sid := range latest {
		sids = append(sids, sid)
	}
	slices.Sort(sids)
	for _, sid := range sids {
		t.clocks = append(t.clocks, NewID(sid, latest[sid]))
		t.index[sid] = len(t.clocks)
	}
	for _, c := range t.clocks {
		if c.SessionID > maxSafeInteger || c.Seq > maxSafeInteger {
			return nil, ErrNotEncodable
		}
	}
	return t, nil
}

func seeChunks[T any](chunks []*RGAChunk[T], see func(...ID)) (system bool) {
	for _, c := range chunks {
		see(c.ID.Tick(uint64(max(c.Span, 1) - 1)))
		system = system || c.ID.SessionID == SessionSystem
	}
	return system
}

func (t *clockTable) relative(id ID) (index, distance uint64) {
	i := t.index[id.SessionID]
	if i == 0 {
		return 0, id.Seq
	}
	return uint64(i), t.clocks[i-1].Seq - id.Seq
}

func (t *clockTable) absolute(index, distance uint64) (ID, bool) {
	if index == 0 {
		return NewID(SessionSystem, distance), true
	}
	if index > uint64(len(t.clocks)) || distance > t.clocks[index-1].Seq {
		return ZeroID, false
	}
	clock := t.clocks[index-1]
	return NewID(clock.SessionID, clock.Seq-distance), true
}

// decoded adds a clock that was read from a document.
func (t *clockTable) decoded(clock ID) bool {
	if clock.SessionID == SessionSystem || clock.SessionID > maxSafeInteger || clock.Seq > maxSafeInteger {
		return false
	}
	if t.latest == nil {
		t.latest = make(map[uint64]uint64)
	}
	latest := clock.Seq
	t.clocks = append(t.clocks, clock)
	if len(t.clocks) == 1 { // the next unused ID
		if latest == 0 {
			return true // nothing was created yet
		}
		latest--
	}
	t.latest[clock.SessionID] = max(t.latest[clock.SessionID], latest)
	return true
}

// covers reports whether a decoded node or chunk is within the clock of its
// session. If not, its IDs would be assigned again. The system session has no
// clock, since it does not create anything.
func (t *clockTable) covers(id ID, span int) bool {
	latest, ok := t.latest[id.SessionID]
	return ok && uint64(span) <= maxSafeInteger && id.Seq+uint64(max(span, 1)-1) <= latest
}

// detachedNodes returns the nodes that have not been visited, parents first.
func detachedNodes(m *Model, visited map[ID]bool) []ID {
	var ids []ID
	for id := range m.Index.nodes {
		if !visited[id] {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, ID.Compare)
	return ids
}

// newDecodedModel returns an empty model whose clock is ahead of all others. The
// first clock is the next unused ID of the session that encoded the model.
func newDecodedModel(sessionID uint64, clocks []ID) *Model {
	m := NewServerModel(1)
	m.Clock.SessionID = sessionID
	for i, id := range clocks {
		if i == 0 {
			if id.Seq == 0 {
				continue
			}
			id.Seq--
		}
		m.Clock.Observe(id)
		if id.SessionID != sessionID && id.Seq > m.Peers[id.SessionID] {
			m.Peers[id.SessionID] = id.Seq
		}
	}
	return m
}

// ---------- Encoder ----------

type modelWriter struct {
	binWriter
	m       *Model
	clocks  *clockTable
	visited map[ID]bool
}

// Encode implements ModelCodec.
func (SpecBinaryModelCodec) Encode(m *Model) ([]byte, error) {
	clocks, err := newClockTable(m)
	if err != nil {
		return nil, err
	}
	w := &modelWriter{m: m, clocks: clocks, visited: make(map[ID]bool)}
	w.b = make([]byte, 4, 1024)
	w.node(m.Root.Value, 0)
	offset := len(w.b) - 4
	if offset > 1<<31-1 {
		w.fail()
	}
	w.b[0], w.b[1], w.b[2], w.b[3] = byte(offset>>24), byte(offset>>16), byte(offset>>8), byte(offset)
	w.vu57(uint64(len(w.clocks.clocks)))
	for _, c := range w.clocks.clocks {
		w.vu57(c.SessionID)
		w.vu57(c.Seq)
	}

	if ids := detachedNodes(m, w.visited); len(ids) > 0 {
		nodes := &modelWriter{m: m, clocks: w.clocks, visited: w.visited}
		n := 0
		for _, id := range ids {
			if !w.visited[id] { // by one of the previous nodes
				nodes.node(id, 0)
				n++
			}
		}
		w.vu57(uint64(n))
		w.b = append(w.b, nodes.b...)
		if nodes.err != nil {
			w.err = nodes.err
		}
	}
	return w.result()
}

func (w *modelWriter) id(id ID) {
	index, distance := w.clocks.relative(id)
	if index < 8 && distance < 16 {
		w.u8(byte(index<<4 | distance))
		return
	}
	w.b1vu56(true, index)
	w.vu57(distance)
}

func (w *modelWriter) header(id ID, nodeType byte, length int) {
	w.id(id)
	if length < 31 {
		w.u8(nodeType<<5 | byte(length))
		return
	}
	w.u8(nodeType<<5 | 31)
	w.vu57(uint64(length))
}

func (w *modelWriter) node(id ID, depth int) {
	if depth > maxNesting {
		w.fail()
	}
	if w.err != nil {
		return
	}
	if id.IsZero() {
		w.header(id, nodeCon, 0)
		w.u8(cborUndefined)
		return
	}
	node := w.m.Index.Get(id)
	if node == nil || w.visited[id] {
		w.header(id, nodeRef, 0)
		return
	}
	w.visited[id] = true

	switch n := node.(type) {
	case *ConNode:
		if ts, ok := n.Value.(ID); ok {
			w.header(id, nodeCon, 1)
			w.id(ts)
			return
		}
		w.header(id, nodeCon, 0)
		w.cbor(n.Value, 0)
	case *ValNode:
		w.header(id, nodeVal, 0)
		w.node(n.Value, depth+1)
	case *ObjNode:
		keys := make([]string, 0, len(n.Map))
		for key := range n.Map {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		w.header(id, nodeObj, len(keys))
		for _, key := range keys {
			w.cborText(key)
			w.node(n.Map[key], depth+1)
		}
	case *VecNode:
		size := 0
		for i := range n.Map {
			size = max(size, i+1)
		}
		w.header(id, nodeVec, size)
		for i := range size {
			if child, ok := n.Map[i]; ok {
				w.node(child, depth+1)
			} else {
				w.u8(0)
			}
		}
	case *StrNode:
		w.header(id, nodeStr, len(n.Chunks))
		for _, c := range n.Chunks {
			w.id(c.ID)
			switch {
			case c.IsDeleted:
				w.u8(0)
				w.vu57(uint64(c.Span))
			case replaceLoneSurrogates(c.Data) != c.Data:
				w.cborHead(cborBytes, uint64(len(c.Data)))
				w.b = append(w.b, c.Data...)
			default:
				w.cborText(c.Data)
			}
		}
	case *BinNode:
		w.header(id, nodeBin, len(n.Chunks))
		for _, c := range n.Chunks {
			w.id(c.ID)
			w.b1vu56(c.IsDeleted, uint64(c.Span))
			if !c.IsDeleted {
				w.b = append(w.b, c.Data...)
			}
		}
	case *ArrNode:
		w.header(id, nodeArr, len(n.Chunks))
		for _, c := range n.Chunks {
			w.id(c.ID)
			w.b1vu56(c.IsDeleted, uint64(c.Span))
			if !c.IsDeleted {
				for _, child := range c.Data {
					w.node(child, depth+1)
				}
			}
		}
	default:
		w.fail()
	}
}

// ---------- Decoder ----------

type modelReader struct {
	binReader
	m      *Model
	clocks clockTable
}

// Decode implements ModelCodec.
func (SpecBinaryModelCodec) Decode(data []byte, sessionID uint64) (*Model, error) {
	if sessionID != SessionServer && sessionID < MinSessionID {
		return nil, ErrReservedSession
	}
	r := &modelReader{binReader: binReader{b: data}}
	offset := 0
	for range 4 {
		offset = offset<<8 | int(r.u8())
	}
	root := r.bytes(offset)

	for range r.count(r.vu57(), 2) {
		sid := r.vu57()
		if !r.clocks.decoded(NewID(sid, r.vu57())) {
			r.fail()
		}
		if r.err != nil {
			return nil, r.err
		}
	}
	rest := r.b
	r.m = newDecodedModel(sessionID, r.clocks.clocks)

	r.b = root
	r.m.Root.Value = r.node(ZeroID, 0)
	if len(r.b) > 0 {
		r.fail()
	}
	if r.err == nil && len(rest) > 0 {
		r.b = rest
		for range r.count(r.vu57(), 2) {
			r.node(ZeroID, 0)
			if r.err != nil {
				return nil, r.err
			}
		}
		if len(r.b) > 0 {
			r.fail()
		}
	}
	if r.err != nil {
		return nil, r.err
	}
	return r.m, nil
}

func (r *modelReader) id() ID {
	var index, distance uint64
	if len(r.b) > 0 && r.b[0] < 0x80 {
		first := r.u8()
		index, distance = uint64(first>>4), uint64(first&0xF)
	} else {
		_, index = r.b1vu56()
		distance = r.vu57()
	}
	id, ok := r.clocks.absolute(index, distance)
	if !ok {
		r.fail()
	}
	return id
}

func (r *modelReader) checkChunk(id ID, span int) {
	if !r.clocks.covers(id, span) {
		r.fail()
	}
}

// node decodes a node and everything below it, and returns its ID.
func (r *modelReader) node(parent ID, depth int) ID {
	if depth > maxNesting {
		r.fail()
	}
	id := r.id()
	tl := r.u8()
	nodeType, length := tl>>5, uint64(tl&31)
	if length == 31 {
		length = r.vu57()
	}
	if id.IsZero() {
		if nodeType != nodeCon || length != 0 || r.u8() != cborUndefined {
			r.fail()
		}
		return ZeroID
	}
	// Children are younger than their parents, so there are no cycles.
	if r.err != nil || !r.clocks.covers(id, 1) || !id.GreaterThan(parent) || nodeType != nodeRef && r.m.Index.Has(id) {
		r.fail()
		return ZeroID
	}

	switch nodeType {
	case nodeRef:
	case nodeCon:
		n := &ConNode{ID: id}
		r.m.Index.Set(id, n)
		if length == 1 {
			n.Value = r.id()
		} else {
			n.Value = r.cbor(0)
		}
	case nodeVal:
		n := &ValNode{ID: id}
		r.m.Index.Set(id, n)
		n.Value = r.node(id, depth+1)
	case nodeObj:
		n := NewObjNode(id)
		r.m.Index.Set(id, n)
		for range r.count(length, 3) {
			key := r.cborText()
			n.Map[key] = r.node(id, depth+1)
			if r.err != nil {
				break
			}
		}
	case nodeVec:
		n := NewVecNode(id)
		r.m.Index.Set(id, n)
		if length > 256 {
			r.fail()
		}
		for i := range r.count(length, 1) {
			if len(r.b) > 0 && r.b[0] == 0 {
				r.u8() // gap
				continue
			}
			n.Map[i] = r.node(id, depth+1)
			if r.err != nil {
				break
			}
		}
	case nodeStr:
		n := NewStrNode(id)
		r.m.Index.Set(id, n)
		n.Chunks = list(&r.binReader, r.count(length, 2), func() *RGAChunk[string] {
			c := &RGAChunk[string]{ID: r.id()}
			switch {
			case len(r.b) > 0 && r.b[0] == 0:
				r.u8()
				c.IsDeleted, c.Span = true, r.span(r.vu57())
			case len(r.b) > 0 && r.b[0]&0xE0 == cborBytes:
				_, _, size := r.cborHead()
				c.Data = string(r.bytes(r.count(size, 1)))
				if !isWTF8(c.Data) {
					r.fail()
				}
				c.Span = utf16Len(c.Data)
			default:
				c.Data = r.cborText()
				c.Span = utf16Len(c.Data)
			}
			r.checkChunk(c.ID, c.Span)
			return c
		})
		n.Chunks = inTextBlocks(n.Chunks)
	case nodeBin:
		n := NewBinNode(id)
		r.m.Index.Set(id, n)
		n.Chunks = list(&r.binReader, r.count(length, 2), func() *RGAChunk[[]byte] {
			c := &RGAChunk[[]byte]{ID: r.id()}
			deleted, span := r.b1vu56()
			c.IsDeleted, c.Span = deleted, r.span(span)
			if !deleted {
				c.Data = append([]byte{}, r.bytes(c.Span)...)
			}
			r.checkChunk(c.ID, c.Span)
			return c
		})
	case nodeArr:
		n := NewArrNode(id)
		r.m.Index.Set(id, n)
		n.Chunks = list(&r.binReader, r.count(length, 2), func() *RGAChunk[[]ID] {
			c := &RGAChunk[[]ID]{ID: r.id()}
			deleted, span := r.b1vu56()
			c.IsDeleted, c.Span = deleted, r.span(span)
			if !deleted {
				c.Data = list(&r.binReader, r.count(span, 2), func() ID { return r.node(id, depth+1) })
			}
			r.checkChunk(c.ID, c.Span)
			return c
		})
	}
	return id
}
