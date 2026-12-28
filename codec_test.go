package crdt

import (
	"math"
	"reflect"
	"slices"
	"testing"
)

func TestArrUpdate(t *testing.T) {
	d := NewDocument(0x10000)
	arrID, _, err := d.SetRootArr()
	if err != nil {
		t.Fatal(err)
	}

	con1, _, err := d.CreateCon(1)
	if err != nil {
		t.Fatal(err)
	}
	con2, _, err := d.CreateCon(2)
	if err != nil {
		t.Fatal(err)
	}
	con3, _, err := d.CreateCon(3)
	if err != nil {
		t.Fatal(err)
	}

	insertPatch, err := d.ArrInsert(arrID, arrID, []ID{con1, con2})
	if err != nil {
		t.Fatal(err)
	}
	secondElemID := insertPatch.ID.Tick(1)

	if _, err := d.ArrUpdate(arrID, secondElemID, con3); err != nil {
		t.Fatal(err)
	}

	view := d.View().([]interface{})
	if len(view) != 2 {
		t.Fatalf("expected 2 elements, got %d", len(view))
	}
	if view[0] != 1 || view[1] != 3 {
		t.Fatalf("expected [1, 3], got %v", view)
	}
}

func TestArrUpdateMissingRefNoop(t *testing.T) {
	d := NewDocument(0x10000)
	arrID, _, err := d.SetRootArr()
	if err != nil {
		t.Fatal(err)
	}

	con1, _, _ := d.CreateCon("a")
	con2, _, _ := d.CreateCon("b")
	_, err = d.ArrInsert(arrID, arrID, []ID{con1})
	if err != nil {
		t.Fatal(err)
	}

	before := d.View().([]interface{})
	if _, err := d.ArrUpdate(arrID, NewID(999, 999), con2); err != nil {
		t.Fatal(err)
	}
	after := d.View().([]interface{})

	if !reflect.DeepEqual(before, after) {
		t.Fatalf("expected no-op on missing ref, before=%v after=%v", before, after)
	}
}

func TestRgaInsertMissingRefNoop(t *testing.T) {
	d := NewDocument(0x10000)
	strID, _, err := d.SetRootStr()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := d.StrInsert(strID, strID, "abc"); err != nil {
		t.Fatal(err)
	}
	before := d.View()

	if _, err := d.StrInsert(strID, NewID(999, 999), "X"); err != nil {
		t.Fatal(err)
	}
	after := d.View()

	if before != after {
		t.Fatalf("expected no-op on missing ref, before=%v after=%v", before, after)
	}
}

func TestCompactCodecRoundTrip(t *testing.T) {
	original := sampleCodecPatch()

	compact, err := EncodePatchCompact(original)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodePatchCompact(compact)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(original, decoded) {
		t.Fatalf("compact roundtrip mismatch\noriginal=%#v\ndecoded=%#v", original, decoded)
	}

	buf, err := MarshalPatchCompact(original)
	if err != nil {
		t.Fatal(err)
	}
	decodedJSON, err := UnmarshalPatchCompact(buf)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original, decodedJSON) {
		t.Fatalf("compact json roundtrip mismatch\noriginal=%#v\ndecoded=%#v", original, decodedJSON)
	}
}

func TestBinaryCodecRoundTrip(t *testing.T) {
	original := sampleCodecPatch()

	encoded, err := EncodePatchBinary(original)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodePatchBinary(encoded)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(original, decoded) {
		t.Fatalf("binary roundtrip mismatch\noriginal=%#v\ndecoded=%#v", original, decoded)
	}
}

func TestVerboseCodecRoundTrip(t *testing.T) {
	doc := NewDocument(0x10000)
	objID, _, err := doc.SetRootObj()
	if err != nil {
		t.Fatal(err)
	}
	doc.ObjSet(objID, "name", "Alice")
	doc.ObjSet(objID, "age", 30.0)

	encoded, err := MarshalModelVerbose(doc.Model())
	if err != nil {
		t.Fatal(err)
	}

	decoded, err := UnmarshalModelVerbose(encoded, 0x20000)
	if err != nil {
		t.Fatalf("decode failed: %v\nencoded: %s", err, encoded)
	}

	origView := doc.View()
	decodedView := decoded.View()
	if !reflect.DeepEqual(origView, decodedView) {
		t.Errorf("view mismatch\noriginal=%#v\ndecoded=%#v", origView, decodedView)
	}
}

func TestVerboseCodecSharedNodeRoundTrip(t *testing.T) {
	doc := NewDocument(0x10000)
	objID, _, err := doc.SetRootObj()
	if err != nil {
		t.Fatal(err)
	}

	// Create a single con node and reference it from two obj keys
	conID, _, err := doc.CreateCon("shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = doc.ObjSetNode(objID, "a", conID); err != nil {
		t.Fatal(err)
	}
	if _, err = doc.ObjSetNode(objID, "b", conID); err != nil {
		t.Fatal(err)
	}

	encoded, err := MarshalModelVerbose(doc.Model())
	if err != nil {
		t.Fatal(err)
	}

	decoded, err := UnmarshalModelVerbose(encoded, 0x20000)
	if err != nil {
		t.Fatalf("shared-node decode failed: %v\nencoded: %s", err, encoded)
	}

	origView := doc.View()
	decodedView := decoded.View()
	if !reflect.DeepEqual(origView, decodedView) {
		t.Errorf("shared-node view mismatch\noriginal=%#v\ndecoded=%#v", origView, decodedView)
	}
}

func sampleCodecPatch() *Patch {
	start := NewID(5, 25)
	ops := []Operation{
		NewObjOp(),
		NewStrOp(),
		InsStrOp(NewID(5, 25), NewID(5, 25), "bar"),
		NewConOp(123.0),
		NewConOp(nil),
		NewConOp(Undefined{}),
		NewConOp([]byte{1, 2, 3, 4}),
		NewConOp(NewID(9, 9)),
		NewArrOp(),
		InsArrOp(NewID(5, 32), NewID(5, 32), []ID{NewID(5, 28), NewID(5, 29)}),
		UpdArrOp(NewID(5, 32), NewID(5, 33), NewID(5, 31)),
		InsObjOp(NewID(5, 25), []ObjEntry{{Key: "foo", Value: NewID(5, 26)}}),
		InsVecOp(NewID(5, 25), []VecEntry{{Index: 0, Value: NewID(5, 30)}}),
		InsBinOp(NewID(5, 32), NewID(5, 32), []byte{9, 8, 7}),
		DelOp(NewID(5, 26), []IDSpan{{ID: NewID(5, 27), Length: 1}, {ID: NewID(8, 10), Length: 2}}),
		NopOp(5),
	}
	patch := NewPatch(start, ops)
	patch.Meta = map[string]interface{}{"source": "test"}
	return patch
}

func TestJSONCodecsKeepLargeIntegers(t *testing.T) {
	values := []any{
		int64(1<<53 + 1), int64(-1<<53 - 1), int64(math.MinInt64), uint64(math.MaxUint64), // exact
		float64(1<<53 - 1), -5.0, 0.5, 1e20, 1e300, // as before, 1e20 without an exponent in JSON
	}
	value := append(slices.Clone(values), map[string]any{"nested": values})
	doc := NewDocument(MinSessionID)
	patch, err := doc.SetRoot(value)
	if err != nil {
		t.Fatal(err)
	}
	for name, roundTrip := range map[string]func() (*Patch, error){
		"compact": func() (*Patch, error) { return UnmarshalPatchCompact(mustBytes(MarshalPatchCompact(patch))) },
		"verbose": func() (*Patch, error) { return UnmarshalPatchVerbose(mustBytes(MarshalPatchVerbose(patch))) },
		"zlib":    func() (*Patch, error) { return DecodePatchBinary(mustBytes(EncodePatchBinary(patch))) },
	} {
		p, err := roundTrip()
		if err != nil || !reflect.DeepEqual(p.Ops[0].Value, any(value)) {
			t.Errorf("%s: got %v, %v", name, p, err)
		}
	}
	m, err := UnmarshalModelVerbose(mustBytes(MarshalModelVerbose(doc.Model())), MinSessionID)
	if err != nil || !reflect.DeepEqual(m.View(), any(value)) {
		t.Errorf("model: got %v, %v", m, err)
	}
	for _, invalid := range []string{`[[[65536,1]],[0,1e999]]`, `[[[65536,1]],[0,1]]]`, `[[[65536,1]],[0,1]] []`} {
		if _, err := UnmarshalPatchCompact([]byte(invalid)); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
}

func mustBytes(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}
