package crdt

import (
	"encoding/json"
	"reflect"
	"testing"
)

// ============================================================
// ClockVector Tests
// ============================================================

func TestClockVectorObserve(t *testing.T) {
	cv := NewClockVector(0x10000)
	if len(cv.Peers) != 0 {
		t.Fatal("new clock vector should have no peers")
	}

	// Observe a remote ID
	cv.Observe(NewID(0x20000, 5))
	if cv.Peers[0x20000] != 5 {
		t.Errorf("expected peer 0x20000 seq=5, got %d", cv.Peers[0x20000])
	}
	// Local clock should advance past observed
	if cv.Seq <= 5 {
		t.Errorf("local seq should be > 5, got %d", cv.Seq)
	}

	// Observe higher from same peer
	cv.Observe(NewID(0x20000, 10))
	if cv.Peers[0x20000] != 10 {
		t.Errorf("expected peer 0x20000 seq=10, got %d", cv.Peers[0x20000])
	}

	// Observe lower from same peer (should not regress)
	cv.Observe(NewID(0x20000, 3))
	if cv.Peers[0x20000] != 10 {
		t.Errorf("peer should not regress, got %d", cv.Peers[0x20000])
	}

	// Observe local ID should not add to peers
	cv.Observe(NewID(0x10000, 20))
	if _, ok := cv.Peers[0x10000]; ok {
		t.Error("local session should not appear in peers")
	}
}

func TestClockVectorFork(t *testing.T) {
	cv := NewClockVector(0x10000)
	cv.Observe(NewID(0x20000, 5))
	cv.Advance(10) // local seq -> 11

	forked := cv.Fork(0x30000)
	if forked.SessionID != 0x30000 {
		t.Error("forked session ID should be 0x30000")
	}
	if forked.Seq != cv.Seq {
		t.Errorf("forked seq should match original: %d vs %d", forked.Seq, cv.Seq)
	}
	// Original session should appear as a peer
	if forked.Peers[0x10000] != cv.Seq-1 {
		t.Errorf("original session should be in forked peers")
	}
	// Original peers should be copied
	if forked.Peers[0x20000] != 5 {
		t.Error("original peers should be copied to fork")
	}
}

func TestClockVectorClone(t *testing.T) {
	cv := NewClockVector(0x10000)
	cv.Observe(NewID(0x20000, 5))
	cv.Advance(3)

	cloned := cv.Clone()
	if cloned.SessionID != cv.SessionID || cloned.Seq != cv.Seq {
		t.Error("cloned clock should match original")
	}
	if cloned.Peers[0x20000] != 5 {
		t.Error("cloned peers should match")
	}

	// Mutations should be independent
	cloned.Advance(10)
	if cv.Seq == cloned.Seq {
		t.Error("clone should be independent")
	}
}

func TestServerClock(t *testing.T) {
	sc := NewServerClock(100)
	if sc.SessionID != SessionServer {
		t.Errorf("expected server SID=%d, got %d", SessionServer, sc.SessionID)
	}
	if sc.Seq != 100 {
		t.Errorf("expected seq=100, got %d", sc.Seq)
	}

	// Default start time
	sc2 := NewServerClock(0)
	if sc2.Seq != 1 {
		t.Errorf("default start time should be 1, got %d", sc2.Seq)
	}
}

// ============================================================
// Index.Delete Tests
// ============================================================

func TestIndexDelete(t *testing.T) {
	idx := NewIndex()
	id := NewID(0x10000, 1)
	node := &ConNode{ID: id, Value: 42}
	idx.Set(id, node)

	if !idx.Has(id) {
		t.Fatal("node should exist")
	}
	idx.Delete(id)
	if idx.Has(id) {
		t.Error("node should be deleted")
	}
	if idx.Len() != 0 {
		t.Error("index should be empty")
	}
}

// ============================================================
// Model Tick and Events Tests
// ============================================================

func TestModelTick(t *testing.T) {
	m := NewModel(0x10000)
	if m.Tick != 0 {
		t.Fatal("initial tick should be 0")
	}

	p := NewPatchFromClock(m.Clock, []Operation{NewConOp(42)})
	m.Apply(p)
	if m.Tick != 1 {
		t.Errorf("tick should be 1 after one patch, got %d", m.Tick)
	}

	p2 := NewPatchFromClock(m.Clock, []Operation{NewConOp(99)})
	m.Apply(p2)
	if m.Tick != 2 {
		t.Errorf("tick should be 2, got %d", m.Tick)
	}
}

func TestModelPeersTracking(t *testing.T) {
	m := NewModel(0x10000)

	// Apply a remote patch
	remotePatch := NewPatch(NewID(0x20000, 1), []Operation{NewConOp("hello")})
	m.Apply(remotePatch)

	if seq, ok := m.Peers[0x20000]; !ok || seq != 1 {
		t.Errorf("expected peer 0x20000 seq=1, got %d", seq)
	}

	// Local patch shouldn't add to peers
	localPatch := NewPatchFromClock(m.Clock, []Operation{NewConOp("local")})
	m.Apply(localPatch)
	if _, ok := m.Peers[m.Clock.SessionID]; ok {
		t.Error("local session should not appear in peers")
	}
}

func TestModelEventHooks(t *testing.T) {
	m := NewModel(0x10000)
	var beforeCalled, afterCalled bool
	var beforePatch, afterPatch *Patch

	m.OnBeforePatch = func(p *Patch) {
		beforeCalled = true
		beforePatch = p
	}
	m.OnPatch = func(p *Patch) {
		afterCalled = true
		afterPatch = p
	}

	p := NewPatchFromClock(m.Clock, []Operation{NewConOp(42)})
	m.Apply(p)

	if !beforeCalled {
		t.Error("OnBeforePatch should have been called")
	}
	if !afterCalled {
		t.Error("OnPatch should have been called")
	}
	if beforePatch != p || afterPatch != p {
		t.Error("patches should match")
	}
}

func TestNewServerModel(t *testing.T) {
	m := NewServerModel(100)
	if m.Clock.SessionID != SessionServer {
		t.Errorf("expected server SID, got %d", m.Clock.SessionID)
	}
	if m.Clock.Seq != 100 {
		t.Errorf("expected seq 100, got %d", m.Clock.Seq)
	}
	if m.Peers == nil {
		t.Error("peers map should be initialized")
	}
}

// ============================================================
// Patch Clone and Rebase Tests
// ============================================================

func TestPatchClone(t *testing.T) {
	clock := NewClock(0x10000)
	ops := []Operation{
		NewConOp("hello"),
		InsStrOp(NewID(0x10000, 1), NewID(0x10000, 1), "world"),
		InsObjOp(NewID(0x10000, 5), []ObjEntry{{Key: "a", Value: NewID(0x10000, 1)}}),
	}
	p := NewPatchFromClock(clock, ops)

	cloned := p.Clone()
	if cloned.ID != p.ID {
		t.Error("cloned ID should match")
	}
	if len(cloned.Ops) != len(p.Ops) {
		t.Error("cloned ops length should match")
	}

	// Mutate cloned slice data - shouldn't affect original
	if len(cloned.Ops[2].ObjEntries) > 0 {
		cloned.Ops[2].ObjEntries[0].Key = "mutated"
		if p.Ops[2].ObjEntries[0].Key == "mutated" {
			t.Error("clone should be a deep copy")
		}
	}
}

func TestPatchRebase(t *testing.T) {
	sid := uint64(0x10000)
	clock := NewClock(sid)
	ops := []Operation{
		NewConOp("hello"),
		InsValOp(ZeroID, NewID(sid, 1)),
	}
	p := NewPatchFromClock(clock, ops)

	// Rebase to new seq
	rebased := p.Rebase(100)
	if rebased.ID.Seq != 100 {
		t.Errorf("rebased ID seq should be 100, got %d", rebased.ID.Seq)
	}
	// Shift is 100 - 1 = 99
	if rebased.Ops[0].ID.Seq != 100 {
		t.Errorf("first op seq should be 100, got %d", rebased.Ops[0].ID.Seq)
	}
	if rebased.Ops[1].ID.Seq != 101 {
		t.Errorf("second op seq should be 101, got %d", rebased.Ops[1].ID.Seq)
	}
	// InsValID should also be shifted (same session)
	if rebased.Ops[1].InsValID.Seq != 100 {
		t.Errorf("InsValID should be rebased to 100, got %d", rebased.Ops[1].InsValID.Seq)
	}

	// Original should be unchanged
	if p.ID.Seq != 1 {
		t.Error("original should not be modified")
	}
}

// The first patch has been delivered, so its nodes keep their IDs.
func TestPatchRebaseKeepsOlderReferences(t *testing.T) {
	clock := NewClock(0x10000)
	strID := NewPatchFromClock(clock, []Operation{NewStrOp()}).ID
	p := NewPatchFromClock(clock, []Operation{InsStrOp(strID, strID, "x")}).Rebase(100)
	if op := p.Ops[0]; op.ID.Seq != 100 || op.Node != strID || op.Ref != strID {
		t.Errorf("got %+v", op)
	}
}

func TestPatchRebaseNoOp(t *testing.T) {
	clock := NewClock(0x10000)
	p := NewPatchFromClock(clock, []Operation{NewConOp(42)})
	same := p.Rebase(p.ID.Seq)
	if same != p {
		t.Error("rebasing to same seq should return same patch")
	}
}

func TestPatchRewriteTime(t *testing.T) {
	sid := uint64(0x10000)
	clock := NewClock(sid)
	ops := []Operation{
		NewConOp("a"),
		InsValOp(ZeroID, NewID(sid, 1)),
	}
	p := NewPatchFromClock(clock, ops)

	// Double all seq numbers for same session
	rewritten := p.RewriteTime(func(id ID) ID {
		if id.SessionID == sid {
			return NewID(id.SessionID, id.Seq*2)
		}
		return id
	})

	if rewritten.ID.Seq != 2 {
		t.Errorf("rewritten patch ID seq should be 2, got %d", rewritten.ID.Seq)
	}
	if rewritten.Ops[0].ID.Seq != 2 {
		t.Errorf("op 0 seq should be 2, got %d", rewritten.Ops[0].ID.Seq)
	}
}

// ============================================================
// PatchBuilder Tests
// ============================================================

func TestPatchBuilderBasic(t *testing.T) {
	clock := NewClock(0x10000)
	b := NewPatchBuilder(clock)

	conID := b.Con(42)
	b.SetVal(ZeroID, conID)

	patch := b.Flush()
	if patch == nil {
		t.Fatal("patch should not be nil")
	}
	if len(patch.Ops) != 2 {
		t.Fatalf("expected 2 ops, got %d", len(patch.Ops))
	}
	if patch.Ops[0].Op != OpNewCon {
		t.Error("first op should be new_con")
	}
	if patch.Ops[1].Op != OpInsVal {
		t.Error("second op should be ins_val")
	}
	if patch.Ops[1].InsValID != conID {
		t.Error("ins_val should reference the con node")
	}
}

func TestPatchBuilderObj(t *testing.T) {
	clock := NewClock(0x10000)
	b := NewPatchBuilder(clock)

	objID := b.Obj()
	nameID := b.Con("Alice")
	ageID := b.Con(float64(30))
	b.SetObj(objID, []ObjEntry{
		{Key: "name", Value: nameID},
		{Key: "age", Value: ageID},
	})
	b.SetVal(ZeroID, objID)

	patch := b.Flush()
	m := NewModel(0x20000)
	err := m.Apply(patch)
	if err != nil {
		t.Fatal(err)
	}

	view := m.View()
	obj, ok := view.(map[string]interface{})
	if !ok {
		t.Fatalf("expected map, got %T", view)
	}
	if obj["name"] != "Alice" {
		t.Errorf("expected name=Alice, got %v", obj["name"])
	}
}

func TestPatchBuilderStr(t *testing.T) {
	clock := NewClock(0x10000)
	b := NewPatchBuilder(clock)

	strID := b.Str()
	b.InsStr(strID, strID, "hello")
	b.SetVal(ZeroID, strID)

	patch := b.Flush()
	m := NewModel(0x20000)
	err := m.Apply(patch)
	if err != nil {
		t.Fatal(err)
	}
	if m.View() != "hello" {
		t.Errorf("expected 'hello', got %v", m.View())
	}
}

func TestPatchBuilderJSON(t *testing.T) {
	clock := NewClock(0x10000)
	b := NewPatchBuilder(clock)

	b.Root(map[string]interface{}{
		"name":   "test",
		"active": true,
	})

	patch := b.Flush()
	m := NewModel(0x20000)
	err := m.Apply(patch)
	if err != nil {
		t.Fatal(err)
	}

	view := m.View()
	obj, ok := view.(map[string]interface{})
	if !ok {
		t.Fatalf("expected map, got %T", view)
	}
	if obj["name"] != "test" {
		t.Errorf("expected name=test, got %v", obj["name"])
	}
	if obj["active"] != true {
		t.Errorf("expected active=true, got %v", obj["active"])
	}
}

func TestPatchBuilderJSONArray(t *testing.T) {
	clock := NewClock(0x10000)
	b := NewPatchBuilder(clock)

	b.Root([]interface{}{float64(1), float64(2), float64(3)})

	patch := b.Flush()
	m := NewModel(0x20000)
	err := m.Apply(patch)
	if err != nil {
		t.Fatal(err)
	}

	view := m.View()
	arr, ok := view.([]interface{})
	if !ok {
		t.Fatalf("expected slice, got %T", view)
	}
	if len(arr) != 3 {
		t.Fatalf("expected 3 elements, got %d", len(arr))
	}
}

func TestPatchBuilderFlushReset(t *testing.T) {
	clock := NewClock(0x10000)
	b := NewPatchBuilder(clock)

	b.Con(1)
	p1 := b.Flush()
	if p1 == nil || len(p1.Ops) != 1 {
		t.Fatal("first flush should have 1 op")
	}

	b.Con(2)
	p2 := b.Flush()
	if p2 == nil || len(p2.Ops) != 1 {
		t.Fatal("second flush should have 1 op")
	}

	if p1.ID == p2.ID {
		t.Error("each flush should have a unique starting ID")
	}

	// Empty flush returns nil
	p3 := b.Flush()
	if p3 != nil {
		t.Error("empty flush should return nil")
	}
}

func TestPatchBuilderLen(t *testing.T) {
	clock := NewClock(0x10000)
	b := NewPatchBuilder(clock)
	if b.Len() != 0 {
		t.Error("initial len should be 0")
	}
	b.Con(1)
	b.Con(2)
	if b.Len() != 2 {
		t.Errorf("expected len=2, got %d", b.Len())
	}
}

// ============================================================
// Verbose Patch Codec Tests
// ============================================================

func TestVerbosePatchRoundtrip(t *testing.T) {
	clock := NewClock(0x10000)
	ops := []Operation{
		NewConOp(42),
		NewConOp("hello"),
		NewConOp(nil),         // JSON null
		NewConOp(Undefined{}), // undefined
		NewObjOp(),
		NewStrOp(),
		NewArrOp(),
		NewValOp(),
		NewVecOp(),
		NewBinOp(),
	}
	p := NewPatchFromClock(clock, ops)

	encoded, err := EncodePatchVerbose(p)
	if err != nil {
		t.Fatal(err)
	}

	decoded, err := DecodePatchVerbose(encoded)
	if err != nil {
		t.Fatal(err)
	}

	if decoded.ID != p.ID {
		t.Errorf("IDs differ: %v vs %v", decoded.ID, p.ID)
	}
	if len(decoded.Ops) != len(p.Ops) {
		t.Fatalf("ops count: %d vs %d", len(decoded.Ops), len(p.Ops))
	}
	for i, op := range decoded.Ops {
		if op.Op != p.Ops[i].Op {
			t.Errorf("op %d type: %d vs %d", i, op.Op, p.Ops[i].Op)
		}
	}
}

func TestVerbosePatchOpsRoundtrip(t *testing.T) {
	sid := uint64(0x10000)
	clock := NewClock(sid)

	// Create ops with various payload types
	conID := clock.Advance(1)
	strID := clock.Advance(1)
	objID := clock.Advance(1)
	arrID := clock.Advance(1)

	ops := []Operation{
		InsValOp(ZeroID, conID),
		InsStrOp(strID, strID, "hello world"),
		InsObjOp(objID, []ObjEntry{{Key: "x", Value: conID}}),
		InsArrOp(arrID, arrID, []ID{conID, strID}),
		UpdArrOp(arrID, conID, strID),
		DelOp(strID, []IDSpan{{ID: NewID(sid, 2), Length: 3}}),
		NopOp(5),
	}
	p := NewPatchFromClock(clock, ops)

	data, err := MarshalPatchVerbose(p)
	if err != nil {
		t.Fatal(err)
	}

	decoded, err := UnmarshalPatchVerbose(data)
	if err != nil {
		t.Fatal(err)
	}

	if len(decoded.Ops) != len(p.Ops) {
		t.Fatalf("ops count mismatch: %d vs %d", len(decoded.Ops), len(p.Ops))
	}

	for i, op := range decoded.Ops {
		orig := p.Ops[i]
		if op.Op != orig.Op {
			t.Errorf("op %d: type %d vs %d", i, op.Op, orig.Op)
		}
		if op.Node != orig.Node {
			t.Errorf("op %d: node %v vs %v", i, op.Node, orig.Node)
		}
		if op.Ref != orig.Ref {
			t.Errorf("op %d: ref %v vs %v", i, op.Ref, orig.Ref)
		}
	}
}

func TestVerbosePatchConTimestamp(t *testing.T) {
	clock := NewClock(0x10000)
	tsValue := NewID(0x20000, 42)
	ops := []Operation{NewConOp(tsValue)}
	p := NewPatchFromClock(clock, ops)

	encoded, err := EncodePatchVerbose(p)
	if err != nil {
		t.Fatal(err)
	}

	decoded, err := DecodePatchVerbose(encoded)
	if err != nil {
		t.Fatal(err)
	}

	if val, ok := decoded.Ops[0].Value.(ID); !ok || val != tsValue {
		t.Errorf("con timestamp value lost: %v", decoded.Ops[0].Value)
	}
}

func TestVerbosePatchMeta(t *testing.T) {
	p := &Patch{
		ID:   NewID(0x10000, 1),
		Meta: "metadata",
		Ops:  []Operation{NewConOp(1)},
	}
	p.Ops[0].ID = p.ID

	encoded, err := EncodePatchVerbose(p)
	if err != nil {
		t.Fatal(err)
	}
	if encoded["meta"] != "metadata" {
		t.Error("meta should be preserved")
	}
}

// ============================================================
// Model Serialization Tests
// ============================================================

func TestModelSerializeConRoot(t *testing.T) {
	m := NewModel(0x10000)
	p := NewPatchFromClock(m.Clock, []Operation{
		NewConOp(float64(42)), // use float64 since JSON roundtrip yields float64
		InsValOp(ZeroID, NewID(0x10000, 1)),
	})
	m.Apply(p)

	data, err := MarshalModelVerbose(m)
	if err != nil {
		t.Fatal(err)
	}

	restored, err := UnmarshalModelVerbose(data, 0x20000)
	if err != nil {
		t.Fatal(err)
	}

	if restored.View() != m.View() {
		t.Errorf("views differ: %v vs %v", restored.View(), m.View())
	}
}

func TestModelSerializeObj(t *testing.T) {
	d := NewDocument(0x10000)
	d.SetRootObj()
	d.ObjSet(ZeroID, "name", "Alice")
	d.ObjSet(ZeroID, "age", float64(30))

	data, err := MarshalModelVerbose(d.Model())
	if err != nil {
		t.Fatal(err)
	}

	restored, err := UnmarshalModelVerbose(data, 0x20000)
	if err != nil {
		t.Fatal(err)
	}

	orig := d.View().(map[string]interface{})
	rest := restored.View().(map[string]interface{})

	if rest["name"] != orig["name"] {
		t.Errorf("name: %v vs %v", rest["name"], orig["name"])
	}
	if rest["age"] != orig["age"] {
		t.Errorf("age: %v vs %v", rest["age"], orig["age"])
	}
}

func TestModelSerializeStr(t *testing.T) {
	d := NewDocument(0x10000)
	strID, _, _ := d.SetRootStr()
	d.StrInsert(strID, strID, "hello world")

	data, err := MarshalModelVerbose(d.Model())
	if err != nil {
		t.Fatal(err)
	}

	restored, err := UnmarshalModelVerbose(data, 0x20000)
	if err != nil {
		t.Fatal(err)
	}

	if restored.View() != "hello world" {
		t.Errorf("expected 'hello world', got %v", restored.View())
	}
}

func TestModelSerializeArr(t *testing.T) {
	d := NewDocument(0x10000)
	arrID, _, _ := d.SetRootArr()

	con1, _, _ := d.CreateCon(float64(1))
	con2, _, _ := d.CreateCon(float64(2))
	d.ArrInsert(arrID, arrID, []ID{con1, con2})

	data, err := MarshalModelVerbose(d.Model())
	if err != nil {
		t.Fatal(err)
	}

	restored, err := UnmarshalModelVerbose(data, 0x20000)
	if err != nil {
		t.Fatal(err)
	}

	origArr := d.View().([]interface{})
	restArr := restored.View().([]interface{})
	if !reflect.DeepEqual(origArr, restArr) {
		t.Errorf("arrays differ: %v vs %v", origArr, restArr)
	}
}

func TestModelSerializeVec(t *testing.T) {
	m := NewModel(0x10000)
	// Create vec with two entries
	p := NewPatchFromClock(m.Clock, []Operation{
		NewVecOp(),    // ID: 1
		NewConOp("a"), // ID: 2
		NewConOp("b"), // ID: 3
		InsVecOp(NewID(0x10000, 1), []VecEntry{
			{Index: 0, Value: NewID(0x10000, 2)},
			{Index: 2, Value: NewID(0x10000, 3)},
		}),
		InsValOp(ZeroID, NewID(0x10000, 1)),
	})
	m.Apply(p)

	data, err := MarshalModelVerbose(m)
	if err != nil {
		t.Fatal(err)
	}

	restored, err := UnmarshalModelVerbose(data, 0x20000)
	if err != nil {
		t.Fatal(err)
	}

	origView := m.View()
	restView := restored.View()
	origArr, ok1 := origView.([]interface{})
	restArr, ok2 := restView.([]interface{})
	if !ok1 || !ok2 {
		t.Fatalf("expected arrays, got %T and %T", origView, restView)
	}
	if !reflect.DeepEqual(origArr, restArr) {
		t.Errorf("vec views differ: %v vs %v", origArr, restArr)
	}
}

func TestModelSerializeClockVector(t *testing.T) {
	m := NewModel(0x10000)
	m.Peers[0x20000] = 10
	m.Peers[0x30000] = 20
	m.Clock.Seq = 50

	data, err := MarshalModelVerbose(m)
	if err != nil {
		t.Fatal(err)
	}

	// Parse to check time vector
	var raw map[string]interface{}
	json.Unmarshal(data, &raw)
	timeArr := raw["time"].([]interface{})
	if len(timeArr) != 3 { // local + 2 peers
		t.Fatalf("expected 3 clock entries, got %d", len(timeArr))
	}

	restored, err := UnmarshalModelVerbose(data, 0x10000)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Clock.Seq != 50 {
		t.Errorf("expected restored seq=50, got %d", restored.Clock.Seq)
	}
	if restored.Peers[0x20000] != 10 {
		t.Errorf("expected peer 0x20000 seq=10")
	}
	if restored.Peers[0x30000] != 20 {
		t.Errorf("expected peer 0x30000 seq=20")
	}
}

func TestModelSerializeUndefinedRoot(t *testing.T) {
	m := NewModel(0x10000)
	// Root is still undefined (default)
	data, err := MarshalModelVerbose(m)
	if err != nil {
		t.Fatal(err)
	}

	restored, err := UnmarshalModelVerbose(data, 0x20000)
	if err != nil {
		t.Fatal(err)
	}

	if !IsUndefined(restored.View()) {
		t.Errorf("expected undefined, got %v", restored.View())
	}
}

// ============================================================
// Document.Fork Peers Tests
// ============================================================

func TestDocumentForkCopiesPeers(t *testing.T) {
	d1 := NewDocument(0x10000)
	// Apply a remote patch so we have peers
	remotePatch := NewPatch(NewID(0x20000, 1), []Operation{NewConOp("remote")})
	d1.ApplyPatch(remotePatch)

	d2 := d1.Fork(0x30000)
	// The fork should have the original session as a peer
	if _, ok := d2.Model().Peers[0x10000]; !ok {
		t.Error("forked doc should track original session as peer")
	}
	// The fork should also have the remote peer
	if _, ok := d2.Model().Peers[0x20000]; !ok {
		t.Error("forked doc should copy remote peers")
	}
}

// ============================================================
// Integration: PatchBuilder + Model + Verbose Codec Roundtrip
// ============================================================

func TestBuilderModelVerboseRoundtrip(t *testing.T) {
	clock := NewClock(0x10000)
	b := NewPatchBuilder(clock)

	b.Root(map[string]interface{}{
		"users": []interface{}{
			map[string]interface{}{"name": "Alice", "age": float64(30)},
			map[string]interface{}{"name": "Bob", "age": float64(25)},
		},
		"count": float64(2),
	})

	patch := b.Flush()

	// Apply to model
	m := NewModel(0x20000)
	err := m.Apply(patch)
	if err != nil {
		t.Fatal(err)
	}

	// Serialize model
	data, err := MarshalModelVerbose(m)
	if err != nil {
		t.Fatal(err)
	}

	// Restore from serialization
	restored, err := UnmarshalModelVerbose(data, 0x30000)
	if err != nil {
		t.Fatal(err)
	}

	origView := m.View().(map[string]interface{})
	restView := restored.View().(map[string]interface{})

	if restView["count"] != origView["count"] {
		t.Errorf("count: %v vs %v", restView["count"], origView["count"])
	}
}

// ============================================================
// Patch verbose + compact cross-codec test
// ============================================================

func TestVerboseAndCompactProduceSamePatch(t *testing.T) {
	clock := NewClock(0x10000)
	b := NewPatchBuilder(clock)
	conID := b.Con("test")
	b.SetVal(ZeroID, conID)
	p := b.Flush()

	// Encode and decode via verbose
	verboseData, _ := MarshalPatchVerbose(p)
	fromVerbose, err := UnmarshalPatchVerbose(verboseData)
	if err != nil {
		t.Fatal(err)
	}

	// Encode and decode via compact
	compactData, _ := MarshalPatchCompact(p)
	fromCompact, err := UnmarshalPatchCompact(compactData)
	if err != nil {
		t.Fatal(err)
	}

	// Both should produce the same patch ID
	if fromVerbose.ID != fromCompact.ID {
		t.Errorf("IDs differ: %v vs %v", fromVerbose.ID, fromCompact.ID)
	}
	if len(fromVerbose.Ops) != len(fromCompact.Ops) {
		t.Fatalf("ops count: %d vs %d", len(fromVerbose.Ops), len(fromCompact.Ops))
	}
	for i := range fromVerbose.Ops {
		if fromVerbose.Ops[i].Op != fromCompact.Ops[i].Op {
			t.Errorf("op %d type: %d vs %d", i, fromVerbose.Ops[i].Op, fromCompact.Ops[i].Op)
		}
	}
}
