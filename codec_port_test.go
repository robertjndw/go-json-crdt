package crdt

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"runtime"
	"strings"
	"testing"
	"time"
)

var patchCodecs = []PatchCodec{SpecBinaryPatchCodec{}, CompactJSONPatchCodec{}, VerboseJSONPatchCodec{}, ZlibCompactPatchCodec{}}
var modelCodecs = []ModelCodec{SpecBinaryModelCodec{}, SpecCompactModelCodec{}, VerboseJSONModelCodec{}}

// checkCodecs is also part of FuzzConvergence.
func checkCodecs(t *testing.T, m *Model, patches []*Patch, codecs []PatchCodec) {
	t.Helper()
	for _, p := range patches {
		want := must(SpecBinaryPatchCodec{}.Encode(p))
		for _, c := range codecs {
			decoded, err := c.Decode(must(c.Encode(p)))
			if err != nil {
				t.Fatalf("%T: %v", c, err)
			}
			// Bytes ignore the difference between int and float64.
			if got := must(SpecBinaryPatchCodec{}.Encode(decoded)); !bytes.Equal(got, want) {
				t.Fatalf("%T: got\n%v, want\n%v", c, decoded, p)
			}
			if got, want := string(must(MarshalPatchCompact(decoded))), string(must(MarshalPatchCompact(p))); got != want {
				t.Fatalf("%T: got\n%s, want\n%s", c, got, want)
			}
		}
	}
	peers := maps.Clone(m.Peers)
	if m.Clock.Seq > 1 {
		peers[m.Clock.SessionID] = m.Clock.Seq - 1
	}
	for _, c := range modelCodecs {
		raw, err := c.Encode(m)
		if err != nil {
			t.Fatalf("%T: %v", c, err)
		}
		if !bytes.Equal(raw, must(c.Encode(m))) {
			t.Fatalf("%T is not deterministic", c)
		}
		// Restored under another session, and under its own.
		for _, sessionID := range []uint64{MinSessionID + 99, m.Clock.SessionID} {
			restored, err := c.Decode(raw, sessionID)
			if err != nil {
				t.Fatalf("%T: %v", c, err)
			}
			if got, want := dumpModel(restored), dumpModel(m); got != want {
				t.Fatalf("%T changed the state\ngot  %s\nwant %s", c, got, want)
			}
			wantPeers := maps.Clone(peers)
			delete(wantPeers, sessionID)
			if restored.Clock.CurrentID() != NewID(sessionID, m.Clock.Seq) || !maps.Equal(restored.Peers, wantPeers) {
				t.Fatalf("%T: clock %v, peers %v; want %d, %v", c, restored.Clock, restored.Peers, m.Clock.Seq, wantPeers)
			}
		}
	}
}

func TestCodecsKeepSpecialContent(t *testing.T) {
	doc := NewDocument(MinSessionID)
	var patches []*Patch
	edit := func(fn func(tx *Tx) error) { patches = append(patches, must(doc.Transaction(fn))) }
	var str, val ID
	edit(func(tx *Tx) error {
		root := tx.Obj()
		tx.SetVal(ZeroID, root)
		for i, v := range []any{Undefined{}, nil, false, "", "ü😀", []byte{}, []byte{1, 255}, NewID(MinSessionID+5, 1<<52), 1.5, -3.0,
			-1e300, 1e20, int64(1<<60 + 1), map[string]any{"b": []any{nil, true}, "a": map[string]any{}}, []any{}} {
			tx.SetObj(root, []ObjEntry{{Key: fmt.Sprint(i), Value: tx.Con(v)}})
		}
		str, val = tx.Str(), tx.Val()
		bin := tx.Bin()
		tx.InsStr(str, str, "a😀b")
		tx.InsBin(bin, bin, []byte{1, 2, 3})
		tx.SetObj(root, []ObjEntry{{"str", str}, {"val", val}, {"again", str}, {"bin", bin}, {"empty", tx.Str()}, {"arr", tx.Arr()}, {"vec", tx.Vec()}, {"obj", tx.Obj()}, {"nobin", tx.Bin()}})
		return nil
	})
	edit(func(tx *Tx) error { // cuts the emoji in half
		tx.InsStr(str, doc.Model().Index.Get(str).(*StrNode).Chunks[0].ID.Tick(1), "|")
		tx.Obj()                                     // not linked yet
		tx.SetVal(val, NewID(MinSessionID+7, 1<<20)) // not received yet
		return nil
	})
	m := doc.Model()
	m.Peers[MinSessionID+5], m.Peers[MinSessionID+7] = 1<<52, 1<<20
	m.Clock.Seq = 1<<52 + 1
	checkCodecs(t, m, patches, patchCodecs)
}

func TestBinaryCodecErrors(t *testing.T) {
	enc := func(op Operation) error {
		_, err := SpecBinaryPatchCodec{}.Encode(NewPatch(NewID(MinSessionID, 1), []Operation{op}))
		return err
	}
	for name, err := range map[string]error{
		"struct":     enc(NewConOp(struct{}{})),
		"vec index":  enc(InsVecOp(ZeroID, []VecEntry{{Index: 256}})),
		"unknown op": enc(Operation{Op: 30}),
		"huge ID":    enc(InsValOp(NewID(1<<60, 1), ZeroID)),
	} {
		if !errors.Is(err, ErrNotEncodable) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if _, err := (SpecBinaryPatchCodec{}).Encode(nil); !errors.Is(err, ErrNilPatch) {
		t.Errorf("nil: got %v", err)
	}
	for _, c := range modelCodecs {
		if _, err := c.Decode(must(c.Encode(NewModel(MinSessionID))), 5); !errors.Is(err, ErrReservedSession) {
			t.Errorf("%T: got %v", c, err)
		}
	}

	// Every truncation of valid data is invalid.
	doc := NewDocument(MinSessionID)
	p := must(doc.SetRoot(map[string]any{"a": []any{1.0, "b"}, "c": []byte{1, 2}}))
	raw, model := must(SpecBinaryPatchCodec{}.Encode(p)), must(SpecBinaryModelCodec{}.Encode(doc.Model()))
	for i := range raw {
		if _, err := (SpecBinaryPatchCodec{}).Decode(raw[:i]); !errors.Is(err, ErrInvalidEncoding) {
			t.Errorf("patch cut at %d: got %v", i, err)
		}
	}
	for i := range model {
		if _, err := (SpecBinaryModelCodec{}).Decode(model[:i], MinSessionID); !errors.Is(err, ErrInvalidEncoding) {
			t.Errorf("model cut at %d: got %v", i, err)
		}
	}
	// A child that is older than its parent could close a cycle.
	cycle := unhex("00000004 12 20 13 e0 01 808004 14")
	if _, err := (SpecBinaryModelCodec{}).Decode(cycle, MinSessionID); !errors.Is(err, ErrInvalidEncoding) {
		t.Errorf("cycle: got %v", err)
	}
}

func TestBinaryModelLimits(t *testing.T) {
	// A model put together by hand, whose clock is behind its own nodes.
	m := NewModel(MinSessionID)
	m.Root.Value = NewID(MinSessionID, 9)
	m.Index.Set(m.Root.Value, &ConNode{ID: m.Root.Value})
	restored := must(SpecBinaryModelCodec{}.Decode(must(SpecBinaryModelCodec{}.Encode(m)), MinSessionID))
	if restored.Root.Value != m.Root.Value || restored.Clock.Seq != 10 {
		t.Errorf("got root %v, clock %v", restored.Root.Value, restored.Clock)
	}

	// 13: ID, 7f: vec with a separate length, then nothing but gaps.
	for size, valid := range map[int]bool{256: true, 257: false} {
		node := append([]byte{0x13, 0x7f, byte(size) | 0x80, byte(size >> 7)}, make([]byte, size)...)
		data := append([]byte{0, 0, byte(len(node) >> 8), byte(len(node))}, node...)
		data = append(data, unhex("01 808004 14")...)
		if _, err := (SpecBinaryModelCodec{}).Decode(data, MinSessionID); (err == nil) != valid {
			t.Errorf("vec with %d elements: got %v", size, err)
		}
	}
}

// Every level of nesting claims that the rest of the data belongs to it.
func TestDecodersBoundNestedClaims(t *testing.T) {
	const size = 1 << 16
	claims := func(prefix ...byte) []byte {
		var out []byte
		for len(out) < size {
			out = append(out, prefix...)
			left := uint64(max(size-len(out)-9, 0)) / 4
			out = append(out, byte(left>>24), byte(left>>16), byte(left>>8), byte(left))
		}
		return out
	}
	// Nested nodes in the first half; the second half is what they lay claim to.
	model := func(size int, header func(w *binWriter)) []byte {
		w := &binWriter{b: make([]byte, 4)}
		id := func(distance int) { w.b1vu56(true, 1); w.vu57(uint64(distance)) }
		const clock = 100_000
		for i := 1; i < maxNesting-10 && len(w.b) < size/2; i++ {
			id(clock - i)
			header(w)
		}
		for len(w.b) < size {
			w.u8(0x8f)
		}
		offset := len(w.b) - 4
		w.b[0], w.b[1], w.b[2], w.b[3] = byte(offset>>24), byte(offset>>16), byte(offset>>8), byte(offset)
		w.vu57(1)
		w.vu57(MinSessionID)
		w.vu57(clock)
		return w.b
	}
	inputs := map[string][]byte{
		"CBOR arrays": claims(cborArray | 26),
		"CBOR maps":   claims(0x61, 'a', cborMap|26)[2:],
		"objects": model(4*size, func(w *binWriter) {
			w.u8(nodeObj<<5 | 31)
			w.vu57(uint64(4*size-len(w.b)-8) / 3)
			w.cborText("")
		}),
		"lists": model(size, func(w *binWriter) {
			w.u8(nodeArr<<5 | 1)
			w.b1vu56(true, 1)
			w.vu57(1)
			w.b1vu56(false, uint64(size-len(w.b)-8)/2)
		}),
	}
	for name, data := range inputs {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		_, err1 := UnmarshalCBOR(data)
		_, err2 := SpecBinaryModelCodec{}.Decode(data, MinSessionID)
		_, err3 := SpecBinaryPatchCodec{}.Decode(append([]byte{5, 1}, data...)) // as metadata
		runtime.ReadMemStats(&after)
		if err1 == nil || err2 == nil || err3 == nil {
			t.Errorf("%s: accepted", name)
		}
		if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 100 {
			t.Errorf("%s: allocated %d MB for %d KB", name, mb, len(data)>>10)
		}
		if took := time.Since(start); took > time.Second {
			t.Errorf("%s: took %v", name, took)
		}
	}
}

// Otherwise the next edits would get IDs that exist already, and be ignored.
func TestDecodersRejectChunksAheadOfTheClock(t *testing.T) {
	for doc, valid := range map[string]bool{
		`[[65536,10],[4,[-1,5],[[[-1,1],"a"]]]]`:                              true,
		`[[65536,10],[4,[-1,5],[[[-1,1],"ab"]]]]`:                             false,
		`[[65536,10],[4,[-1,5],[[[-1,1],2]]]]`:                                false,
		`[[65536,10],[5,[-1,5],[[[-1,1],"AAA="]]]]`:                           false,
		`[[65536,10,65537,10],[5,[-1,5],[[[-2,0],"AA=="]]]]`:                  true,
		`[[65536,10,65537,10],[6,[-1,5],[[[-2,0],[[7,[-1,1]],[7,[-1,1]]]]]]]`: false,
		`[[65536,10,65537,10],[6,[-1,5],[[[-2,1],[[7,[-1,1]],[7,[-1,1]]]]]]]`: true,
		`[[0,48],[0,[0,0],0,0]]`:                                              false, // the system session does not write
		`[[65536,1e300],[0,[0,0],0,0]]`:                                       false,
		`[[65536,1e17],[0,[0,0],0,0]]`:                                        false,
	} {
		m, err := UnmarshalModelCompact([]byte(doc), MinSessionID+5)
		if (err == nil) != valid {
			t.Errorf("%s: got %v", doc, err)
		}
		if err == nil {
			must(SpecBinaryModelCodec{}.Decode(must(SpecBinaryModelCodec{}.Encode(m)), MinSessionID))
		}
	}
	for data, valid := range map[string]bool{
		"00000005 15 81 11 61 61 01 808004 0a":          true,
		"00000006 15 81 11 62 6161 01 808004 0a":        false,
		"00000005 15 81 11 00 02 01 808004 0a":          false,
		"00000006 15 a1 11 02 0000 01 808004 0a":        false,
		"00000004 15 a1 11 82 01 808004 0a":             false,
		"00000008 15 c1 11 02 12 e0 12 e0 01 808004 0a": false,
		"00000003 00 00 f7 01 808004 ffffffffffffffff":  false,
	} {
		if _, err := (SpecBinaryModelCodec{}).Decode(unhex(data), MinSessionID); (err == nil) != valid {
			t.Errorf("%s: got %v", data, err)
		}
	}
}

// The first clock is the next unused ID: a node there would be replaced by the
// next one that is created. The system session has no nodes but the root.
func TestDecodersRejectNodesAheadOfTheClock(t *testing.T) {
	// The next number of 65536 is 10, the latest one of 65537 is 7. IDs are pairs
	// of an index in this table and the distance to it, 1 and 3 in "13".
	for _, tc := range []struct {
		binary, compact string
		valid           bool
	}{
		{"11 00 f6", `[0,[-1,1],null]`, true},
		{"10 00 f6", `[0,[-1,0],null]`, false},
		{"20 00 f6", `[0,[-2,0],null]`, true},
		{"05 00 f6", `[0,[0,5],null]`, false},
		{"13 41 6161 11 00 f6", `[2,[-1,3],{"a":[0,[-1,1],null]}]`, true},
		{"13 41 6161 10 00 f6", `[2,[-1,3],{"a":[0,[-1,0],null]}]`, false},
		{"13 41 6161 10 e0", `[2,[-1,3],{"a":[7,[-1,0]]}]`, false}, // a reference
		{"13 41 6161 0f e0", `[2,[-1,3],{"a":[7,[0,15]]}]`, false},
		{"13 01 00 f6", ``, false},
		{"13 81 12 6161", `[4,[-1,3],[[[-1,2],"a"]]]`, true},
		{"13 81 00 6161", `[4,[-1,3],[[[0,0],"a"]]]`, false}, // chunks
		{"13 81 00 00 01", `[4,[-1,3],[[[0,0],1]]]`, false},
		{"13 81 05 6161", `[4,[-1,3],[[[0,5],"a"]]]`, false},
		{"13 01 05", `[0,[-1,3],0,[0,5]]`, true}, // a constant may be any timestamp
	} {
		root := unhex(tc.binary)
		data := append([]byte{0, 0, 0, byte(len(root))}, root...)
		data = append(data, unhex("02 808004 0a 818004 07")...)
		m, err := SpecBinaryModelCodec{}.Decode(data, MinSessionID)
		if (err == nil) != tc.valid {
			t.Errorf("%s: got %v", tc.binary, err)
		}
		if err == nil {
			for id := range m.Index.Nodes() {
				if !m.Clock.CurrentID().GreaterThan(id) {
					t.Errorf("%s: node %v is ahead of the clock %v", tc.binary, id, m.Clock)
				}
			}
			must(SpecBinaryModelCodec{}.Encode(m))
		}
		if tc.compact == "" {
			continue
		}
		if _, err := UnmarshalModelCompact([]byte("[[65536,10,65537,7],"+tc.compact+"]"), MinSessionID); (err == nil) != tc.valid {
			t.Errorf("%s: got %v", tc.compact, err)
		}
	}

	// A next number of 0 means that the session has not created anything, unless
	// there is another clock for it.
	for _, tc := range []struct {
		binary, compact string
		valid           bool
	}{
		{"00000003 10 00 f6 01 808004 00", `[[65536,0],[0,[-1,0],null]]`, false},
		{"00000005 10 81 10 6161 01 808004 00", `[[65536,0],[4,[-1,0],[[[-1,0],"a"]]]]`, false},
		{"00000003 20 00 f6 02 808004 00 818004 07", `[[65536,0,65537,7],[0,[-2,0],null]]`, true},
		{"00000003 20 00 f6 02 808004 00 808004 07", `[[65536,0,65536,7],[0,[-2,0],null]]`, true},
	} {
		if _, err := (SpecBinaryModelCodec{}).Decode(unhex(tc.binary), MinSessionID); (err == nil) != tc.valid {
			t.Errorf("%s: got %v", tc.binary, err)
		}
		if _, err := UnmarshalModelCompact([]byte(tc.compact), MinSessionID); (err == nil) != tc.valid {
			t.Errorf("%s: got %v", tc.compact, err)
		}
	}

	// Neither do the encoders write what the decoders refuse.
	system := NewID(SessionSystem, 5)
	for name, build := range map[string]func(m *Model){
		"node":  func(m *Model) { m.Root.Value = system; m.Index.Set(system, &ConNode{ID: system}) },
		"child": func(m *Model) { m.Root.Value = system },
		"chunk": func(m *Model) {
			n := NewStrNode(NewID(MinSessionID, 1))
			n.Chunks = []*RGAChunk[string]{{ID: ZeroID, Data: "a", Span: 1}}
			m.Root.Value = n.ID
			m.Index.Set(n.ID, n)
		},
	} {
		for _, c := range []ModelCodec{SpecBinaryModelCodec{}, SpecCompactModelCodec{}} {
			m := NewModel(MinSessionID)
			build(m)
			if data, err := c.Encode(m); !errors.Is(err, ErrNotEncodable) || data != nil {
				t.Errorf("%T: %s: got %x, %v", c, name, data, err)
			}
		}
	}
}

func TestEncodersReturnNothingOnError(t *testing.T) {
	for _, c := range modelCodecs {
		if data, err := c.Encode(nil); !errors.Is(err, ErrNilModel) || data != nil {
			t.Errorf("%T: got %q, %v", c, data, err)
		}
	}
	bad := NewDocument(MinSessionID)
	p := must(bad.SetRoot(struct{}{}))
	if data, err := (SpecBinaryModelCodec{}).Encode(bad.Model()); err == nil || data != nil {
		t.Errorf("model: got %x, %v", data, err)
	}
	if data, err := (SpecBinaryPatchCodec{}).Encode(p); err == nil || data != nil {
		t.Errorf("patch: got %x, %v", data, err)
	}
	if data, err := MarshalCBOR([]any{1, struct{}{}}); err == nil || data != nil {
		t.Errorf("CBOR: got %x, %v", data, err)
	}
	if v, err := UnmarshalCBOR([]byte{1, 2}); err == nil || v != nil {
		t.Errorf("CBOR: got %v, %v", v, err)
	}
}

// A length is only a claim until the items are there.
func TestDecodersStopAtTheFirstError(t *testing.T) {
	const n = 1 << 20
	length := func() []byte { w := &binWriter{}; w.vu57(n); return w.b }()
	junk := bytes.Repeat([]byte{0xff}, 3*n)
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	op := func(opcode OpType, ids int) []byte {
		return join([]byte{1, 1, cborUndefined, 1, byte(opcode) << 3}, length, make([]byte, ids), junk)
	}
	model := func(node byte) []byte {
		root := join([]byte{0x13, node<<5 | 31}, length, junk)
		return join([]byte{byte(len(root) >> 24), byte(len(root) >> 16), byte(len(root) >> 8), byte(len(root))}, root, unhex("01 808004 14"))
	}
	for name, data := range map[string][]byte{
		"ops":      join([]byte{1, 1, cborUndefined}, length, junk),
		"ins_obj":  op(OpInsObj, 1),
		"del":      op(OpDel, 1),
		"obj":      model(nodeObj),
		"str":      model(nodeStr),
		"bin":      model(nodeBin),
		"arr":      model(nodeArr),
		"clocks":   join(make([]byte, 4), length, junk),
		"detached": join(unhex("00000003 00 00 f7 01 808004 14"), length, junk),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err1 := SpecBinaryPatchCodec{}.Decode(data)
		_, err2 := SpecBinaryModelCodec{}.Decode(data, MinSessionID)
		runtime.ReadMemStats(&after)
		if err1 == nil || err2 == nil {
			t.Errorf("%s: accepted", name)
		}
		if kb := (after.TotalAlloc - before.TotalAlloc) >> 10; kb > 100 {
			t.Errorf("%s: allocated %d KB", name, kb)
		}
	}
}

// Arbitrary input must neither crash nor allocate without bounds, and whatever is
// accepted must survive another round trip.
func FuzzDecodeBinary(f *testing.F) {
	doc := NewDocument(MinSessionID)
	p := must(doc.SetRoot(map[string]any{"a": []any{1, "b"}, "c": []byte{1, 2}}))
	id, _, _ := doc.CreateStr()
	must(doc.StrInsertAt(id, 0, "hello"))
	must(doc.StrDeleteRange(id, 1, 2))
	f.Add(must(SpecBinaryPatchCodec{}.Encode(p)))
	f.Add(must(SpecBinaryModelCodec{}.Encode(doc.Model())))
	f.Fuzz(func(t *testing.T, data []byte) {
		if p, err := (SpecBinaryPatchCodec{}).Decode(data); err == nil {
			raw := must(SpecBinaryPatchCodec{}.Encode(p))
			if again := must(SpecBinaryPatchCodec{}.Encode(must(SpecBinaryPatchCodec{}.Decode(raw)))); !bytes.Equal(raw, again) {
				t.Fatalf("patch: %x became %x", raw, again)
			}
			if err := NewModel(MinSessionID).Apply(p); err != nil {
				t.Fatal(err)
			}
		}
		if m, err := (SpecBinaryModelCodec{}).Decode(data, MinSessionID); err == nil {
			raw := must(SpecBinaryModelCodec{}.Encode(m))
			restored := must(SpecBinaryModelCodec{}.Decode(raw, MinSessionID))
			for id := range m.Index.Nodes() {
				if !m.Clock.CurrentID().GreaterThan(id) {
					t.Fatalf("node %v is ahead of the clock %v", id, m.Clock)
				}
			}
			if got, want := dumpModel(restored), dumpModel(m); got != want {
				t.Fatalf("model: got\n%s, want\n%s", got, want)
			}
		}
	})
}

// document with about 50 KB of text in 200 fields, written by two people.
func largeModel() *Model {
	rng := rand.New(rand.NewSource(1))
	doc := NewDocument(MinSessionID)
	fields := map[string]any{}
	for i := range 200 {
		fields[fmt.Sprintf("field%d", i)] = map[string]any{"text": strings.Repeat("lorem ipsum dolor sit amet ", 9), "done": i%2 == 0, "order": i}
	}
	var root ID
	must(doc.Transaction(func(tx *Tx) error {
		root = tx.JSONWithOptions(fields, JSONOptions{Kind: func(path []any, _ any) NodeKind {
			if path != nil && path[len(path)-1] == "text" {
				return KindStr
			}
			return KindDefault
		}})
		tx.SetVal(ZeroID, root)
		return nil
	}))
	other := doc.Fork(MinSessionID + 1)
	for range 2000 {
		m := other.Model()
		field := m.Index.Get(m.Index.Get(root).(*ObjNode).Map[fmt.Sprintf("field%d", rng.Intn(200))]).(*ObjNode)
		must(other.StrReplaceRange(field.Map["text"], rng.Intn(200), 3, "edit"))
	}
	return other.Model()
}

func BenchmarkPatchCodecs(b *testing.B) {
	p := NewPatch(NewID(1<<52, 5000), []Operation{InsStrOp(NewID(1<<51, 17), NewID(1<<52, 4999), "a")})
	for _, c := range patchCodecs {
		raw := must(c.Encode(p))
		b.Run(fmt.Sprintf("Encode/%T", c), func(b *testing.B) {
			for range b.N {
				must(c.Encode(p))
			}
			b.ReportMetric(float64(len(raw)), "bytes")
		})
		b.Run(fmt.Sprintf("Decode/%T", c), func(b *testing.B) {
			for range b.N {
				must(c.Decode(raw))
			}
		})
	}
}

func BenchmarkModelCodecs(b *testing.B) {
	m := largeModel()
	for _, c := range modelCodecs {
		raw := must(c.Encode(m))
		b.Run(fmt.Sprintf("Encode/%T", c), func(b *testing.B) {
			for range b.N {
				must(c.Encode(m))
			}
			b.ReportMetric(float64(len(raw)), "bytes")
		})
		b.Run(fmt.Sprintf("Decode/%T", c), func(b *testing.B) {
			for range b.N {
				must(c.Decode(raw, MinSessionID))
			}
		})
	}
}

func TestModelCodecsLimitNesting(t *testing.T) {
	nested := func(levels int) (v any) {
		for range levels {
			v = []any{v}
		}
		return v
	}
	doc := NewDocument(MinSessionID)
	must(doc.SetRoot(nested(maxCBORNesting)))
	for _, c := range modelCodecs {
		must(c.Decode(must(c.Encode(doc.Model())), MinSessionID))
	}
	must(doc.SetRoot(nested(maxCBORNesting + 1)))
	for _, c := range modelCodecs {
		if data, err := c.Encode(doc.Model()); !errors.Is(err, ErrNotEncodable) || data != nil {
			t.Errorf("%T: got %v", c, err)
		}
	}
	deep := strings.Repeat("[", maxCBORNesting+1) + strings.Repeat("]", maxCBORNesting+1)
	for c, data := range map[ModelCodec]string{
		SpecCompactModelCodec{}: "[[65536,10],[0,[-1,1],[" + deep + "]]]",
		VerboseJSONModelCodec{}: `{"time":[[65536,10]],"root":{"type":"val","id":[0,0],"value":{"type":"con","id":[65536,1],"value":[` + deep + `]}}}`,
	} {
		if m, err := c.Decode([]byte(data), MinSessionID); !errors.Is(err, ErrInvalidEncoding) || m != nil {
			t.Errorf("%T: got %v", c, err)
		}
	}
}

func TestModelCodecsRefuseHugeIDs(t *testing.T) {
	for _, id := range []ID{NewID(1<<53, 1), NewID(MinSessionID+1, 1<<53)} {
		doc := NewDocument(MinSessionID)
		must(doc.SetRoot(id))
		for _, c := range []ModelCodec{SpecBinaryModelCodec{}, SpecCompactModelCodec{}} {
			if data, err := c.Encode(doc.Model()); !errors.Is(err, ErrNotEncodable) || data != nil {
				t.Errorf("%T: %v: got %v", c, id, err)
			}
		}
	}
}

func TestModelCodecsCutTextIntoBlocks(t *testing.T) {
	doc := NewDocument(MinSessionID)
	str, _, _ := doc.SetRootStr()
	must(doc.StrInsertAt(str, 0, strings.Repeat("ä😀", 5000)))
	node := doc.Model().Index.Get(str).(*StrNode)
	want := dumpModel(doc.Model())
	node.Chunks = []*RGAChunk[string]{{ID: node.Chunks[0].ID, Data: node.View(nil).(string), Span: 15000}} // of another implementation
	for _, c := range modelCodecs {
		if got := dumpModel(must(c.Decode(must(c.Encode(doc.Model())), MinSessionID))); got != want {
			t.Errorf("%T: text is not in blocks", c)
		}
	}
}
