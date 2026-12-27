package crdt

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Examples from the specification, and bytes derived by hand from its diagrams.

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

func sameJSONText(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// "JSON CRDT Patch > Encoding > Examples"
func TestSpecPatchExample(t *testing.T) {
	b := NewPatchBuilder(&Clock{SessionID: 123, Seq: 456})
	str := b.Str()
	b.InsStr(str, str, "bar")
	obj := b.Obj()
	b.SetObj(obj, []ObjEntry{{Key: "foo", Value: str}})
	b.SetVal(ZeroID, obj)
	p := b.Flush()

	verbose := `{
	  "id": [123, 456],
	  "ops": [
	    { "op": "new_str" },
	    { "op": "ins_str", "obj": [123, 456], "after": [123, 456], "value": "bar" },
	    { "op": "new_obj" },
	    { "op": "ins_obj", "obj": [123, 460], "value": [ [ "foo", [123, 456] ] ] },
	    { "op": "ins_val", "obj": [0, 0], "value": [123, 460] }
	  ]
	}`
	compact := `[
	  [ [123, 456] ],
	  [4],
	  [12, 456, 456, "bar"],
	  [2],
	  [10, 460, [ ["foo", 456] ]],
	  [9, [0, 0], 460]
	]`
	// This package always writes complete IDs, see EncodePatchCompact.
	compactIDs := `[
	  [ [123, 456] ],
	  [4],
	  [12, [123, 456], [123, 456], "bar"],
	  [2],
	  [10, [123, 460], [ ["foo", [123, 456]] ]],
	  [9, [0, 0], [123, 460]]
	]`
	// The example in the specification reads
	//
	//	7b c8 03 f7 05 04 6c c8 07 c8 07 62 61 72 02 2a
	//	cc 07 63 66 6f 6f c8 07 09 00 00 cc 07
	//
	// which contradicts the description of the format in two ways. Headers have the
	// length first (6c = 011 01100) instead of last (63 = 01100 011), and the flag
	// of an ID is inverted (c8 instead of 48, 00 instead of 80).
	binary := unhex("7b c8 03 f7 05 20 63 48 07 48 07 62 61 72 10 51" +
		"4c 07 63 66 6f 6f 48 07 48 80 00 4c 07")

	for _, tc := range []struct {
		codec     PatchCodec
		spec, out string
	}{
		{VerboseJSONPatchCodec{}, verbose, verbose},
		{CompactJSONPatchCodec{}, compact, compactIDs},
		{SpecBinaryPatchCodec{}, string(binary), string(binary)},
	} {
		got, err := tc.codec.Encode(p)
		if err != nil || string(got) != tc.out && !sameJSONText(string(got), tc.out) {
			t.Errorf("%T: got %q %x, %v", tc.codec, got, got, err)
		}
		if decoded, err := tc.codec.Decode([]byte(tc.spec)); err != nil || !reflect.DeepEqual(decoded, p) {
			t.Errorf("%T: decoded %v, %v", tc.codec, decoded, err)
		}
	}
}

// "JSON CRDT Patch > Encoding > Binary Format", one operation at a time.
func TestSpecBinaryPatchOperations(t *testing.T) {
	own, other := func(seq uint64) ID { return NewID(5, seq) }, NewID(300, 2)
	eight := make([]ID, 8)
	for i := range eight {
		eight[i] = own(uint64(i))
	}
	for _, tc := range []struct {
		op   Operation
		want string
	}{
		{NewConOp(nil), "00 f6"},
		{NewConOp(Undefined{}), "00 f7"},
		{NewConOp(float64(10)), "00 0a"},
		{NewConOp(own(3)), "01 03"},
		{NewConOp(other), "01 82 ac02"},
		{NewValOp(), "08"},
		{NewObjOp(), "10"},
		{NewVecOp(), "18"},
		{NewStrOp(), "20"},
		{NewBinOp(), "28"},
		{NewArrOp(), "30"},
		{InsValOp(own(1), other), "48 01 82 ac02"},
		{InsObjOp(own(1), []ObjEntry{{"a", own(2)}, {"bc", other}}), "52 01 61 61 02 62 6263 82 ac02"},
		{InsVecOp(own(1), []VecEntry{{0, own(2)}, {255, own(3)}}), "5a 01 00 02 ff 03"},
		{InsStrOp(own(1), own(2), "ß"), "62 01 02 c39f"},
		{InsStrOp(own(1), own(2), "12345678"), "60 08 01 02 3132333435363738"},
		{InsStrOp(own(1), own(2), ""), "60 00 01 02"},
		{InsBinOp(own(1), own(2), []byte{7}), "69 01 02 07"},
		{InsArrOp(own(1), own(2), eight), "70 08 01 02 0001020304050607"},
		{UpdArrOp(own(1), own(2), own(3)), "78 01 02 03"}, // extension
		{DelOp(own(1), []IDSpan{{own(2), 3}, {other, 200}}), "82 01 02 03 82 ac02 c801"},
		{NopOp(1), "89"},
		{NopOp(2), "8a"},
		{NopOp(300), "88 ac02"},
		{InsValOp(own(0x3F), own(0x40)), "48 3f 40 01"},
	} {
		p := NewPatch(NewID(5, 1), []Operation{tc.op})
		want := append(unhex("05 01 f7 01"), unhex(tc.want)...)
		got, err := SpecBinaryPatchCodec{}.Encode(p)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: got %x, %v; want %x", opName(tc.op.Op), got, err, want)
		}
		if decoded, err := (SpecBinaryPatchCodec{}).Decode(want); err != nil || !reflect.DeepEqual(decoded, p) {
			t.Errorf("%s: decoded %+v, %v; want %+v", opName(tc.op.Op), decoded, err, p)
		}
	}

	p := NewPatch(NewID(5, 1), []Operation{NopOp(1)})
	p.Meta = map[string]any{"a": true}
	if got, err := (SpecBinaryPatchCodec{}).Encode(p); !bytes.Equal(got, unhex("05 01 a1 61 61 f5 01 89")) {
		t.Errorf("meta: got %x, %v", got, err)
	}
}

// The notations for spans in "Compact Format".
func TestSpecCompactTimespans(t *testing.T) {
	p, err := UnmarshalPatchCompact([]byte(`[[[123, 20]], [16, [123, 0], [[123, 1, 3], [7, 10, 1], [5, 2]]]]`))
	want := []IDSpan{{NewID(123, 1), 3}, {NewID(7, 10), 1}, {NewID(123, 5), 2}}
	if err != nil || !reflect.DeepEqual(p.Ops[0].Spans, want) {
		t.Errorf("got %v, %v", p, err)
	}
	out := `[[[123, 20]], [16, [123, 0], [[123, 1, 3], [7, 10, 1], [123, 5, 2]]]]`
	if got := must(MarshalPatchCompact(p)); !sameJSONText(string(got), out) {
		t.Errorf("wrote %s", got)
	}
}

func TestVarints(t *testing.T) {
	for _, tc := range []struct {
		v    uint64
		vu57 string
	}{
		{0, "00"}, {127, "7f"}, {128, "8001"}, {456, "c803"}, {1<<49 - 1, "ffffffffffff7f"},
		{1 << 49, "8080808080808001"}, {1<<57 - 1, "ffffffffffffffff"},
	} {
		w := &binWriter{}
		if w.vu57(tc.v); !bytes.Equal(w.b, unhex(tc.vu57)) {
			t.Errorf("%d: got %x", tc.v, w.b)
		}
		if r := (&binReader{b: w.b}); r.vu57() != tc.v || r.err != nil || len(r.b) > 0 {
			t.Errorf("%d: not read back", tc.v)
		}
	}
	for shift := range 56 {
		for _, v := range []uint64{1<<shift - 1, 1 << shift, 1<<56 - 1} {
			for _, flag := range []bool{false, true} {
				w := &binWriter{}
				w.b1vu56(flag, v)
				r := &binReader{b: w.b}
				if f, got := r.b1vu56(); f != flag || got != v || r.err != nil || len(r.b) > 0 || len(w.b) > 8 {
					t.Errorf("%v %d: %x read as %v %d", flag, v, w.b, f, got)
				}
			}
		}
	}
	w := &binWriter{}
	if w.vu57(1 << 57); w.err == nil {
		t.Error("vu57 overflow not detected")
	}
	w = &binWriter{}
	if w.b1vu56(false, 1<<56); w.err == nil {
		t.Error("b1vu56 overflow not detected")
	}
}

// RFC 8949, Appendix A.
func TestCBOR(t *testing.T) {
	for _, tc := range []struct {
		hex string
		v   any
	}{
		{"00", 0.0}, {"17", 23.0}, {"1818", 24.0}, {"1903e8", 1000.0}, {"1a000f4240", 1000000.0},
		{"1b000000e8d4a51000", 1000000000000.0}, {"1bffffffffffffffff", uint64(math.MaxUint64)},
		{"20", -1.0}, {"3863", -100.0}, {"3903e7", -1000.0},
		{"fb3ff199999999999a", 1.1}, {"fbc010666666666666", -4.1}, {"fb7e37e43c8800759c", 1.0e300},
		{"fb7ff0000000000000", math.Inf(1)},
		{"f4", false}, {"f5", true}, {"f6", nil}, {"f7", Undefined{}},
		{"40", []byte{}}, {"4401020304", []byte{1, 2, 3, 4}}, {"60", ""}, {"6449455446", "IETF"},
		{"62c3bc", "ü"}, {"64f0908591", "𐅑"}, {"80", []any{}}, {"8301820203820405", []any{1.0, []any{2.0, 3.0}, []any{4.0, 5.0}}},
		{"a0", map[string]any{}}, {"a26161016162820203", map[string]any{"a": 1.0, "b": []any{2.0, 3.0}}},
	} {
		if got, err := MarshalCBOR(tc.v); err != nil || !bytes.Equal(got, unhex(tc.hex)) {
			t.Errorf("%v: got %x, %v", tc.v, got, err)
		}
		if got, err := UnmarshalCBOR(unhex(tc.hex)); err != nil || !reflect.DeepEqual(got, tc.v) {
			t.Errorf("%s: got %v, %v", tc.hex, got, err)
		}
	}
	// Valid, but not what the encoder chooses.
	for hex, want := range map[string]float64{
		"f93c00": 1, "f93e00": 1.5, "f97bff": 65504, "f90001": 5.960464477539063e-8, "f9c400": -4,
		"f9fc00": math.Inf(-1), "fa47c35000": 100000, "f98000": math.Copysign(0, -1),
	} {
		if got, err := UnmarshalCBOR(unhex(hex)); err != nil || got != want {
			t.Errorf("%s: got %v, %v", hex, got, err)
		}
	}
	if v, err := UnmarshalCBOR(unhex("f97e00")); err != nil || !math.IsNaN(v.(float64)) {
		t.Errorf("NaN: got %v, %v", v, err)
	}
	for _, v := range []any{int64(math.MinInt64), int64(1<<53 + 1), int64(-1<<53 - 1), float64(1 << 60)} {
		if got, err := UnmarshalCBOR(must(MarshalCBOR(v))); err != nil || got != v {
			t.Errorf("%v: got %v, %v", v, got, err)
		}
	}
	for _, v := range []any{int(-5), int8(-5), int16(-5), int32(-5), float32(-5)} {
		if got := must(MarshalCBOR(v)); !bytes.Equal(got, []byte{0x24}) {
			t.Errorf("%T: got %x", v, got)
		}
	}
	for _, v := range []any{uint(5), uint8(5), uint16(5), uint32(5), uint64(5)} {
		if got := must(MarshalCBOR(v)); !bytes.Equal(got, []byte{5}) {
			t.Errorf("%T: got %x", v, got)
		}
	}
	if got := must(MarshalCBOR(math.Copysign(0, -1))); !bytes.Equal(got, unhex("fb8000000000000000")) {
		t.Errorf("negative zero: got %x", got)
	}
	for _, s := range []string{"", "18", "61", "61ff", "0000", "1c", "9f00ff", "c000", "a10000", "3bffffffffffffffff", "9bffffffffffffffff", "bb7fffffffffffffff", "f8ff"} {
		if v, err := UnmarshalCBOR(unhex(s)); err == nil {
			t.Errorf("%q: accepted as %v", s, v)
		}
	}
	for levels, valid := range map[int]bool{maxCBORNesting: true, maxCBORNesting + 1: false} {
		v, err := UnmarshalCBOR(append(bytes.Repeat([]byte{0x81}, levels), 0xf6))
		if (err == nil) != valid {
			t.Errorf("decoding %d levels: got %v", levels, err)
		}
		if _, err = MarshalCBOR([]any{v}); valid && err == nil {
			t.Errorf("encoded %d levels", levels+1)
		}
	}
	if _, err := MarshalCBOR(struct{}{}); err == nil {
		t.Error("struct accepted")
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// "Structural Encoding", one node at a time. The local clock is 100000.20 and the
// peer's is 100001.40, so that x(n) is n ticks before the former.
func TestSpecModelNodes(t *testing.T) {
	x := func(n uint64) ID { return NewID(100000, 20-n) }
	con := func(m *Model, id ID, v any) ID { m.Index.Set(id, &ConNode{ID: id, Value: v}); return id }
	for name, tc := range map[string]struct {
		build   func(m *Model) Node
		binary  string
		compact string
	}{
		"empty": {func(m *Model) Node { return nil }, "00 00 f7", `[0,[0,0],0,0]`},
		"con":   {func(m *Model) Node { return &ConNode{x(10), "a"} }, "1a 00 61 61", `[0,[-1,10],"a"]`},
		"con undefined": {func(m *Model) Node { return &ConNode{x(10), Undefined{}} }, "1a 00 f7",
			`[0,[-1,10],0,0]`},
		"con timestamp": {func(m *Model) Node { return &ConNode{x(10), NewID(100001, 5)} }, "1a 01 82 23",
			`[0,[-1,10],0,[-2,35]]`},
		"distant ID": {func(m *Model) Node { return &ConNode{NewID(100001, 1), nil} }, "82 27 00 f6",
			`[0,[-2,39],null]`},
		"val": {func(m *Model) Node { return &ValNode{x(10), con(m, x(9), 5.0)} }, "1a 20 19 00 05",
			`[1,[-1,10],[0,[-1,9],5]]`},
		"obj": {func(m *Model) Node {
			return &ObjNode{x(10), map[string]ID{"b": con(m, x(9), 5.0), "a": con(m, x(8), 6.0)}}
		}, "1a 42 6161 18 00 06 6162 19 00 05", `[2,[-1,10],{"a":[0,[-1,8],6],"b":[0,[-1,9],5]}]`},
		"vec": {func(m *Model) Node {
			return &VecNode{x(10), map[int]ID{0: con(m, x(9), 5.0), 2: con(m, x(8), 6.0)}}
		}, "1a 63 19 00 05 00 18 00 06", `[3,[-1,10],[[0,[-1,9],5],null,[0,[-1,8],6]]]`},
		"str": {func(m *Model) Node {
			return &StrNode{x(10), []*RGAChunk[string]{{ID: x(9), Span: 2, Data: "aä"}, {ID: x(7), Span: 3, IsDeleted: true}}}
		}, "1a 82 19 63 61c3a4 17 00 03", `[4,[-1,10],[[[-1,9],"aä"],[[-1,7],3]]]`},
		"bin": {func(m *Model) Node {
			return &BinNode{x(10), []*RGAChunk[[]byte]{{ID: x(9), Span: 2, Data: []byte{1, 2}}, {ID: x(7), Span: 3, IsDeleted: true}}}
		}, "1a a2 19 02 0102 17 83", `[5,[-1,10],[[[-1,9],"AQI="],[[-1,7],3]]]`},
		"arr": {func(m *Model) Node {
			return &ArrNode{x(10), []*RGAChunk[[]ID]{{ID: x(7), Span: 2, Data: []ID{con(m, x(9), 5.0), con(m, x(8), 6.0)}}, {ID: x(5), Span: 3, IsDeleted: true}}}
		}, "1a c2 17 02 19 00 05 18 00 06 15 83", `[6,[-1,10],[[[-1,7],[[0,[-1,9],5],[0,[-1,8],6]]],[[-1,5],3]]]`},
		"obj with 31 keys": {func(m *Model) Node {
			n := NewObjNode(x(19))
			shared := con(m, x(9), 5.0)
			for i := range 31 {
				n.Map[string(rune('A'+i))] = shared
			}
			return n
		}, "", ""},
	} {
		m := NewModel(100000)
		m.Clock.Seq = 20
		m.Peers[100001] = 40
		if n := tc.build(m); n != nil {
			m.Index.Set(n.NodeID(), n)
			m.Root.Value = n.NodeID()
		}
		if name == "obj with 31 keys" { // header with a separate length, extension for shared nodes
			tc.binary = "81 13 5f 1f 6141 19 00 05"
			for i := 1; i < 31; i++ {
				tc.binary += fmt.Sprintf("61%x 19 e0", 'A'+i)
			}
		}
		node := unhex(tc.binary)
		want := append([]byte{0, 0, 0, byte(len(node))}, node...)
		want = append(want, unhex("02 a08d06 14 a18d06 28")...)

		got, err := SpecBinaryModelCodec{}.Encode(m)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: got\n%x, %v; want\n%x", name, got, err, want)
		}
		if decoded, err := (SpecBinaryModelCodec{}).Decode(want, 100000); err != nil || dumpModel(decoded) != dumpModel(m) {
			t.Errorf("%s: decoded %v, %v", name, decoded, err)
		}
		if tc.compact == "" {
			continue
		}
		doc := "[[100000,20,100001,40]," + tc.compact + "]"
		if got, err := (SpecCompactModelCodec{}).Encode(m); err != nil || !sameJSONText(string(got), doc) {
			t.Errorf("%s: got\n%s, %v; want\n%s", name, got, err, doc)
		}
		if decoded, err := (SpecCompactModelCodec{}).Decode([]byte(doc), 100000); err != nil || dumpModel(decoded) != dumpModel(m) {
			t.Errorf("%s: decoded %v, %v", name, decoded, err)
		}
	}
}

// Reflection makes WebAssembly builds large and is poorly supported by TinyGo. Only
// the JSON codecs need it, which are not linked into programs that do not use them.
func TestCoreAvoidsReflection(t *testing.T) {
	jsonCodecs := []string{"codec.go", "model_codec.go", "model_codec_compact.go"}
	binaryCodecs := []string{"binary.go", "codec_binary.go", "model_codec_binary.go"}
	for _, pattern := range []string{"*.go", "observe/*.go", "sync/*.go", "presence/*.go", "wasm/*.go"} {
		for _, name := range must(filepath.Glob(pattern)) {
			if strings.HasSuffix(name, "_test.go") || slices.Contains(jsonCodecs, name) {
				continue
			}
			for _, spec := range must(parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)).Imports {
				path := strings.Trim(spec.Path.Value, "\"")
				// fmt uses reflection, too, but elsewhere it is fine for error messages.
				if path == "reflect" || path == "encoding/json" || path == "fmt" && slices.Contains(binaryCodecs, name) {
					t.Errorf("%s imports %s", name, path)
				}
			}
		}
	}
}
