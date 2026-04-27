package crdt

import (
	"errors"
	"testing"
)

// ============================================================
// Clock and ID Tests
// ============================================================

func TestIDCompare(t *testing.T) {
	a := NewID(1, 5)
	b := NewID(2, 3)
	c := NewID(1, 5)

	if a.Compare(b) != 1 { // a.Seq=5 > b.Seq=3
		t.Error("expected a > b by seq")
	}
	if b.Compare(a) != -1 {
		t.Error("expected b < a by seq")
	}
	if a.Compare(c) != 0 {
		t.Error("expected a == c")
	}

	// Same seq, different session
	x := NewID(1, 5)
	y := NewID(2, 5)
	if x.Compare(y) != -1 {
		t.Error("expected x < y by session ID")
	}
}

func TestIDHelpers(t *testing.T) {
	a := NewID(1, 5)
	b := NewID(2, 3)
	if !a.GreaterThan(b) {
		t.Error("expected a > b")
	}
	if !b.LessThan(a) {
		t.Error("expected b < a")
	}
	if !a.Equal(NewID(1, 5)) {
		t.Error("expected equal")
	}
	if !ZeroID.IsZero() {
		t.Error("expected ZeroID.IsZero()")
	}
	if a.IsZero() {
		t.Error("expected a not zero")
	}
	ticked := a.Tick(3)
	if ticked.Seq != 8 || ticked.SessionID != 1 {
		t.Errorf("expected 1.8, got %s", ticked.String())
	}
	if a.String() != "1.5" {
		t.Errorf("expected '1.5', got %s", a.String())
	}
}

func TestClockNext(t *testing.T) {
	c := NewClock(0x10000)
	id1 := c.Next()
	id2 := c.Next()
	if id1.SessionID != 0x10000 || id1.Seq != 1 {
		t.Errorf("expected 65536.1, got %s", id1.String())
	}
	if id2.SessionID != 0x10000 || id2.Seq != 2 {
		t.Errorf("expected 65536.2, got %s", id2.String())
	}
}

func TestClockAdvance(t *testing.T) {
	c := NewClock(0x10000)
	id := c.Advance(5)
	if id.Seq != 1 {
		t.Errorf("expected seq 1, got %d", id.Seq)
	}
	if c.Seq != 6 {
		t.Errorf("expected clock seq 6, got %d", c.Seq)
	}
}

func TestClockObserve(t *testing.T) {
	c := NewClock(0x10000)
	c.Observe(NewID(200, 10))
	if c.Seq != 11 {
		t.Errorf("expected seq 11, got %d", c.Seq)
	}
	// Observing a lower value should not change clock
	c.Observe(NewID(200, 5))
	if c.Seq != 11 {
		t.Errorf("expected seq still 11, got %d", c.Seq)
	}
}

// ============================================================
// Model Basics
// ============================================================

func TestNewModelIsUndefined(t *testing.T) {
	m := NewModel(0x10000)
	v := m.View()
	if !IsUndefined(v) {
		t.Errorf("expected Undefined{}, got %v (%T)", v, v)
	}
}

func TestSetRootConstant(t *testing.T) {
	m := NewModel(0x10000)
	patch := NewPatchFromClock(m.Clock, []Operation{
		NewConOp(42.0),
		InsValOp(ZeroID, m.Clock.CurrentID()),
	})
	if err := m.Apply(patch); err != nil {
		t.Fatal(err)
	}
	v := m.View()
	if v != 42.0 {
		t.Errorf("expected 42, got %v", v)
	}
}

func TestSetRootString(t *testing.T) {
	m := NewModel(0x10000)
	patch := NewPatchFromClock(m.Clock, []Operation{
		NewConOp("hello"),
		InsValOp(ZeroID, m.Clock.CurrentID()),
	})
	if err := m.Apply(patch); err != nil {
		t.Fatal(err)
	}
	if m.View() != "hello" {
		t.Errorf("expected 'hello', got %v", m.View())
	}
}

func TestSetRootBool(t *testing.T) {
	m := NewModel(0x10000)
	patch := NewPatchFromClock(m.Clock, []Operation{
		NewConOp(true),
		InsValOp(ZeroID, m.Clock.CurrentID()),
	})
	if err := m.Apply(patch); err != nil {
		t.Fatal(err)
	}
	if m.View() != true {
		t.Errorf("expected true, got %v", m.View())
	}
}

func TestRootOverwrite(t *testing.T) {
	m := NewModel(0x10000)

	// Set root to 1
	p1 := NewPatchFromClock(m.Clock, []Operation{
		NewConOp(1),
		InsValOp(ZeroID, m.Clock.CurrentID()),
	})
	if err := m.Apply(p1); err != nil {
		t.Fatal(err)
	}
	if m.View() != 1 {
		t.Errorf("expected 1, got %v", m.View())
	}

	// Set root to 2 (should win because higher ID)
	p2 := NewPatchFromClock(m.Clock, []Operation{
		NewConOp(2),
		InsValOp(ZeroID, m.Clock.CurrentID()),
	})
	if err := m.Apply(p2); err != nil {
		t.Fatal(err)
	}
	if m.View() != 2 {
		t.Errorf("expected 2, got %v", m.View())
	}
}

// ============================================================
// Object Operations
// ============================================================

func TestObjSetAndGet(t *testing.T) {
	m := NewModel(0x10000)

	// Create obj + set as root
	p1 := NewPatchFromClock(m.Clock, []Operation{
		NewObjOp(),
	})
	objID := p1.ID
	if err := m.Apply(p1); err != nil {
		t.Fatal(err)
	}
	p2 := NewPatchFromClock(m.Clock, []Operation{
		InsValOp(ZeroID, objID),
	})
	if err := m.Apply(p2); err != nil {
		t.Fatal(err)
	}

	// Set key "name" = "Alice"
	p3 := NewPatchFromClock(m.Clock, []Operation{
		NewConOp("Alice"),
	})
	conID := p3.ID
	if err := m.Apply(p3); err != nil {
		t.Fatal(err)
	}
	p4 := NewPatchFromClock(m.Clock, []Operation{
		InsObjOp(objID, []ObjEntry{{Key: "name", Value: conID}}),
	})
	if err := m.Apply(p4); err != nil {
		t.Fatal(err)
	}

	view := m.View()
	obj, ok := view.(map[string]interface{})
	if !ok {
		t.Fatalf("expected map, got %T", view)
	}
	if obj["name"] != "Alice" {
		t.Errorf("expected 'Alice', got %v", obj["name"])
	}
}

func TestObjUpdate(t *testing.T) {
	d := NewDocument(0x10000)
	objID, _, err := d.SetRootObj()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := d.ObjSet(objID, "x", 10); err != nil {
		t.Fatal(err)
	}

	view := d.View().(map[string]interface{})
	if view["x"] != 10 {
		t.Errorf("expected 10, got %v", view["x"])
	}

	// Update key
	if _, err := d.ObjSet(objID, "x", 20); err != nil {
		t.Fatal(err)
	}
	view = d.View().(map[string]interface{})
	if view["x"] != 20 {
		t.Errorf("expected 20, got %v", view["x"])
	}
}

func TestObjDelete(t *testing.T) {
	d := NewDocument(0x10000)
	objID, _, err := d.SetRootObj()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := d.ObjSet(objID, "key", "value"); err != nil {
		t.Fatal(err)
	}

	view := d.View().(map[string]interface{})
	if view["key"] != "value" {
		t.Errorf("expected 'value', got %v", view["key"])
	}

	if _, err := d.ObjDelete(objID, "key"); err != nil {
		t.Fatal(err)
	}

	view = d.View().(map[string]interface{})
	if _, exists := view["key"]; exists {
		t.Error("expected key to be deleted")
	}
}

func TestObjNested(t *testing.T) {
	d := NewDocument(0x10000)
	rootObj, _, err := d.SetRootObj()
	if err != nil {
		t.Fatal(err)
	}

	// Create a nested object
	childObj, _, err := d.CreateObj()
	if err != nil {
		t.Fatal(err)
	}

	// Set child as key in root
	if _, err := d.ObjSetNode(rootObj, "child", childObj); err != nil {
		t.Fatal(err)
	}

	// Set key in child
	if _, err := d.ObjSet(childObj, "nested", "value"); err != nil {
		t.Fatal(err)
	}

	view := d.View().(map[string]interface{})
	child := view["child"].(map[string]interface{})
	if child["nested"] != "value" {
		t.Errorf("expected 'value', got %v", child["nested"])
	}
}

// ============================================================
// String (RGA) Operations
// ============================================================

func TestStrInsert(t *testing.T) {
	d := NewDocument(0x10000)
	strID, _, err := d.SetRootStr()
	if err != nil {
		t.Fatal(err)
	}

	// Insert "hello" at the beginning (ref = strNode ID)
	if _, err := d.StrInsert(strID, strID, "hello"); err != nil {
		t.Fatal(err)
	}

	v := d.View()
	if v != "hello" {
		t.Errorf("expected 'hello', got %v", v)
	}
}

func TestStrAppend(t *testing.T) {
	d := NewDocument(0x10000)
	strID, _, err := d.SetRootStr()
	if err != nil {
		t.Fatal(err)
	}

	// Insert "hello" at beginning
	p1, err := d.StrInsert(strID, strID, "hello")
	if err != nil {
		t.Fatal(err)
	}

	// Insert " world" after the last char of "hello"
	// The last char of "hello" has ID = p1.ID + 4 (5 chars: h=0,e=1,l=2,l=3,o=4)
	lastCharID := p1.ID.Tick(4)
	if _, err := d.StrInsert(strID, lastCharID, " world"); err != nil {
		t.Fatal(err)
	}

	v := d.View()
	if v != "hello world" {
		t.Errorf("expected 'hello world', got %v", v)
	}
}

func TestStrDelete(t *testing.T) {
	d := NewDocument(0x10000)
	strID, _, err := d.SetRootStr()
	if err != nil {
		t.Fatal(err)
	}

	p1, err := d.StrInsert(strID, strID, "hello world")
	if err != nil {
		t.Fatal(err)
	}

	// Delete "world" (positions 6-10, which are p1.ID + 6 through +10)
	worldStart := p1.ID.Tick(6)
	if _, err := d.StrDelete(strID, []IDSpan{{ID: worldStart, Length: 5}}); err != nil {
		t.Fatal(err)
	}

	v := d.View()
	if v != "hello " {
		t.Errorf("expected 'hello ', got %v", v)
	}
}

func TestStrDeleteMiddle(t *testing.T) {
	d := NewDocument(0x10000)
	strID, _, err := d.SetRootStr()
	if err != nil {
		t.Fatal(err)
	}

	p1, err := d.StrInsert(strID, strID, "abcdef")
	if err != nil {
		t.Fatal(err)
	}

	// Delete "cd" (positions 2-3)
	delStart := p1.ID.Tick(2)
	if _, err := d.StrDelete(strID, []IDSpan{{ID: delStart, Length: 2}}); err != nil {
		t.Fatal(err)
	}

	v := d.View()
	if v != "abef" {
		t.Errorf("expected 'abef', got %v", v)
	}
}

// ============================================================
// Array Operations
// ============================================================

func TestArrInsert(t *testing.T) {
	d := NewDocument(0x10000)
	arrID, _, err := d.SetRootArr()
	if err != nil {
		t.Fatal(err)
	}

	// Create elements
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

	// Insert at beginning
	if _, err := d.ArrInsert(arrID, arrID, []ID{con1, con2, con3}); err != nil {
		t.Fatal(err)
	}

	view := d.View().([]interface{})
	if len(view) != 3 {
		t.Fatalf("expected 3 elements, got %d", len(view))
	}
	if view[0] != 1 || view[1] != 2 || view[2] != 3 {
		t.Errorf("expected [1,2,3], got %v", view)
	}
}

func TestArrDelete(t *testing.T) {
	d := NewDocument(0x10000)
	arrID, _, err := d.SetRootArr()
	if err != nil {
		t.Fatal(err)
	}

	con1, _, _ := d.CreateCon("a")
	con2, _, _ := d.CreateCon("b")
	con3, _, _ := d.CreateCon("c")

	p, err := d.ArrInsert(arrID, arrID, []ID{con1, con2, con3})
	if err != nil {
		t.Fatal(err)
	}

	// Delete middle element "b" - its position in the RGA chunk is at p.ID + 1
	midID := p.ID.Tick(1)
	if _, err := d.ArrDelete(arrID, []IDSpan{{ID: midID, Length: 1}}); err != nil {
		t.Fatal(err)
	}

	view := d.View().([]interface{})
	if len(view) != 2 {
		t.Fatalf("expected 2 elements, got %d", len(view))
	}
	if view[0] != "a" || view[1] != "c" {
		t.Errorf("expected [a, c], got %v", view)
	}
}

// ============================================================
// Vec Operations
// ============================================================

func TestVecBasic(t *testing.T) {
	m := NewModel(0x10000)

	// Create vec + set as root
	p1 := NewPatchFromClock(m.Clock, []Operation{
		NewVecOp(),
	})
	vecID := p1.ID
	if err := m.Apply(p1); err != nil {
		t.Fatal(err)
	}
	p2 := NewPatchFromClock(m.Clock, []Operation{
		InsValOp(ZeroID, vecID),
	})
	if err := m.Apply(p2); err != nil {
		t.Fatal(err)
	}

	// Set index 0 and 2
	p3 := NewPatchFromClock(m.Clock, []Operation{
		NewConOp("x"),
	})
	con1 := p3.ID
	if err := m.Apply(p3); err != nil {
		t.Fatal(err)
	}

	p4 := NewPatchFromClock(m.Clock, []Operation{
		NewConOp("z"),
	})
	con2 := p4.ID
	if err := m.Apply(p4); err != nil {
		t.Fatal(err)
	}

	p5 := NewPatchFromClock(m.Clock, []Operation{
		InsVecOp(vecID, []VecEntry{
			{Index: 0, Value: con1},
			{Index: 2, Value: con2},
		}),
	})
	if err := m.Apply(p5); err != nil {
		t.Fatal(err)
	}

	view := m.View().([]interface{})
	if len(view) != 3 {
		t.Fatalf("expected vec with 3 elements, got %d", len(view))
	}
	if view[0] != "x" {
		t.Errorf("expected 'x' at index 0, got %v", view[0])
	}
	if view[1] != nil {
		t.Errorf("expected nil at index 1, got %v", view[1])
	}
	if view[2] != "z" {
		t.Errorf("expected 'z' at index 2, got %v", view[2])
	}
}

// ============================================================
// LWW Semantics
// ============================================================

func TestLWWHigherWins(t *testing.T) {
	m := NewModel(0x10000)

	// Create two con nodes
	p1 := NewPatchFromClock(m.Clock, []Operation{
		NewConOp("first"),
		NewConOp("second"),
	})
	firstID := p1.ID
	secondID := p1.ID.Tick(1)
	if err := m.Apply(p1); err != nil {
		t.Fatal(err)
	}

	// Apply ins_val with first ID
	p2 := NewPatchFromClock(m.Clock, []Operation{
		InsValOp(ZeroID, firstID),
	})
	if err := m.Apply(p2); err != nil {
		t.Fatal(err)
	}
	if m.View() != "first" {
		t.Errorf("expected 'first', got %v", m.View())
	}

	// Apply ins_val with second ID (higher, should win)
	p3 := NewPatchFromClock(m.Clock, []Operation{
		InsValOp(ZeroID, secondID),
	})
	if err := m.Apply(p3); err != nil {
		t.Fatal(err)
	}
	if m.View() != "second" {
		t.Errorf("expected 'second', got %v", m.View())
	}

	// Re-apply with first ID (lower, should NOT win)
	p4 := NewPatchFromClock(m.Clock, []Operation{
		InsValOp(ZeroID, firstID),
	})
	if err := m.Apply(p4); err != nil {
		t.Fatal(err)
	}
	if m.View() != "second" {
		t.Errorf("expected 'second' to remain, got %v", m.View())
	}
}

// ============================================================
// Idempotency
// ============================================================

func TestApplyIdempotent(t *testing.T) {
	d := NewDocument(0x10000)
	p, err := d.SetRoot(42)
	if err != nil {
		t.Fatal(err)
	}

	// Apply same patch again
	if err := d.ApplyPatch(p); err != nil {
		t.Fatal(err)
	}

	if d.View() != 42 {
		t.Errorf("expected 42 after idempotent apply, got %v", d.View())
	}
}

func TestNewNodeIdempotent(t *testing.T) {
	m := NewModel(0x10000)
	p := NewPatchFromClock(m.Clock, []Operation{NewObjOp()})
	if err := m.Apply(p); err != nil {
		t.Fatal(err)
	}
	if m.Index.Len() != 1 {
		t.Fatalf("expected 1 node, got %d", m.Index.Len())
	}

	// Apply again - should not create duplicate
	if err := m.Apply(p); err != nil {
		t.Fatal(err)
	}
	if m.Index.Len() != 1 {
		t.Errorf("expected still 1 node after idempotent apply, got %d", m.Index.Len())
	}
}

// ============================================================
// Patch
// ============================================================

func TestPatchIDAssignment(t *testing.T) {
	p := NewPatch(NewID(1, 10), []Operation{
		NewConOp("a"),                  // span 1 -> ID 1.10
		InsStrOp(ZeroID, ZeroID, "hi"), // span 2 -> ID 1.11
		NewConOp("b"),                  // span 1 -> ID 1.13
	})
	if p.Ops[0].ID.Seq != 10 {
		t.Errorf("op0 expected seq 10, got %d", p.Ops[0].ID.Seq)
	}
	if p.Ops[1].ID.Seq != 11 {
		t.Errorf("op1 expected seq 11, got %d", p.Ops[1].ID.Seq)
	}
	if p.Ops[2].ID.Seq != 13 {
		t.Errorf("op2 expected seq 13, got %d", p.Ops[2].ID.Seq)
	}
}

func TestPatchTotalSpan(t *testing.T) {
	p := NewPatch(NewID(1, 1), []Operation{
		NewConOp("a"),                     // 1
		InsStrOp(ZeroID, ZeroID, "hello"), // 5
		NopOp(3),                          // 3
	})
	if p.TotalSpan() != 9 {
		t.Errorf("expected total span 9, got %d", p.TotalSpan())
	}
}

func TestPatchEndID(t *testing.T) {
	p := NewPatch(NewID(1, 1), []Operation{
		NewConOp("a"),                     // span 1, ID 1.1
		InsStrOp(ZeroID, ZeroID, "hello"), // span 5, ID 1.2
	})
	end := p.EndID()
	if end.Seq != 7 {
		t.Errorf("expected end seq 7, got %d", end.Seq)
	}
}

// ============================================================
// Document High-Level API
// ============================================================

func TestDocumentWithStringField(t *testing.T) {
	d := NewDocument(0x10000)
	objID, _, err := d.SetRootObj()
	if err != nil {
		t.Fatal(err)
	}

	// Create a string node for the "greeting" field
	strID, _, err := d.CreateStr()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.StrInsert(strID, strID, "Hello, World!"); err != nil {
		t.Fatal(err)
	}

	// Set it as a field in the object
	if _, err := d.ObjSetNode(objID, "greeting", strID); err != nil {
		t.Fatal(err)
	}

	view := d.View().(map[string]interface{})
	if view["greeting"] != "Hello, World!" {
		t.Errorf("expected 'Hello, World!', got %v", view["greeting"])
	}
}

func TestComplexDocument(t *testing.T) {
	d := NewDocument(0x10000)
	rootObj, _, err := d.SetRootObj()
	if err != nil {
		t.Fatal(err)
	}

	// Set simple fields
	if _, err := d.ObjSet(rootObj, "name", "Alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ObjSet(rootObj, "age", 30); err != nil {
		t.Fatal(err)
	}

	// Create nested object for address
	addrObj, _, err := d.CreateObj()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ObjSetNode(rootObj, "address", addrObj); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ObjSet(addrObj, "city", "NYC"); err != nil {
		t.Fatal(err)
	}

	view := d.View().(map[string]interface{})
	if view["name"] != "Alice" {
		t.Errorf("expected 'Alice', got %v", view["name"])
	}
	if view["age"] != 30 {
		t.Errorf("expected 30, got %v", view["age"])
	}
	addr := view["address"].(map[string]interface{})
	if addr["city"] != "NYC" {
		t.Errorf("expected 'NYC', got %v", addr["city"])
	}
}

// ============================================================
// Fork & Merge
// ============================================================

func TestForkAndMerge(t *testing.T) {
	d1 := NewDocument(0x10000)
	objID, _, err := d1.SetRootObj()
	if err != nil {
		t.Fatal(err)
	}

	// Fork to create d2
	d2 := d1.Fork(0x10001)

	// d1 sets "key1"
	p1, err := d1.ObjSet(objID, "key1", "val1")
	if err != nil {
		t.Fatal(err)
	}

	// d2 sets "key2"
	p2, err := d2.ObjSet(objID, "key2", "val2")
	if err != nil {
		t.Fatal(err)
	}

	// Cross-apply
	if err := d1.ApplyPatch(p2); err != nil {
		t.Fatal(err)
	}
	if err := d2.ApplyPatch(p1); err != nil {
		t.Fatal(err)
	}

	// Both should see key1 and key2
	v1 := d1.View().(map[string]interface{})
	v2 := d2.View().(map[string]interface{})

	if v1["key1"] != "val1" {
		t.Errorf("d1 missing key1")
	}
	if v1["key2"] != "val2" {
		t.Errorf("d1 missing key2")
	}
	if v2["key1"] != "val1" {
		t.Errorf("d2 missing key1")
	}
	if v2["key2"] != "val2" {
		t.Errorf("d2 missing key2")
	}
}

func TestThreeWayMerge(t *testing.T) {
	d1 := NewDocument(0x10000)
	objID, _, err := d1.SetRootObj()
	if err != nil {
		t.Fatal(err)
	}

	d2 := d1.Fork(0x10001)
	d3 := d1.Fork(0x10002)

	p1, _ := d1.ObjSet(objID, "a", "from1")
	p2, _ := d2.ObjSet(objID, "b", "from2")
	p3, _ := d3.ObjSet(objID, "c", "from3")

	// Merge all patches into all documents
	for _, d := range []*Document{d1, d2, d3} {
		for _, p := range []*Patch{p1, p2, p3} {
			_ = d.ApplyPatch(p)
		}
	}

	// All three should converge
	for i, d := range []*Document{d1, d2, d3} {
		v := d.View().(map[string]interface{})
		if v["a"] != "from1" || v["b"] != "from2" || v["c"] != "from3" {
			t.Errorf("document %d did not converge: %v", i+1, v)
		}
	}
}

// ============================================================
// Concurrent edits
// ============================================================

func TestConcurrentSameKeyLWW(t *testing.T) {
	d1 := NewDocument(0x10000)
	objID, _, err := d1.SetRootObj()
	if err != nil {
		t.Fatal(err)
	}
	d2 := d1.Fork(0x10001)

	// Both set same key concurrently
	p1, _ := d1.ObjSet(objID, "key", "from1")
	p2, _ := d2.ObjSet(objID, "key", "from2")

	// Apply in both orders
	_ = d1.ApplyPatch(p2)
	_ = d2.ApplyPatch(p1)

	v1 := d1.View().(map[string]interface{})
	v2 := d2.View().(map[string]interface{})

	// Both should converge to the same value
	if v1["key"] != v2["key"] {
		t.Errorf("LWW did not converge: d1=%v, d2=%v", v1["key"], v2["key"])
	}
}

// ============================================================
// Edge Cases
// ============================================================

func TestNopOperation(t *testing.T) {
	m := NewModel(0x10000)
	p := NewPatchFromClock(m.Clock, []Operation{
		NopOp(5),
	})
	if err := m.Apply(p); err != nil {
		t.Fatal(err)
	}
	// Nop should not change the model
	if !IsUndefined(m.View()) {
		t.Errorf("expected Undefined{} after nop, got %v", m.View())
	}
	// But it should advance the clock
	if m.Clock.Seq < 6 {
		t.Errorf("expected clock to advance past 6, got %d", m.Clock.Seq)
	}
}

func TestEmptyPatch(t *testing.T) {
	m := NewModel(0x10000)
	p := NewPatchFromClock(m.Clock, []Operation{})
	if err := m.Apply(p); err != nil {
		t.Fatal(err)
	}
	if !IsUndefined(m.View()) {
		t.Errorf("expected Undefined{} after empty patch, got %v", m.View())
	}
}

func TestOperationSpan(t *testing.T) {
	tests := []struct {
		op   Operation
		span int
	}{
		{NewConOp(42), 1},
		{NewObjOp(), 1},
		{NewStrOp(), 1},
		{InsStrOp(ZeroID, ZeroID, "hello"), 5},
		{InsBinOp(ZeroID, ZeroID, []byte{1, 2, 3}), 3},
		{InsArrOp(ZeroID, ZeroID, []ID{NewID(1, 1), NewID(1, 2)}), 2},
		{NopOp(10), 10},
		{DelOp(ZeroID, nil), 1},
	}
	for i, tt := range tests {
		if got := tt.op.Span(); got != tt.span {
			t.Errorf("test %d: expected span %d, got %d", i, tt.span, got)
		}
	}
}

func TestIndexOperations(t *testing.T) {
	idx := NewIndex()
	if idx.Len() != 0 {
		t.Error("expected empty index")
	}
	if idx.Has(NewID(1, 1)) {
		t.Error("expected Has to return false")
	}
	if idx.Get(NewID(1, 1)) != nil {
		t.Error("expected Get to return nil")
	}

	node := &ConNode{ID: NewID(1, 1), Value: 42}
	idx.Set(NewID(1, 1), node)
	if idx.Len() != 1 {
		t.Error("expected index len 1")
	}
	if !idx.Has(NewID(1, 1)) {
		t.Error("expected Has to return true")
	}
	got := idx.Get(NewID(1, 1))
	if got != node {
		t.Error("expected to get same node back")
	}
}

func TestConNodeView(t *testing.T) {
	n := &ConNode{ID: NewID(1, 1), Value: "test"}
	if n.View(nil) != "test" {
		t.Error("con view should return value")
	}
	// nil value means JSON null
	n2 := &ConNode{ID: NewID(1, 2), Value: nil}
	if n2.View(nil) != nil {
		t.Error("con view should return nil for JSON null")
	}
	// Undefined{} is distinct from nil (JSON null)
	n3 := &ConNode{ID: NewID(1, 3), Value: Undefined{}}
	if !IsUndefined(n3.View(nil)) {
		t.Error("con view should return Undefined{} for undefined value")
	}
	if n3.View(nil) == nil {
		t.Error("Undefined{} must not be nil — null and undefined must be distinguishable")
	}
}

func TestNodeTypes(t *testing.T) {
	nodes := []Node{
		&ConNode{ID: NewID(1, 1)},
		&ValNode{ID: NewID(1, 2)},
		NewObjNode(NewID(1, 3)),
		NewVecNode(NewID(1, 4)),
		NewStrNode(NewID(1, 5)),
		NewBinNode(NewID(1, 6)),
		NewArrNode(NewID(1, 7)),
	}
	types := []string{"con", "val", "obj", "vec", "str", "bin", "arr"}
	for i, n := range nodes {
		if n.NodeType() != types[i] {
			t.Errorf("expected type %s, got %s", types[i], n.NodeType())
		}
		if !n.NodeID().Equal(NewID(1, uint64(i+1))) {
			t.Errorf("expected ID 1.%d, got %s", i+1, n.NodeID().String())
		}
	}
}

func TestBinNode(t *testing.T) {
	n := NewBinNode(NewID(1, 1))
	idx := NewIndex()
	v := n.View(idx)
	b, ok := v.([]byte)
	if !ok {
		// Empty bin returns nil slice from append, which is fine
		if v != nil {
			t.Errorf("expected nil or []byte, got %T", v)
		}
		return
	}
	if len(b) != 0 {
		t.Error("expected empty bin data")
	}
}

func TestDelOnNonRGANodeIgnored(t *testing.T) {
	m := NewModel(0x10000)
	p1 := NewPatchFromClock(m.Clock, []Operation{NewObjOp()})
	objID := p1.ID
	if err := m.Apply(p1); err != nil {
		t.Fatal(err)
	}

	// Try to delete on an obj node - should be silently ignored
	p2 := NewPatchFromClock(m.Clock, []Operation{
		DelOp(objID, []IDSpan{{ID: NewID(1, 1), Length: 1}}),
	})
	if err := m.Apply(p2); err != nil {
		t.Fatal(err)
	}
}

func TestInsOnNonexistentNode(t *testing.T) {
	m := NewModel(0x10000)
	fakeID := NewID(999, 999)
	p := NewPatchFromClock(m.Clock, []Operation{
		InsObjOp(fakeID, []ObjEntry{{Key: "x", Value: NewID(1, 1)}}),
	})
	// Should not error - just silently ignored
	if err := m.Apply(p); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyStrView(t *testing.T) {
	n := NewStrNode(NewID(1, 1))
	idx := NewIndex()
	v := n.View(idx)
	if v != "" {
		t.Errorf("expected empty string, got %v", v)
	}
}

func TestEmptyArrView(t *testing.T) {
	n := NewArrNode(NewID(1, 1))
	idx := NewIndex()
	v := n.View(idx).([]interface{})
	if len(v) != 0 {
		t.Errorf("expected empty arr, got len %d", len(v))
	}
}

func TestEmptyObjView(t *testing.T) {
	n := NewObjNode(NewID(1, 1))
	idx := NewIndex()
	v := n.View(idx).(map[string]interface{})
	if len(v) != 0 {
		t.Errorf("expected empty obj, got len %d", len(v))
	}
}

func TestIDString(t *testing.T) {
	id := NewID(42, 7)
	if id.String() != "42.7" {
		t.Errorf("expected '42.7', got '%s'", id.String())
	}
}

func TestClockCurrentID(t *testing.T) {
	c := NewClock(0x10000)
	cur := c.CurrentID()
	if cur.SessionID != 0x10000 || cur.Seq != 1 {
		t.Errorf("expected 65536.1, got %s", cur.String())
	}
	c.Next()
	cur = c.CurrentID()
	if cur.Seq != 2 {
		t.Errorf("expected seq 2, got %d", cur.Seq)
	}
}

func TestVecEmptyView(t *testing.T) {
	n := NewVecNode(NewID(1, 1))
	idx := NewIndex()
	v := n.View(idx).([]interface{})
	if len(v) != 0 {
		t.Errorf("expected empty vec, got len %d", len(v))
	}
}

func TestValNodeUndefined(t *testing.T) {
	n := &ValNode{ID: NewID(1, 1), Value: ZeroID}
	idx := NewIndex()
	v := n.View(idx)
	if !IsUndefined(v) {
		t.Errorf("expected Undefined{} for undefined val, got %v (%T)", v, v)
	}
}

func TestDocumentSessionID(t *testing.T) {
	d := NewDocument(0x10000)
	if d.SessionID() != 0x10000 {
		t.Errorf("expected session ID 65536, got %d", d.SessionID())
	}
}

func TestDocumentModel(t *testing.T) {
	d := NewDocument(0x10000)
	m := d.Model()
	if m == nil {
		t.Fatal("expected non-nil model")
	}
	if m.Clock.SessionID != 0x10000 {
		t.Errorf("expected session ID 65536, got %d", m.Clock.SessionID)
	}
}

// ============================================================
// Undefined vs Null Distinction
// ============================================================

func TestUndefinedVsNullAtRoot(t *testing.T) {
	// Fresh model: root is undefined (not null)
	m := NewModel(0x10000)
	v := m.View()
	if !IsUndefined(v) {
		t.Errorf("fresh model should be Undefined, got %v (%T)", v, v)
	}

	// Set root to JSON null explicitly
	p := NewPatchFromClock(m.Clock, []Operation{
		NewConOp(nil), // nil = JSON null
		InsValOp(ZeroID, m.Clock.CurrentID()),
	})
	if err := m.Apply(p); err != nil {
		t.Fatal(err)
	}
	v = m.View()
	if v != nil {
		t.Errorf("root set to null should be nil, got %v (%T)", v, v)
	}
	if IsUndefined(v) {
		t.Error("JSON null must not be detected as undefined")
	}
}

func TestUndefinedVsNullInObject(t *testing.T) {
	d := NewDocument(0x10000)
	objID, _, err := d.SetRootObj()
	if err != nil {
		t.Fatal(err)
	}

	// Set a key to JSON null
	if _, err := d.ObjSet(objID, "nullKey", nil); err != nil {
		t.Fatal(err)
	}
	// Set a key to a normal value, then delete it (sets to undefined)
	if _, err := d.ObjSet(objID, "undefKey", "temp"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ObjDelete(objID, "undefKey"); err != nil {
		t.Fatal(err)
	}

	view := d.View().(map[string]interface{})

	// null key should be present with nil value
	nullVal, nullExists := view["nullKey"]
	if !nullExists {
		t.Fatal("nullKey should be present in object view")
	}
	if nullVal != nil {
		t.Errorf("nullKey should be nil (JSON null), got %v (%T)", nullVal, nullVal)
	}

	// undefined key should be omitted entirely
	if _, undefExists := view["undefKey"]; undefExists {
		t.Error("undefKey should be omitted from object view (undefined)")
	}
}

func TestUndefinedVsNullInVector(t *testing.T) {
	m := NewModel(0x10000)

	// Create vec as root
	p1 := NewPatchFromClock(m.Clock, []Operation{NewVecOp()})
	vecID := p1.ID
	if err := m.Apply(p1); err != nil {
		t.Fatal(err)
	}
	p2 := NewPatchFromClock(m.Clock, []Operation{InsValOp(ZeroID, vecID)})
	if err := m.Apply(p2); err != nil {
		t.Fatal(err)
	}

	// Set index 0 to JSON null, index 2 to a value (leaving index 1 as a gap)
	p3 := NewPatchFromClock(m.Clock, []Operation{NewConOp(nil)}) // JSON null
	nullConID := p3.ID
	if err := m.Apply(p3); err != nil {
		t.Fatal(err)
	}

	p4 := NewPatchFromClock(m.Clock, []Operation{NewConOp("present")})
	valConID := p4.ID
	if err := m.Apply(p4); err != nil {
		t.Fatal(err)
	}

	p5 := NewPatchFromClock(m.Clock, []Operation{
		InsVecOp(vecID, []VecEntry{
			{Index: 0, Value: nullConID},
			{Index: 2, Value: valConID},
		}),
	})
	if err := m.Apply(p5); err != nil {
		t.Fatal(err)
	}

	view := m.View().([]interface{})
	if len(view) != 3 {
		t.Fatalf("expected 3 elements, got %d", len(view))
	}
	// Index 0: explicitly set to JSON null
	if view[0] != nil {
		t.Errorf("index 0 should be nil (JSON null), got %v (%T)", view[0], view[0])
	}
	// Index 1: gap (undefined in spec) - appears as nil in Go slice
	// This is acceptable since Go slices can't hold Undefined at unset positions
	if view[1] != nil {
		t.Errorf("index 1 (gap) should be nil, got %v", view[1])
	}
	// Index 2: has a value
	if view[2] != "present" {
		t.Errorf("index 2 should be 'present', got %v", view[2])
	}
}

func TestIsUndefined(t *testing.T) {
	if !IsUndefined(Undefined{}) {
		t.Error("IsUndefined(Undefined{}) should be true")
	}
	if IsUndefined(nil) {
		t.Error("IsUndefined(nil) should be false")
	}
	if IsUndefined("hello") {
		t.Error("IsUndefined(string) should be false")
	}
	if IsUndefined(42) {
		t.Error("IsUndefined(int) should be false")
	}
}

// ============================================================
// Document Vec API
// ============================================================

func TestDocumentVecSetRootAndSet(t *testing.T) {
	doc := NewDocument(0x10000)

	vecID, patch, err := doc.SetRootVec()
	if err != nil {
		t.Fatal(err)
	}
	if patch == nil {
		t.Fatal("expected non-nil patch")
	}

	_, err = doc.VecSet(vecID, 0, "hello")
	if err != nil {
		t.Fatal(err)
	}
	_, err = doc.VecSet(vecID, 2, 42)
	if err != nil {
		t.Fatal(err)
	}

	view := doc.View().([]interface{})
	if len(view) != 3 {
		t.Fatalf("expected 3 elements, got %d", len(view))
	}
	if view[0] != "hello" {
		t.Errorf("index 0: expected 'hello', got %v", view[0])
	}
	if view[1] != nil {
		t.Errorf("index 1 (gap): expected nil, got %v", view[1])
	}
	if view[2] != 42 {
		t.Errorf("index 2: expected 42, got %v", view[2])
	}
}

func TestDocumentCreateVec(t *testing.T) {
	doc := NewDocument(0x10000)

	vecID, patch, err := doc.CreateVec()
	if err != nil {
		t.Fatal(err)
	}
	if vecID == ZeroID {
		t.Fatal("expected non-zero vecID")
	}
	if patch == nil {
		t.Fatal("expected non-nil patch")
	}

	_, err = doc.VecSet(vecID, 1, true)
	if err != nil {
		t.Fatal(err)
	}
}

func TestDocumentVecSetNode(t *testing.T) {
	doc := NewDocument(0x10000)

	vecID, _, err := doc.SetRootVec()
	if err != nil {
		t.Fatal(err)
	}
	conID, _, err := doc.CreateCon("node-value")
	if err != nil {
		t.Fatal(err)
	}
	_, err = doc.VecSetNode(vecID, 0, conID)
	if err != nil {
		t.Fatal(err)
	}

	view := doc.View().([]interface{})
	if view[0] != "node-value" {
		t.Errorf("expected 'node-value', got %v", view[0])
	}
}

func TestDocumentVecSetIndexOutOfRange(t *testing.T) {
	doc := NewDocument(0x10000)
	vecID, _, err := doc.SetRootVec()
	if err != nil {
		t.Fatal(err)
	}

	seqBefore := doc.Model().Clock.Seq

	_, err = doc.VecSet(vecID, -1, "x")
	if !errors.Is(err, ErrIndexOutOfRange) {
		t.Errorf("VecSet(-1): expected ErrIndexOutOfRange, got %v", err)
	}
	_, err = doc.VecSet(vecID, 256, "x")
	if !errors.Is(err, ErrIndexOutOfRange) {
		t.Errorf("VecSet(256): expected ErrIndexOutOfRange, got %v", err)
	}
	_, err = doc.VecSetNode(vecID, 300, ZeroID)
	if !errors.Is(err, ErrIndexOutOfRange) {
		t.Errorf("VecSetNode(300): expected ErrIndexOutOfRange, got %v", err)
	}

	if doc.Model().Clock.Seq != seqBefore {
		t.Error("clock should not advance on rejected operations")
	}
}

func TestDocumentVecLWWUpdate(t *testing.T) {
	doc := NewDocument(0x10000)
	vecID, _, _ := doc.SetRootVec()
	doc.VecSet(vecID, 0, "first")
	doc.VecSet(vecID, 0, "second")

	view := doc.View().([]interface{})
	if view[0] != "second" {
		t.Errorf("LWW: expected 'second', got %v", view[0])
	}
}

// ============================================================
// Document Bin API
// ============================================================

func TestDocumentBinSetRootAndInsert(t *testing.T) {
	doc := NewDocument(0x10000)

	binID, patch, err := doc.SetRootBin()
	if err != nil {
		t.Fatal(err)
	}
	if patch == nil {
		t.Fatal("expected non-nil patch")
	}

	data := []byte{0x01, 0x02, 0x03}
	_, err = doc.BinInsert(binID, binID, data)
	if err != nil {
		t.Fatal(err)
	}

	view := doc.View().([]byte)
	if len(view) != 3 || view[0] != 0x01 || view[1] != 0x02 || view[2] != 0x03 {
		t.Errorf("unexpected bin view: %v", view)
	}
}

func TestDocumentCreateBin(t *testing.T) {
	doc := NewDocument(0x10000)

	binID, patch, err := doc.CreateBin()
	if err != nil {
		t.Fatal(err)
	}
	if binID == ZeroID {
		t.Fatal("expected non-zero binID")
	}
	if patch == nil {
		t.Fatal("expected non-nil patch")
	}
}

func TestDocumentBinInsertEmpty(t *testing.T) {
	doc := NewDocument(0x10000)
	binID, _, _ := doc.SetRootBin()

	seqBefore := doc.Model().Clock.Seq
	_, err := doc.BinInsert(binID, binID, []byte{})
	if !errors.Is(err, ErrEmptyInput) {
		t.Errorf("expected ErrEmptyInput, got %v", err)
	}
	if doc.Model().Clock.Seq != seqBefore {
		t.Error("clock should not advance on rejected insert")
	}
}

func TestDocumentBinDelete(t *testing.T) {
	doc := NewDocument(0x10000)
	binID, _, _ := doc.SetRootBin()

	insertPatch, err := doc.BinInsert(binID, binID, []byte{0xAA, 0xBB, 0xCC})
	if err != nil {
		t.Fatal(err)
	}

	spans := []IDSpan{{ID: insertPatch.ID, Length: 3}}
	_, err = doc.BinDelete(binID, spans)
	if err != nil {
		t.Fatal(err)
	}

	view := doc.View().([]byte)
	if len(view) != 0 {
		t.Errorf("expected empty bin after delete, got %v", view)
	}
}

// ============================================================
// Empty-input validation (StrInsert, ArrInsert)
// ============================================================

func TestDocumentStrInsertEmpty(t *testing.T) {
	doc := NewDocument(0x10000)
	strID, _, _ := doc.SetRootStr()

	seqBefore := doc.Model().Clock.Seq
	_, err := doc.StrInsert(strID, strID, "")
	if !errors.Is(err, ErrEmptyInput) {
		t.Errorf("expected ErrEmptyInput, got %v", err)
	}
	if doc.Model().Clock.Seq != seqBefore {
		t.Error("clock should not advance on rejected insert")
	}
}

func TestDocumentArrInsertEmpty(t *testing.T) {
	doc := NewDocument(0x10000)
	arrID, _, _ := doc.SetRootArr()

	seqBefore := doc.Model().Clock.Seq
	_, err := doc.ArrInsert(arrID, arrID, []ID{})
	if !errors.Is(err, ErrEmptyInput) {
		t.Errorf("expected ErrEmptyInput, got %v", err)
	}
	if doc.Model().Clock.Seq != seqBefore {
		t.Error("clock should not advance on rejected insert")
	}
}

// ============================================================
// Rebase
// ============================================================

func TestRebaseForwardShift(t *testing.T) {
	m := NewModel(0x10000)
	p := NewPatchFromClock(m.Clock, []Operation{NewConOp("x")})
	origSeq := p.ID.Seq

	rebased := p.Rebase(origSeq + 10)
	if rebased.ID.Seq != origSeq+10 {
		t.Errorf("expected seq %d, got %d", origSeq+10, rebased.ID.Seq)
	}
}

func TestRebaseNoOpWhenEqual(t *testing.T) {
	m := NewModel(0x10000)
	p := NewPatchFromClock(m.Clock, []Operation{NewConOp("x")})

	rebased := p.Rebase(p.ID.Seq)
	if rebased != p {
		t.Error("Rebase with equal seq should return the original patch")
	}
}

func TestRebaseReturnOriginalWhenNewSeqLess(t *testing.T) {
	m := NewModel(0x10000)
	p := NewPatchFromClock(m.Clock, []Operation{NewConOp("x")})
	origSeq := p.ID.Seq

	rebased := p.Rebase(origSeq - 1)
	if rebased != p {
		t.Error("Rebase with smaller newSeq should return the original patch unchanged")
	}
	if rebased.ID.Seq != origSeq {
		t.Errorf("seq should be unchanged: expected %d, got %d", origSeq, rebased.ID.Seq)
	}
}
