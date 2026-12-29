package presence

import (
	"errors"
	"math"
	"math/rand"
	"reflect"
	"slices"
	"testing"
	"time"

	crdt "github.com/robertjndw/go-json-crdt"
	"github.com/robertjndw/go-json-crdt/observe"
)

const alice, bob = crdt.MinSessionID, crdt.MinSessionID + 1

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func store(now *time.Time) *Store {
	s := NewStore(10 * time.Second)
	s.now = func() time.Time { return *now }
	return s
}

func TestRoundTrip(t *testing.T) {
	now := time.UnixMilli(1000)
	a, b := store(&now), store(&now)
	doc := crdt.NewDocument(alice)
	id, _, _ := doc.SetRootStr()
	must(doc.StrInsertAt(id, 0, "hello"))
	selection := must(crdt.SelectionAt(doc.Model().Index.Get(id), 4, 1))
	for _, state := range []State{
		{},
		{User: map[string]any{"name": "Alice", "color": 7.0}},
		{Path: observe.Path{}},
		{User: "x", Path: observe.Path{observe.Key("a"), observe.Index(3)}, Selection: &selection},
	} {
		if changed := must(b.Apply(must(a.Set(alice, state)))); !slices.Equal(changed, []uint64{alice}) {
			t.Errorf("changed %v", changed)
		}
		if got := b.Peers()[alice].State; !reflect.DeepEqual(got, state) {
			t.Errorf("got %+v, want %+v", got, state)
		}
	}
	late := store(&now)
	must(late.Apply(must(b.Encode())))
	if !reflect.DeepEqual(late.Peers(), a.Peers()) {
		t.Errorf("newcomer sees %v, want %v", late.Peers(), a.Peers())
	}
}

func TestExpiry(t *testing.T) {
	now := time.UnixMilli(1000)
	a, b := store(&now), store(&now)
	first := must(a.Set(alice, State{User: 1.0}))
	must(b.Apply(first))
	now = now.Add(8 * time.Second)
	must(b.Apply(must(a.Set(alice, State{User: 1.0})))) // sign of life
	now = now.Add(8 * time.Second)
	if gone := b.Prune(); gone != nil || len(b.Peers()) != 1 {
		t.Errorf("too early: %v", gone)
	}
	stale := must(b.Encode())
	now = now.Add(8 * time.Second)
	if len(b.Peers()) != 0 {
		t.Error("expired peer is still visible")
	}
	if gone := b.Prune(); !slices.Equal(gone, []uint64{alice}) {
		t.Errorf("got %v", gone)
	}
	for _, update := range [][]byte{first, stale} {
		if changed := must(b.Apply(update)); changed != nil {
			t.Error("an old message has revived the peer")
		}
	}
	now = now.Add(11 * time.Second)
	if gone := b.Prune(); gone != nil || len(b.peers) != 0 {
		t.Errorf("got %v, %d entries left", gone, len(b.peers))
	}
	// Everybody has forgotten the version, but the peer itself comes back.
	if changed := must(b.Apply(must(store(&now).Set(alice, State{})))); len(changed) != 1 {
		t.Error("peer cannot return")
	}
	must(b.Apply(must(b.Leave(alice))))
	if len(b.Peers()) != 0 {
		t.Error("peer has not left")
	}
}

func TestMessagesInAnyOrder(t *testing.T) {
	now := time.UnixMilli(1000)
	for seed := range int64(200) {
		rng := rand.New(rand.NewSource(seed))
		stores := map[uint64]*Store{alice: store(&now), bob: store(&now)}
		var updates [][]byte
		for i := range 20 {
			id := uint64(alice + rng.Intn(2))
			if rng.Intn(5) == 0 {
				updates = append(updates, must(stores[id].Leave(id)))
			} else {
				updates = append(updates, must(stores[id].Set(id, State{User: float64(i)})))
			}
		}
		updates = append(updates, updates[:5]...)
		for _, s := range stores {
			rng.Shuffle(len(updates), func(i, j int) { updates[i], updates[j] = updates[j], updates[i] })
			for _, u := range updates {
				must(s.Apply(u))
			}
		}
		if a, b := stores[alice].Peers(), stores[bob].Peers(); !reflect.DeepEqual(a, b) {
			t.Fatalf("seed %d: %v and %v", seed, a, b)
		}
	}
}

// What a server accepts from one client has to be readable for all others.
func TestClientCannotPoisonServer(t *testing.T) {
	now := time.UnixMilli(1000)
	const limit int64 = 1<<53 - 1
	for _, bad := range []any{
		[]any{alice, float64(1 << 53), nil}, []any{alice, 1.5, nil}, []any{alice, math.NaN(), nil}, []any{alice, math.Inf(1), nil},
		[]any{alice, limit, nil}, // leaves no room for Leave
		[]any{alice, 1, []any{nil, []any{float64(1 << 53)}, nil}}, []any{alice, 1, []any{nil, []any{0.5}, nil}},
	} {
		if _, err := store(&now).ApplyFrom(alice, must(crdt.MarshalCBOR([]any{bad}))); !errors.Is(err, ErrInvalidUpdate) {
			t.Errorf("%v: got %v", bad, err)
		}
	}

	server, other := store(&now), store(&now)
	last := must(crdt.MarshalCBOR([]any{[]any{alice, limit - 1, []any{"A", []any{limit}, nil}}}))
	must(server.ApplyFrom(alice, last))
	must(other.Apply(must(server.Encode())))
	if len(other.Peers()) != 1 {
		t.Errorf("got %v", other.Peers())
	}
	must(other.Apply(must(server.Leave(alice))))
	if len(other.Peers()) != 0 {
		t.Errorf("got %v", other.Peers())
	}
}

// The order within an update must not matter either.
func TestUpdateWithSeveralVersionsOfOnePeer(t *testing.T) {
	now := time.UnixMilli(1000)
	entry := func(version int, name string) any { return []any{alice, version, []any{name, nil, nil}} }
	for _, update := range [][]any{
		{entry(3, "new"), entry(1, "old"), entry(2, "old")},
		{entry(1, "old"), entry(3, "new")},
		{entry(3, "new"), []any{alice, 2, nil}},
	} {
		s := store(&now)
		if changed := must(s.ApplyFrom(alice, must(crdt.MarshalCBOR(update)))); !slices.Equal(changed, []uint64{alice}) {
			t.Errorf("changed %v", changed)
		}
		if got := s.Peers()[alice].User; got != "new" {
			t.Errorf("%v: got %v", update, got)
		}
		s.mu.Lock()
		if got := s.peers[alice].version; got != 3 {
			t.Errorf("%v: got version %d", update, got)
		}
		s.mu.Unlock()
	}
}

// Nobody can change the content of a store from outside, not even by accident
// while others use it. Fails with the race detector otherwise, too.
func TestStoreOwnsItsStates(t *testing.T) {
	now := time.UnixMilli(1000)
	fresh := func() State {
		return State{
			User:      map[string]any{"name": "Alice", "tags": []any{"a", []byte{1}}},
			Path:      observe.Path{observe.Key("a"), observe.Index(1)},
			Selection: &crdt.Selection{Anchor: crdt.Anchor{NodeID: crdt.NewID(alice, 1)}},
		}
	}
	change := func(s State) {
		user := s.User.(map[string]any)
		user["name"] = "Mallory"
		user["tags"].([]any)[1].([]byte)[0]++
		user["tags"].([]any)[0] = "b"
		s.Path[0] = observe.Key("b")
		s.Selection.Anchor.NodeID.Seq++
	}
	s := store(&now)
	mine := fresh()
	must(s.Set(alice, mine))
	done := make(chan bool)
	go func() {
		for range 100 {
			must(s.Encode())
			change(s.Peers()[alice].State)
		}
		close(done)
	}()
	for range 100 {
		change(mine)
		change(s.Peers()[alice].State)
	}
	<-done
	if got := s.Peers()[alice].State; !reflect.DeepEqual(got, fresh()) {
		t.Errorf("got %+v", got)
	}
}

// A clock that was never set must not use up all versions.
func TestClockBefore1970(t *testing.T) {
	var now time.Time
	s, other := store(&now), store(&now)
	for _, name := range []any{"A", "B"} {
		must(other.ApplyFrom(alice, must(s.Set(alice, State{User: name}))))
		if got := other.Peers()[alice].User; got != name {
			t.Errorf("got %v, want %v", got, name)
		}
	}
}

// Versions stay readable for others, even after the last possible one.
func TestLeaveAtTheLastVersion(t *testing.T) {
	now := time.UnixMilli(1000)
	s := store(&now)
	must(s.Apply(must(crdt.MarshalCBOR([]any{[]any{alice, int64(maxInteger), []any{"A", nil, nil}}}))))
	for range 3 {
		must(store(&now).Apply(must(s.Leave(alice))))
		must(store(&now).Apply(must(s.Set(alice, State{}))))
	}
	now = time.UnixMilli(maxInteger + 5)
	must(store(&now).Apply(must(store(&now).Set(bob, State{}))))
}

func TestHugeSessionID(t *testing.T) {
	now := time.UnixMilli(1000)
	s := store(&now)
	must(store(&now).Apply(must(s.Set(maxInteger, State{}))))
	for _, publish := range []func() ([]byte, error){
		func() ([]byte, error) { return s.Set(maxInteger+1, State{}) },
		func() ([]byte, error) { return s.Leave(maxInteger + 1) },
	} {
		if update, err := publish(); !errors.Is(err, crdt.ErrNotEncodable) || update != nil || len(s.Peers()) != 1 {
			t.Errorf("got %x, %v", update, err)
		}
	}
}

func TestReconnectWithSlowClock(t *testing.T) {
	serverTime := time.UnixMilli(1_000_000)
	clientTime := serverTime.Add(-8 * time.Second)
	server := store(&serverTime)
	must(server.ApplyFrom(alice, must(store(&clientTime).Set(alice, State{}))))
	must(server.Leave(alice))
	clientTime = clientTime.Add(time.Second)
	if changed := must(server.ApplyFrom(alice, must(store(&clientTime).Set(alice, State{})))); len(changed) != 1 {
		t.Errorf("still gone: %v", server.Peers())
	}
}

func TestApplyFrom(t *testing.T) {
	now := time.UnixMilli(1000)
	server := store(&now)
	update := must(store(&now).Set(alice, State{User: "Alice"}))
	if _, err := server.ApplyFrom(bob, update); !errors.Is(err, ErrForeignUpdate) || len(server.Peers()) != 0 {
		t.Errorf("got %v", err)
	}
	if changed := must(server.ApplyFrom(alice, update)); len(changed) != 1 {
		t.Errorf("got %v", changed)
	}
	for _, bad := range []any{nil, 1, []any{1}, []any{[]any{"a", 1, nil}}, []any{[]any{1, -1, nil}}, []any{[]any{1, 1, 5}},
		[]any{[]any{1, 1, []any{nil, 5, nil}}}, []any{[]any{1, 1, []any{nil, []any{nil}, nil}}},
		[]any{[]any{1, 1, []any{nil, nil, []byte{1}}}}, []any{[]any{1, 1, []any{nil, nil, 1}}}} {
		if _, err := server.Apply(must(crdt.MarshalCBOR(bad))); !errors.Is(err, ErrInvalidUpdate) {
			t.Errorf("%v: got %v", bad, err)
		}
	}
	if _, err := server.Apply([]byte{0xff}); err == nil {
		t.Error("garbage accepted")
	}
	if _, err := server.Set(alice, State{User: struct{}{}}); err == nil || server.Peers()[alice].User != "Alice" {
		t.Errorf("got %v, %v", err, server.Peers())
	}
}
