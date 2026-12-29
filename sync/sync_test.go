package sync

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	gosync "sync"
	"testing"
	"time"

	crdt "github.com/robertjndw/go-json-crdt"
	"github.com/robertjndw/go-json-crdt/observe"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

const sid = crdt.MinSessionID

// newServer starts a server with collaborative text fields.
func newServer(fields ...string) (*ServerSession, map[string]crdt.ID) {
	s := must(NewServerSession(crdt.NewServerModel(1), 0))
	ids := map[string]crdt.ID{}
	must(s.Edit(func(tx *crdt.Tx) error {
		root := tx.Obj()
		for _, f := range fields {
			ids[f] = tx.Str()
			tx.SetObj(root, []crdt.ObjEntry{{Key: f, Value: ids[f]}})
		}
		tx.SetVal(crdt.ZeroID, root)
		return nil
	}, nil, nil))
	return s, ids
}

func connect(s *ServerSession, session uint64) *ClientSession {
	m, rev := s.Snapshot()
	return must(NewClientSession(session, m, rev))
}

func text(id crdt.ID, offset, del int, insert string) func(tx *crdt.Tx) error {
	return func(tx *crdt.Tx) error { return tx.StrReplaceRange(id, offset, del, insert) }
}

func (c *ClientSession) mustEdit(fn func(tx *crdt.Tx) error) *crdt.Patch {
	p, _, err := c.Edit(fn)
	return must(p, err)
}

// submitTo submits a patch on behalf of its author.
func submitTo(s *ServerSession, p *crdt.Patch, policy Policy) (Commit, error) {
	author := uint64(sid)
	if p != nil {
		author = p.ID.SessionID
	}
	return s.Submit(author, p, policy, nil)
}

func lock(fields ...string) Policy {
	return func(paths []observe.Path, _ *crdt.Patch) error {
		for _, f := range fields {
			if slices.ContainsFunc(paths, observe.Path{observe.Key(f)}.Overlaps) {
				return fmt.Errorf("%w: %s is locked", ErrRejected, f)
			}
		}
		return nil
	}
}

func length(c *ClientSession, id crdt.ID) int { return c.Model().Index.Get(id).(*crdt.StrNode).Len() }

// A client types into a locked and into an open field. Only the former is lost.
func TestRejectKeepsIndependentEdits(t *testing.T) {
	server, id := newServer("x", "y")
	a, b := connect(server, sid), connect(server, sid+1)

	x1 := a.mustEdit(text(id["x"], 0, 0, "ab"))
	y1 := a.mustEdit(text(id["y"], 0, 0, "one "))
	x2 := a.mustEdit(text(id["x"], 1, 0, "!")) // types on, within x1
	y2 := a.mustEdit(text(id["y"], 4, 0, "two"))

	_, err := submitTo(server, x1, lock("x"))
	if !errors.Is(err, ErrRejected) || !strings.Contains(err.Error(), "x is locked") {
		t.Fatalf("got %v", err)
	}
	c1 := must(submitTo(server, y1, lock("x")))
	if _, err := submitTo(server, x2, lock("x")); !errors.Is(err, ErrRejected) || errors.Is(err, ErrMissingDependency) {
		t.Fatalf("got %v", err)
	}
	c2 := must(submitTo(server, y2, lock("x")))

	must(a.Receive(c2)) // too early, so y2 still counts as pending
	lost := must(a.Reject(x1.ID))
	if !reflect.DeepEqual(lost, []*crdt.Patch{x1, x2}) {
		t.Errorf("lost %v", lost)
	}
	want := map[string]any{"x": "", "y": "one two"}
	if got := a.View(); !reflect.DeepEqual(got, want) {
		t.Errorf("after reject: got %v", got)
	}
	for _, c := range []*ClientSession{a, b} {
		must(c.Receive(c2)) // out of order
		must(c.Receive(c1))
		must(c.Receive(c1)) // duplicate
		if got := c.View(); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(server.View(), want) || len(c.Pending()) != 0 {
			t.Errorf("got %v, server %v, pending %v", got, server.View(), c.Pending())
		}
	}

	// The lock is gone, but a delayed copy of x1 must not come back to life.
	if _, err := submitTo(server, x1, nil); !errors.Is(err, ErrRejected) {
		t.Errorf("got %v", err)
	}
	// New edits do not reuse the IDs of the discarded ones.
	if p := a.mustEdit(text(id["x"], 0, 0, "again")); p.ID.Seq < y2.EndID().Seq {
		t.Errorf("reused %v", p.ID)
	} else {
		must(b.Receive(must(submitTo(server, p, nil))))
	}
	if got := b.View().(map[string]any)["x"]; got != "again" {
		t.Errorf("got %v", got)
	}
}

// The deleted span starts in confirmed text and ends in rejected text.
func TestRejectDropsDeleteThatReachesIntoRejectedText(t *testing.T) {
	server, id := newServer("x")
	a := connect(server, sid)
	must(a.Receive(must(submitTo(server, a.mustEdit(text(id["x"], 0, 0, "ab")), nil))))
	typed := a.mustEdit(text(id["x"], 2, 0, "cd"))
	del := a.mustEdit(text(id["x"], 1, 2, ""))
	if len(del.Ops[0].Spans) != 1 {
		t.Fatalf("expected a single span, got %v", del.Ops[0].Spans)
	}
	if lost := must(a.Reject(typed.ID)); len(lost) != 2 || !reflect.DeepEqual(a.View(), server.View()) {
		t.Errorf("lost %d patches, view %v", len(lost), a.View())
	}
}

func TestReceiveReportsRemoteChangesOnly(t *testing.T) {
	server, id := newServer("x")
	a, b := connect(server, sid), connect(server, sid+1)
	pa := a.mustEdit(text(id["x"], 0, 0, "world"))
	pb := b.mustEdit(text(id["x"], 0, 0, "hello "))
	ca, cb := must(submitTo(server, pa, nil)), must(submitTo(server, pb, nil))

	if events := must(a.Receive(ca)); len(events) != 0 {
		t.Errorf("own patch: got %+v", events)
	}
	events := must(a.Receive(cb))
	if len(events) != 1 || events[0].Text != "hello " || events[0].Path.String() != "/x" {
		t.Errorf("remote patch: got %+v", events)
	}
}

func TestSubmitIsIdempotent(t *testing.T) {
	server, id := newServer("x")
	p := connect(server, sid).mustEdit(text(id["x"], 0, 0, "a"))
	first, again := must(submitTo(server, p, nil)), must(submitTo(server, p, lock("x")))
	if first != again {
		t.Errorf("got %v and %v", first, again)
	}
}

// state captures everything that a failed call must not change.
func state(s *ServerSession) string {
	m, rev := s.Snapshot()
	return fmt.Sprintf("%d %d %s", rev, len(s.decided), must(crdt.MarshalModelVerbose(m)))
}

func TestServerEditPolicy(t *testing.T) {
	server, id := newServer("x")
	edit := text(id["x"], 0, 0, "a")
	before := state(server)
	for range 2 {
		if _, err := server.Edit(edit, lock("x"), nil); !errors.Is(err, ErrRejected) {
			t.Fatalf("locked: got %v", err)
		}
	}
	if state(server) != before {
		t.Error("a refused edit changed the session")
	}

	// The lock is released. The refused edit had the same ID; that must not matter.
	if c := must(server.Edit(edit, lock("other"), nil)); c.Rev != 2 || c.Patch.ID.SessionID != crdt.SessionServer {
		t.Errorf("got %+v", c)
	}
	must(server.Edit(edit, nil, nil)) // bypasses the policy
	if got := server.View().(map[string]any)["x"]; got != "aa" {
		t.Errorf("got %v", got)
	}

	persist := func(Commit) error { t.Error("nothing to persist"); return nil }
	if c := must(server.Edit(func(*crdt.Tx) error { return nil }, nil, persist)); c.Rev != 3 || c.Patch != nil {
		t.Errorf("empty edit: got %+v", c)
	}
}

func TestTransientErrorsAreRetryable(t *testing.T) {
	outage := errors.New("database unreachable")
	var stored []Commit
	failPolicy := func([]observe.Path, *crdt.Patch) error { return outage }
	failPersist := func(Commit) error { return outage }
	failRejected := func(Commit) error { return ErrRejected } // storage cannot reject
	store := func(c Commit) error { stored = append(stored, c); return nil }

	server, id := newServer("x")
	client := connect(server, sid)
	p := client.mustEdit(text(id["x"], 0, 0, "a"))
	submit := func(policy Policy, persist Persist) (Commit, error) {
		return server.Submit(sid, p, policy, persist)
	}
	edit := func(policy Policy, persist Persist) (Commit, error) {
		return server.Edit(text(id["x"], 0, 0, "b"), policy, persist)
	}
	for name, call := range map[string]func(Policy, Persist) (Commit, error){"Submit": submit, "Edit": edit} {
		before := state(server)
		for reason, args := range map[string]struct {
			Policy
			Persist
		}{"policy": {failPolicy, store}, "persist": {nil, failPersist}, "persist with the wrong error": {nil, failRejected}} {
			c, err := call(args.Policy, args.Persist)
			if err == nil || reason != "persist with the wrong error" && !errors.Is(err, outage) || errors.Is(err, ErrRejected) || c != (Commit{}) {
				t.Errorf("%s, %s fails: got %+v, %v", name, reason, c, err)
			}
		}
		if state(server) != before || len(stored) != 0 {
			t.Errorf("%s: a failure changed the session", name)
		}

		_, rev := server.Snapshot()
		c := must(call(nil, func(c Commit) error {
			// Not visible yet: the caller can still fail.
			if server.rev != rev || c.Rev != rev+1 {
				t.Errorf("%s: revision %d while persisting %d", name, server.rev, c.Rev)
			}
			return store(c)
		}))
		if len(stored) != 1 || stored[0] != c {
			t.Errorf("%s: stored %v, committed %v", name, stored, c)
		}
		stored = nil
		must(client.Receive(c))
	}
	if !reflect.DeepEqual(client.View(), server.View()) || len(client.Pending()) != 0 {
		t.Errorf("client %v, server %v", client.View(), server.View())
	}

	// A resent patch is not stored a second time.
	must(submit(failPolicy, failPersist))
}

// Follow-ups to a rejected edit, while others work and the lock is released.
func TestRejectRace(t *testing.T) {
	server, id := newServer("x", "y")
	must(server.Edit(text(id["x"], 0, 0, "base"), nil, nil))
	a, b := connect(server, sid), connect(server, sid+1)

	x1 := a.mustEdit(text(id["x"], 4, 0, " one"))
	y1 := a.mustEdit(text(id["y"], 0, 0, "a1 "))
	x2 := a.mustEdit(text(id["x"], 8, 0, " two")) // continues x1
	x3 := a.mustEdit(text(id["x"], 0, 0, "> "))   // same field, but independent
	y2 := a.mustEdit(text(id["y"], 3, 0, "a2 "))
	other := b.mustEdit(text(id["y"], 0, 0, "b1 "))

	var commits []Commit
	accept := func(p *crdt.Patch, policy Policy) { commits = append(commits, must(submitTo(server, p, policy))) }
	if _, err := submitTo(server, x1, lock("x")); !errors.Is(err, ErrRejected) {
		t.Fatalf("x1: got %v", err)
	}
	accept(other, lock("x"))
	accept(y1, lock("x"))
	// The lock is gone before the client learns of the rejection.
	if _, err := submitTo(server, x2, nil); !errors.Is(err, ErrRejected) {
		t.Fatalf("x2: got %v", err)
	}
	accept(x3, nil)
	must(a.Receive(commits[0]))
	y3 := a.mustEdit(text(id["y"], 0, 0, "! ")) // typed while the rejection is under way

	if lost := must(a.Reject(x1.ID)); !reflect.DeepEqual(lost, []*crdt.Patch{x1, x2}) {
		t.Errorf("lost %v", lost)
	}
	if got := a.View().(map[string]any)["x"]; got != "> base" {
		t.Errorf("after the rejection: %q", got)
	}
	accept(y2, nil)
	accept(y3, nil)
	for _, c := range []*ClientSession{a, b} {
		for _, commit := range commits {
			must(c.Receive(commit))
		}
		if !reflect.DeepEqual(c.View(), server.View()) || len(c.Pending()) != 0 {
			t.Errorf("got %v, server %v, pending %d", c.View(), server.View(), len(c.Pending()))
		}
	}
	view := server.View().(map[string]any)
	if view["x"] != "> base" {
		t.Errorf("x is %q", view["x"])
	}
	for _, want := range []string{"a1 a2 ", "b1 ", "! "} {
		if !strings.Contains(view["y"].(string), want) {
			t.Errorf("y is %q, without %q", view["y"], want)
		}
	}
}

// Sequence numbers are easy to predict.
func TestForgedPatchDoesNotBlockItsVictim(t *testing.T) {
	server, id := newServer("x")
	p := connect(server, sid).mustEdit(text(id["x"], 0, 0, "honest"))
	forged := crdt.NewPatch(p.ID, []crdt.Operation{crdt.NopOp(1)})
	if _, err := server.Submit(sid+1, forged, nil, nil); !errors.Is(err, ErrRejected) {
		t.Errorf("forged: got %v", err)
	}
	if _, err := server.Submit(sid, p, nil, nil); err != nil {
		t.Errorf("honest: got %v", err)
	}
}

// A node is created, a snapshot is taken, and then the node is linked.
func TestSnapshotKeepsNodesInUse(t *testing.T) {
	server, _ := newServer("x")
	a := connect(server, sid)
	var note crdt.ID
	must(submitTo(server, a.mustEdit(func(tx *crdt.Tx) error {
		note = tx.Str()
		tx.InsStr(note, note, "hello")
		return nil
	}), nil))

	m, rev := server.Snapshot()
	raw := must(crdt.MarshalModelVerbose(m))
	decode := func() *crdt.Model { return must(crdt.UnmarshalModelVerbose(raw, crdt.SessionServer)) }
	restarted := must(NewServerSession(decode(), rev))
	b := must(NewClientSession(sid+1, decode(), rev))

	root := m.Root.Value
	link := a.mustEdit(func(tx *crdt.Tx) error {
		tx.SetObj(root, []crdt.ObjEntry{{Key: "note", Value: note}})
		return nil
	})
	want := map[string]any{"x": "", "note": "hello"}
	must(b.Receive(must(submitTo(restarted, link, lock("x")))))
	if !reflect.DeepEqual(b.View(), want) || !reflect.DeepEqual(restarted.View(), want) {
		t.Errorf("client %v, server %v, want %v", b.View(), restarted.View(), want)
	}
}

func TestSubmitRejectsMalformedPatches(t *testing.T) {
	_, id := newServer("x")
	op := func() []crdt.Operation { return []crdt.Operation{crdt.InsStrOp(id["x"], id["x"], "a")} }
	badID := crdt.NewPatch(crdt.NewID(sid, 100), append(op(), op()...))
	badID.Ops[1].ID.Seq++
	deepMeta := crdt.NewPatch(crdt.NewID(sid, 100), op())
	deepMeta.Meta = map[string]any{"a": nested(maxNesting)}
	con := func(v any) *crdt.Patch {
		return crdt.NewPatch(crdt.NewID(sid, 100), []crdt.Operation{crdt.NewConOp(v)})
	}
	nanMeta := crdt.NewPatch(crdt.NewID(sid, 100), op())
	nanMeta.Meta = []any{math.NaN()}
	cases := map[string]*crdt.Patch{
		"NaN":                    con(math.NaN()),
		"nested infinity":        con(map[string]any{"a": []any{float32(math.Inf(-1))}}),
		"NaN metadata":           nanMeta,
		"timestamp far ahead":    con(crdt.NewID(sid, 1<<33)),
		"timestamp huge session": con(crdt.NewID(1<<53, 1)),
		"nil":                    nil,
		"empty":                  {ID: crdt.NewID(sid, 100)},
		"server session":         crdt.NewPatch(crdt.NewID(crdt.SessionServer, 100), op()),
		"system session":         crdt.NewPatch(crdt.NewID(crdt.SessionSystem, 100), op()),
		"huge session":           crdt.NewPatch(crdt.NewID(1<<53, 100), op()),
		"exhausts clock":         crdt.NewPatch(crdt.NewID(sid, 1<<52), op()),
		"endless nop":            crdt.NewPatch(crdt.NewID(sid, 100), slices.Repeat([]crdt.Operation{crdt.NopOp(math.MaxInt)}, 3)), // more than maxLead even on 32-bit platforms
		"too many ops":           crdt.NewPatch(crdt.NewID(sid, 100), slices.Repeat([]crdt.Operation{crdt.InsStrOp(id["x"], id["x"], "")}, maxOps+1)),
		"too many spans": crdt.NewPatch(crdt.NewID(sid, 100), slices.Repeat([]crdt.Operation{
			crdt.DelOp(id["x"], make([]crdt.IDSpan, maxItems/2))}, 3)),
		"too many entries": crdt.NewPatch(crdt.NewID(sid, 100), []crdt.Operation{crdt.InsObjOp(id["x"], make([]crdt.ObjEntry, maxItems+1))}),
		"too many elements": crdt.NewPatch(crdt.NewID(sid, 100), []crdt.Operation{
			crdt.NewArrOp(), crdt.InsArrOp(crdt.NewID(sid, 100), crdt.NewID(sid, 100), slices.Repeat([]crdt.ID{id["x"]}, maxItems+1))}),
		"huge span":          crdt.NewPatch(crdt.NewID(sid, 100), []crdt.Operation{crdt.DelOp(id["x"], []crdt.IDSpan{{ID: crdt.NewID(sid+1, 1), Length: math.MaxInt}})}),
		"span after the end": crdt.NewPatch(crdt.NewID(sid, 100), []crdt.Operation{crdt.DelOp(id["x"], []crdt.IDSpan{{ID: crdt.NewID(sid+1, 1<<53), Length: 1}})}),
		"negative span":      crdt.NewPatch(crdt.NewID(sid, 100), []crdt.Operation{crdt.DelOp(id["x"], []crdt.IDSpan{{ID: crdt.NewID(sid+1, 1), Length: -1}})}),
		"deep constant":      crdt.NewPatch(crdt.NewID(sid, 100), []crdt.Operation{{Op: crdt.OpNewCon, ID: crdt.NewID(sid, 100), Value: nested(maxNesting + 1)}}),
		"deep metadata":      deepMeta,
		"inconsistent ID":    badID,
		"unknown opcode":     crdt.NewPatch(crdt.NewID(sid, 100), []crdt.Operation{{Op: 42, Node: id["x"]}}),
	}
	if math.MaxInt < maxLead {
		delete(cases, "huge span") // an int is too small for it
	}
	for name, p := range cases {
		server, _ := newServer("x") // a fresh one: decisions are remembered by patch ID
		if _, err := submitTo(server, p, nil); !errors.Is(err, ErrRejected) {
			t.Errorf("%s: got %v", name, err)
		}
		if m, rev := server.Snapshot(); rev != 1 || m.Clock.Seq > 10 {
			t.Errorf("%s: server changed: rev %d, clock %d", name, rev, m.Clock.Seq)
		}
	}
	if _, err := NewServerSession(crdt.NewModel(sid), 0); err == nil {
		t.Error("a client's model must be refused")
	}
}

func nested(levels int) (v any) {
	for range levels {
		v = []any{v}
	}
	return v
}

func TestNestedConstants(t *testing.T) {
	server, _ := newServer("x")
	p := crdt.NewPatch(crdt.NewID(sid, 100), []crdt.Operation{{Op: crdt.OpNewCon, Value: nested(maxNesting)}})
	must(server.Submit(sid, p, nil, nil))
}

// Three clients edit the same text at the same time, over a network that delays,
// reorders, duplicates and loses messages, while the server locks and unlocks a
// field.
func TestSimulatedNetwork(t *testing.T) {
	rejected := 0
	for seed := int64(0); seed < 150; seed++ {
		rng := rand.New(rand.NewSource(seed))
		server, id := newServer("shared", "x", "y")
		var clients []*ClientSession
		for i := range uint64(3) {
			clients = append(clients, connect(server, sid+i))
		}
		var network []func() // messages in transit
		send := func(msg func()) {
			for n := []int{1, 1, 1, 1, 2, 3}[rng.Intn(6)]; n > 0; n-- {
				network = append(network, msg)
			}
		}
		locked := false
		dropped := map[crdt.ID]bool{}
		stored, storedRev := server.Snapshot() // replica that only sees persisted commits
		outage := errors.New("outage")
		persist := func(c Commit) error {
			if rng.Intn(10) == 0 {
				return outage
			}
			if c.Rev != storedRev+1 {
				t.Fatalf("seed %d: persisted %d after %d", seed, c.Rev, storedRev)
			}
			storedRev = c.Rev
			return stored.Apply(c.Patch)
		}

		var submit func(c *ClientSession, p *crdt.Patch)
		submit = func(c *ClientSession, p *crdt.Patch) {
			if rng.Intn(10) == 0 {
				return // lost
			}
			send(func() {
				var policy Policy
				if locked {
					policy = lock("x")
				}
				commit, err := server.Submit(p.ID.SessionID, p, policy, persist)
				switch {
				case err == nil:
					for _, to := range clients {
						send(func() { must(to.Receive(commit)) })
					}
				case errors.Is(err, ErrRejected):
					send(func() {
						for _, l := range must(c.Reject(p.ID)) {
							dropped[l.ID] = true
						}
					})
				case !errors.Is(err, ErrMissingDependency) && !errors.Is(err, outage):
					t.Fatalf("seed %d: %v", seed, err)
				}
			})
		}
		deliver := func() {
			i := rng.Intn(len(network))
			msg := network[i]
			network = slices.Delete(network, i, i+1)
			msg()
		}

		type marked struct {
			patch *crdt.Patch
			field string
			mark  string
		}
		var marks []marked
		for step := 0; step < 150; step++ {
			switch c := clients[rng.Intn(3)]; rng.Intn(8) {
			case 0, 1: // anything goes in the shared text
				at := rng.Intn(length(c, id["shared"]) + 1)
				del := rng.Intn(min(3, length(c, id["shared"])-at) + 1)
				if p := c.mustEdit(text(id["shared"], at, del, []string{"", "a", "bc"}[rng.Intn(3)])); p != nil {
					submit(c, p)
				}
			case 2, 3: // recognizable additions to the end of x or y
				field := []string{"x", "y"}[rng.Intn(2)]
				mark := fmt.Sprintf("<%d>", step)
				p := c.mustEdit(text(id[field], length(c, id[field]), 0, mark))
				marks = append(marks, marked{p, field, mark})
				submit(c, p)
			case 4:
				locked = rng.Intn(2) == 0
			default:
				if len(network) > 0 {
					deliver()
				}
			}
		}

		// Let everything settle. Clients keep sending what has no answer yet.
		for round := 0; ; round++ {
			for len(network) > 0 {
				deliver()
			}
			busy := false
			for _, c := range clients {
				for _, p := range c.Pending() {
					busy = true
					submit(c, p)
				}
			}
			if !busy {
				break
			}
			if round > 200 {
				t.Fatalf("seed %d: does not settle", seed)
			}
		}

		want := server.View()
		_, rev := server.Snapshot()
		if !reflect.DeepEqual(stored.View(), want) || storedRev != rev {
			t.Fatalf("seed %d: the persisted commits do not lead to the server's state", seed)
		}
		for i, c := range clients {
			if got := c.View(); !reflect.DeepEqual(got, want) || c.Rev() != rev {
				t.Fatalf("seed %d: client %d at %d has\n%v, server at %d has\n%v", seed, i, c.Rev(), got, rev, want)
			}
		}
		for _, m := range marks {
			present := strings.Contains(want.(map[string]any)[m.field].(string), m.mark)
			if dropped[m.patch.ID] == present {
				t.Fatalf("seed %d: %s in %s: dropped %v, present %v", seed, m.mark, m.field, !present, present)
			}
			if dropped[m.patch.ID] {
				rejected++
				if m.field == "y" {
					t.Fatalf("seed %d: lost an edit to the open field", seed)
				}
			}
		}
	}
	if rejected < 100 {
		t.Errorf("only %d edits were rejected; the test lost its bite", rejected)
	}
}

func TestResync(t *testing.T) {
	server, id := newServer("x")
	a, b := connect(server, sid), connect(server, sid+1)
	mine := a.mustEdit(text(id["x"], 0, 0, "mine"))
	must(submitTo(server, b.mustEdit(text(id["x"], 0, 0, "missed ")), nil)) // never reaches a
	next := must(submitTo(server, b.mustEdit(text(id["x"], 0, 0, "x")), nil))

	if events := must(a.Receive(next)); len(events) != 0 || a.Rev() != 1 {
		t.Fatalf("got %+v at %d", events, a.Rev())
	}
	if err := a.Resync(server.Snapshot()); err != nil {
		t.Fatal(err)
	}
	if len(a.Pending()) != 1 || a.Rev() != 3 {
		t.Errorf("pending %v at %d", a.Pending(), a.Rev())
	}
	must(a.Receive(must(submitTo(server, mine, nil))))
	if !reflect.DeepEqual(a.View(), server.View()) || len(a.Pending()) != 0 {
		t.Errorf("got %v, want %v", a.View(), server.View())
	}
}

// A few hundred bytes whose view would have 2^40 entries.
func TestViewBombsAreRefused(t *testing.T) {
	doc := crdt.NewDocument(sid)
	must(doc.Transaction(func(tx *crdt.Tx) error {
		node := tx.Obj()
		tx.SetVal(crdt.ZeroID, node)
		for range 40 {
			next := tx.Obj()
			tx.SetObj(node, []crdt.ObjEntry{{Key: "a", Value: next}, {Key: "b", Value: next}})
			node = next
		}
		return nil
	}))
	for _, codec := range []crdt.ModelCodec{crdt.SpecBinaryModelCodec{}, crdt.SpecCompactModelCodec{}, crdt.VerboseJSONModelCodec{}} {
		bomb := func() *crdt.Model {
			return must(codec.Decode(must(codec.Encode(doc.Model())), crdt.SessionServer))
		}
		if _, err := NewServerSession(bomb(), 1); !errors.Is(err, observe.ErrTooComplex) {
			t.Errorf("%T: server: got %v", codec, err)
		}
		if _, err := NewClientSession(sid+1, bomb(), 1); !errors.Is(err, observe.ErrTooComplex) {
			t.Errorf("%T: client: got %v", codec, err)
		}
		server, id := newServer("x")
		c := connect(server, sid+1)
		p := c.mustEdit(text(id["x"], 0, 0, "unsent"))
		before, rev := c.View(), c.Rev()
		if err := c.Resync(bomb(), rev+1); !errors.Is(err, observe.ErrTooComplex) {
			t.Errorf("%T: resync: got %v", codec, err)
		}
		if !reflect.DeepEqual(c.View(), before) || c.Rev() != rev || len(c.Pending()) != 1 {
			t.Errorf("%T: failed resync changed the client: %v at %d", codec, c.View(), c.Rev())
		}
		must(c.Receive(must(submitTo(server, p, nil))))
	}
}

// The snapshot was requested because of a gap that has closed by itself.
func TestResyncIgnoresOldSnapshot(t *testing.T) {
	server, id := newServer("x")
	a, b := connect(server, sid), connect(server, sid+1)
	c1 := must(submitTo(server, b.mustEdit(text(id["x"], 0, 0, "1")), nil))
	old, rev := server.Snapshot()
	c2 := must(submitTo(server, a.mustEdit(text(id["x"], 0, 0, "mine")), nil))
	must(a.Receive(c2))
	must(a.Receive(c1))
	if err := a.Resync(old, rev); err != nil {
		t.Fatal(err)
	}
	must(a.Receive(must(submitTo(server, b.mustEdit(text(id["x"], 0, 0, "2")), nil))))
	if !reflect.DeepEqual(a.View(), server.View()) {
		t.Errorf("got %v, want %v", a.View(), server.View())
	}
}

func TestConcurrentSubmit(t *testing.T) {
	server, id := newServer("x")
	var wg gosync.WaitGroup
	for i := range uint64(8) {
		c := connect(server, sid+i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				must(submitTo(server, c.mustEdit(text(id["x"], 0, 0, "a")), nil))
				server.View()
			}
		}()
	}
	wg.Wait()
	if _, rev := server.Snapshot(); rev != 161 || len(server.View().(map[string]any)["x"].(string)) != 160 {
		t.Errorf("rev %d, %v", rev, server.View())
	}
}

// Backs the design decision in the package documentation: when a server re-issues
// IDs, patches that are already in flight no longer fit.
func TestRewritingIDsBreaksPatchesInFlight(t *testing.T) {
	doc := crdt.NewDocument(sid)
	strID, p1, _ := doc.SetRootStr()
	p2 := must(doc.StrInsertAt(strID, 0, "abc"))
	p3 := must(doc.StrDeleteRange(strID, 1, 1))

	server := crdt.NewServerModel(1000)
	translate := map[crdt.ID]crdt.ID{}
	reissue := func(p *crdt.Patch) *crdt.Patch {
		for i := uint64(0); i < uint64(p.TotalSpan()); i++ {
			translate[p.ID.Tick(i)] = server.Clock.Next()
		}
		return p.RewriteTime(func(id crdt.ID) crdt.ID {
			if to, ok := translate[id]; ok {
				return to
			}
			return id
		})
	}
	first := reissue(p1)
	if err := server.Apply(first); err != nil {
		t.Fatal(err)
	}
	if err := CheckDependencies(server, p2); !errors.Is(err, ErrMissingDependency) {
		t.Errorf("p2 refers to an ID that the server has replaced: got %v", err)
	}
	// It takes a table with every ID ever issued by a client to repair them.
	for _, p := range []*crdt.Patch{p2, p3} {
		if err := server.Apply(reissue(p)); err != nil {
			t.Fatal(err)
		}
	}
	if server.View() != doc.View() || server.View() != "ac" {
		t.Errorf("got %v, want %v", server.View(), doc.View())
	}
}

func TestCausalBuffer(t *testing.T) {
	author := crdt.NewDocument(sid)
	strID, p1, _ := author.SetRootStr()
	patches := []*crdt.Patch{
		p1,
		must(author.StrInsertAt(strID, 0, "abc")),
		must(author.StrInsertAt(strID, 1, "X")),
		must(author.StrDeleteRange(strID, 0, 3)),
		must(author.Transaction(func(tx *crdt.Tx) error { tx.Root(map[string]any{"a": []any{1, 2}}); return nil })),
	}
	for seed := int64(0); seed < 50; seed++ {
		m := crdt.NewModel(sid + 1)
		b := NewCausalBuffer(m, nil)
		n := 0
		for _, i := range rand.New(rand.NewSource(seed)).Perm(len(patches)) {
			n += len(must(b.Apply(patches[i])))
			b.Apply(patches[i]) // duplicates are harmless
		}
		if b.Held() != 0 || n < len(patches) || !reflect.DeepEqual(m.View(), author.View()) {
			t.Fatalf("seed %d: held %d, applied %d, got %v", seed, b.Held(), n, m.View())
		}
	}

	b := NewCausalBuffer(crdt.NewModel(sid+1), nil)
	b.Limit = 1
	must(b.Apply(patches[1]))
	if _, err := b.Apply(patches[2]); !errors.Is(err, ErrBufferFull) {
		t.Errorf("got %v", err)
	}
	b.Strict = true
	if _, err := b.Apply(patches[3]); !errors.Is(err, ErrMissingDependency) {
		t.Errorf("got %v", err)
	}
}

func TestCheckDependencies(t *testing.T) {
	doc := crdt.NewDocument(sid)
	strID, _, _ := doc.SetRootStr()
	first := must(doc.StrInsertAt(strID, 0, "abc")).ID
	missing := crdt.NewID(sid+9, 50)
	for name, tc := range map[string]struct {
		op crdt.Operation
		ok bool
	}{
		"known ref":       {crdt.InsStrOp(strID, first.Tick(2), "x"), true},
		"unknown ref":     {crdt.InsStrOp(strID, first.Tick(3), "x"), false},
		"unknown node":    {crdt.InsStrOp(missing, missing, "x"), false},
		"known span":      {crdt.DelOp(strID, []crdt.IDSpan{{ID: first, Length: 3}}), true},
		"span too long":   {crdt.DelOp(strID, []crdt.IDSpan{{ID: first, Length: 4}}), false},
		"unknown value":   {crdt.InsValOp(crdt.ZeroID, missing), false},
		"unknown element": {crdt.InsArrOp(strID, strID, []crdt.ID{missing}), false},
		"unknown entry":   {crdt.InsObjOp(strID, []crdt.ObjEntry{{Key: "a", Value: missing}}), false},
		"unknown update":  {crdt.UpdArrOp(strID, first, missing), false},
		"nop":             {crdt.NopOp(3), true},
	} {
		err := CheckDependencies(doc.Model(), crdt.NewPatch(crdt.NewID(sid+1, 100), []crdt.Operation{tc.op}))
		if tc.ok != (err == nil) || !tc.ok && !errors.Is(err, ErrMissingDependency) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// A patch that has been applied already inserts elements that exist. They must not
// be counted twice, and so make up for others that are missing.
func TestCheckDependenciesCountsElementsOnce(t *testing.T) {
	doc := crdt.NewDocument(sid)
	strID, _, _ := doc.SetRootStr()
	insert := crdt.InsStrOp(strID, strID, "abc")
	id := crdt.NewID(sid+1, 100)
	if err := doc.ApplyPatch(crdt.NewPatch(id, []crdt.Operation{insert})); err != nil {
		t.Fatal(err)
	}
	own, missing := crdt.IDSpan{ID: id, Length: 3}, crdt.IDSpan{ID: crdt.NewID(sid+2, 50), Length: 3}
	for range 6 { // later lookups in the same node work differently
		p := crdt.NewPatch(id, []crdt.Operation{insert})
		for range 5 {
			p = crdt.NewPatch(id, append(p.Ops, crdt.DelOp(strID, []crdt.IDSpan{own})))
		}
		if err := CheckDependencies(doc.Model(), p); err != nil {
			t.Errorf("got %v", err)
		}
	}
	for _, spans := range [][]crdt.IDSpan{
		{own, missing},
		{{ID: id, Length: 6}},                    // starts with what exists
		{{ID: crdt.NewID(sid+1, 97), Length: 6}}, // ends with it
		{{ID: crdt.NewID(sid+1, 98), Length: 7}}, // around it
		{{ID: missing.ID, Length: math.MaxInt}, {ID: missing.ID.Tick(1 << 63), Length: math.MaxInt}, own}, // overflows
	} {
		for repeat := range 6 {
			ops := []crdt.Operation{insert}
			for range repeat {
				ops = append(ops, crdt.DelOp(strID, []crdt.IDSpan{own}))
			}
			p := crdt.NewPatch(id, append(ops, crdt.DelOp(strID, spans)))
			if err := CheckDependencies(doc.Model(), p); !errors.Is(err, ErrMissingDependency) {
				t.Errorf("%v after %d deletes: got %v", spans, repeat, err)
			}
		}
	}
}

// An unknown operation will never be valid, so waiting for its dependencies or
// remembering a decision about it would be wrong.
func TestUnknownOperations(t *testing.T) {
	for _, op := range []crdt.OpType{-1, 7, 8, 18, 1000} {
		server, _ := newServer("x")
		bad := crdt.NewPatch(crdt.NewID(sid, 100), []crdt.Operation{{Op: op, Node: crdt.NewID(sid+5, 5)}})
		if _, err := submitTo(server, bad, nil); !errors.Is(err, ErrRejected) || !errors.Is(err, ErrInvalidPatch) {
			t.Errorf("%d: got %v", op, err)
		}
		if len(server.decided) != 0 {
			t.Errorf("%d: remembered %v", op, server.decided)
		}
		if err := CheckDependencies(server.doc.Model(), bad); !errors.Is(err, ErrInvalidPatch) || errors.Is(err, ErrMissingDependency) {
			t.Errorf("%d: got %v", op, err)
		}
		b := NewCausalBuffer(crdt.NewModel(sid+1), nil)
		if _, err := b.Apply(bad); !errors.Is(err, ErrInvalidPatch) || b.Held() != 0 {
			t.Errorf("%d: got %v, holds %d", op, err, b.Held())
		}
	}
}

// The limits for patches are useless if checking one takes quadratic time.
func TestCheckDependenciesOfManyOperations(t *testing.T) {
	doc := crdt.NewDocument(sid)
	strID, _, _ := doc.SetRootStr()
	for i := range 5000 {
		must(doc.StrInsertAt(strID, i/2, "x"))
	}
	first := doc.Model().Index.Get(strID).(*crdt.StrNode).Chunks[0].ID
	for name, ref := range map[string]crdt.ID{"own": crdt.NewID(sid+1, 100_000), "existing": first} {
		ops := []crdt.Operation{crdt.InsStrOp(strID, strID, "a")}
		for len(ops) < maxOps {
			ops = append(ops, crdt.InsStrOp(strID, ref, "a"))
		}
		start := time.Now()
		if err := CheckDependencies(doc.Model(), crdt.NewPatch(crdt.NewID(sid+1, 100_000), ops)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if took := time.Since(start); took > time.Second { // about 10 ms
			t.Errorf("%s: took %v", name, took)
		}
	}
}

// Deleting all of a text that was written in many places at once.
func BenchmarkCheckManySpans(b *testing.B) {
	doc := crdt.NewDocument(sid)
	strID, _, _ := doc.SetRootStr()
	rng := rand.New(rand.NewSource(1))
	for i := range 30000 {
		must(doc.StrInsertAt(strID, rng.Intn(i+1), "x"))
	}
	p := crdt.NewPatch(crdt.NewID(sid+1, 1<<20), []crdt.Operation{crdt.DelOp(strID, nil)})
	for _, c := range doc.Model().Index.Get(strID).(*crdt.StrNode).Chunks {
		p.Ops[0].Spans = append(p.Ops[0].Spans, crdt.IDSpan{ID: c.ID, Length: c.Span})
	}
	b.ResetTimer()
	for range b.N {
		if err := CheckDependencies(doc.Model(), p); err != nil {
			b.Fatal(err)
		}
	}
}

func TestRebaseBatch(t *testing.T) {
	base := crdt.NewDocument(sid)
	strID, _, _ := base.SetRootStr()
	must(base.StrInsertAt(strID, 0, "base"))

	offline := base.Fork(sid + 1)
	must(offline.StrInsertAt(strID, 4, "!")) // delivered before the others were made
	var batch []*crdt.Patch
	target := crdt.NewDocumentFromModel(offline.Model().Clone())
	for _, edit := range []func() (*crdt.Patch, error){
		func() (*crdt.Patch, error) { return offline.StrInsertAt(strID, 5, " one") },
		func() (*crdt.Patch, error) { return offline.StrInsertAt(strID, 9, " two") },
		func() (*crdt.Patch, error) { return offline.StrDeleteRange(strID, 4, 2) }, // spans "!" and " one"
	} {
		batch = append(batch, must(edit()))
	}

	moved := RebaseBatch(batch, 5000)
	for i, p := range moved {
		if err := CheckDependencies(target.Model(), p); err != nil {
			t.Fatalf("patch %d: %v", i, err)
		}
		target.ApplyPatch(p)
	}
	if target.View() != offline.View() || target.View() != "baseone two" {
		t.Errorf("got %q, want %q", target.View(), offline.View())
	}
	if moved[0].ID.Seq != 5000 || moved[1].ID != moved[0].EndID() || moved[2].ID != moved[1].EndID() {
		t.Errorf("got %v, %v, %v", moved[0].ID, moved[1].ID, moved[2].ID)
	}
}

func TestResubmitAfterRestart(t *testing.T) {
	server, id := newServer("x")
	a := connect(server, sid)
	p := a.mustEdit(text(id["x"], 0, 0, "ab"))
	c := must(submitTo(server, p, nil)) // the author does not hear of it
	m, rev := server.Snapshot()

	restarted := must(NewServerSession(m, rev, c))
	if again, err := submitTo(restarted, p, lock("x")); err != nil || again.Rev != c.Rev {
		t.Errorf("got revision %d, %v", again.Rev, err)
	}
	if _, now := restarted.Snapshot(); now != rev {
		t.Errorf("committed again as %d", now)
	}
	if _, err := NewServerSession(crdt.NewServerModel(1), rev-1, c); err == nil {
		t.Error("accepted a commit that the document cannot contain")
	}
}

func TestPatchesOnRejectedOnesAreRejected(t *testing.T) {
	server, id := newServer("x", "y")
	a := connect(server, sid)
	x1 := a.mustEdit(text(id["x"], 0, 0, "ab"))
	x2 := a.mustEdit(text(id["x"], 1, 0, "c"))
	x3 := a.mustEdit(text(id["x"], 1, 1, "")) // deletes what x2 has inserted
	y := a.mustEdit(text(id["y"], 0, 0, "y"))
	if _, err := submitTo(server, x3, nil); !errors.Is(err, ErrMissingDependency) {
		t.Errorf("too early: got %v", err)
	}
	submitTo(server, x1, lock("x"))
	for i, p := range []*crdt.Patch{x2, x3} { // in the meantime, the lock was released
		if _, err := submitTo(server, p, nil); !errors.Is(err, ErrRejected) {
			t.Errorf("%d: got %v", i, err)
		}
	}
	must(submitTo(server, y, nil))
}

func TestCausalBufferKeepsPatchesThatFail(t *testing.T) {
	author := crdt.NewDocument(sid)
	strID, p1, _ := author.SetRootStr()
	p2 := must(author.StrInsertAt(strID, 0, "a"))
	p3 := must(author.StrInsertAt(strID, 1, "b"))
	other := must(author.StrInsertAt(strID, 0, "c")) // independent of the others

	m := crdt.NewModel(sid + 1)
	var fail error
	calls := 0
	b := NewCausalBuffer(m, func(p *crdt.Patch) error {
		if p.ID == p2.ID {
			if calls++; fail != nil {
				return fail
			}
		}
		return m.Apply(p)
	})
	for _, p := range []*crdt.Patch{p3, p2, other} {
		must(b.Apply(p))
	}
	fail = errors.New("no connection")
	applied, err := b.Apply(p1)
	if !errors.Is(err, fail) || !strings.Contains(err.Error(), p2.ID.String()) || !slices.Equal(applied, []*crdt.Patch{p1, other}) || b.Held() != 2 || calls != 1 {
		t.Errorf("got %v, %v, holds %d after %d calls", applied, err, b.Held(), calls)
	}
	fail = nil
	if applied := must(b.Apply(p2)); !slices.Equal(applied, []*crdt.Patch{p2, p3}) || b.Held() != 0 || m.View() != "cab" {
		t.Errorf("got %v, holds %d, view %v", applied, b.Held(), m.View())
	}

	// Refused for good.
	m = crdt.NewModel(sid + 1)
	must(b.Retry())
	b.model, fail = m, fmt.Errorf("%w: locked", ErrRejected)
	must(b.Apply(p2))
	if applied, err := b.Apply(p1); !errors.Is(err, ErrRejected) || len(applied) != 1 || b.Held() != 0 {
		t.Errorf("got %v, %v, holds %d", applied, err, b.Held())
	}
}

// Took seconds.
func TestRejectLongText(t *testing.T) {
	const n = 40_000
	server, id := newServer("x", "y")
	a := connect(server, sid)
	must(a.Receive(must(submitTo(server, a.mustEdit(text(id["y"], 0, 0, strings.Repeat("y", n))), nil))))
	paste := a.mustEdit(text(id["x"], 0, 0, strings.Repeat("ä", n)))
	a.mustEdit(text(id["y"], 0, n, ""))
	start := time.Now()
	if lost := must(a.Reject(paste.ID)); len(lost) != 1 || len(a.Pending()) != 1 {
		t.Errorf("lost %d", len(lost))
	}
	if took := time.Since(start); took > time.Second { // about 2 ms
		t.Errorf("took %v", took)
	}
}

// Whatever a server accepts, it must be able to store, load and continue.
func TestAcceptedTimestampsSurviveRestart(t *testing.T) {
	for _, codec := range []crdt.ModelCodec{crdt.SpecBinaryModelCodec{}, crdt.SpecCompactModelCodec{}, crdt.VerboseJSONModelCodec{}} {
		server, _ := newServer("x")
		for _, ts := range []crdt.ID{{SessionID: maxSeq, Seq: 1}, {SessionID: sid + 7, Seq: maxLead}, {Seq: 5}} {
			m, _ := server.Snapshot()
			p := crdt.NewPatch(crdt.NewID(sid, m.Clock.Seq), []crdt.Operation{crdt.NewConOp(ts)})
			must(server.Submit(sid, p, nil, nil))
		}
		m, rev := server.Snapshot()
		restarted := must(NewServerSession(must(codec.Decode(must(codec.Encode(m)), crdt.SessionServer)), rev))
		id := connect(restarted, sid+1).Model().Clock.CurrentID()
		must(restarted.Submit(sid+1, crdt.NewPatch(id, []crdt.Operation{crdt.NewObjOp()}), nil, nil))
	}
}
