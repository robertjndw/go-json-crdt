package crdt

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"strings"
	"testing"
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
			float64(1 << 60), map[string]any{"b": []any{nil, true}, "a": map[string]any{}}, []any{}} {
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
			raw, err := SpecBinaryModelCodec{}.Encode(m)
			if errors.Is(err, ErrNotEncodable) {
				return // clock at the very limit
			}
			restored := must(SpecBinaryModelCodec{}.Decode(raw, MinSessionID))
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
