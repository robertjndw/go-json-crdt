//go:build !js

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	crdt "github.com/robertjndw/go-json-crdt"
	"github.com/robertjndw/go-json-crdt/observe"
	"github.com/robertjndw/go-json-crdt/presence"
	"github.com/robertjndw/go-json-crdt/sync"
)

// A native server and clients that run as WebAssembly in Node.

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type driver struct {
	t   *testing.T
	in  io.Writer
	out *bufio.Reader
}

// build returns the path of Node and the directory of a new build.
func build(t *testing.T) (node, dir string) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is required in CI")
		}
		t.Skip("node is not installed")
	}
	dir = t.TempDir()
	if out, err := exec.Command("sh", "build.sh", dir).CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	if err := os.Chmod(filepath.Join(dir, "wasm_exec.js"), 0o444); err != nil { // like in some Go installations
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "build.sh", dir).CombinedOutput(); err != nil {
		t.Fatalf("build again: %v\n%s", err, out)
	}
	return node, dir
}

func startDriver(t *testing.T) *driver {
	node, dir := build(t)
	cmd := exec.Command(node, "testdata/driver.mjs", dir)
	cmd.Stderr = os.Stderr
	in, out := must(cmd.StdinPipe()), must(cmd.StdoutPipe())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("driver: %v", err)
		}
	})
	return &driver{t, in, bufio.NewReader(out)}
}

// data is encoded as Uint8Array.
type data []byte

func (b data) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string][]byte{"$bytes": b})
}

func (b *data) UnmarshalJSON(raw []byte) error {
	if string(raw) == "null" {
		return nil
	}
	var v struct {
		Bytes *[]byte `json:"$bytes"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || v.Bytes == nil {
		return errors.Join(err, errors.New("expected bytes"))
	}
	*b = *v.Bytes
	return nil
}

// call stores the result in out, unless that is nil.
func (d *driver) call(session int, out any, method string, args ...any) error {
	d.t.Helper()
	if args == nil {
		args = []any{}
	}
	request := must(json.Marshal(map[string]any{"session": session, "method": method, "args": args}))
	if _, err := d.in.Write(append(request, '\n')); err != nil {
		d.t.Fatal(err)
	}
	line, err := d.out.ReadBytes('\n')
	if err != nil {
		d.t.Fatalf("%s: driver has stopped: %v", method, err)
	}
	var response struct {
		Result json.RawMessage
		Error  string
	}
	if err := json.Unmarshal(line, &response); err != nil {
		d.t.Fatalf("%s: %v in %s", method, err, line)
	}
	if response.Error != "" {
		return errors.New(response.Error)
	}
	if out != nil && response.Result != nil {
		if err := json.Unmarshal(response.Result, out); err != nil {
			d.t.Fatalf("%s: %v in %s", method, err, line)
		}
	}
	return nil
}

func (d *driver) must(session int, out any, method string, args ...any) {
	d.t.Helper()
	if err := d.call(session, out, method, args...); err != nil {
		d.t.Fatalf("%s: %v", method, err)
	}
}

type patch struct {
	ID    string
	Patch data
}

type event struct {
	Kind   string
	Path   []any
	Offset int
	Text   string
}

type edit struct {
	patch
	Events []event
}

// fingerprint is the encoded state without the parts that differ by session.
func fingerprint(m *crdt.Model) []byte {
	m.Peers, m.Clock.Seq = map[uint64]uint64{}, 1
	return must(crdt.SpecBinaryModelCodec{}.Encode(m))
}

func jsonOf(v any) (out any) {
	if err := json.Unmarshal(must(json.Marshal(v)), &out); err != nil {
		panic(err)
	}
	return out
}

func TestClientsConverge(t *testing.T) {
	d := startDriver(t)
	rejected, applied := 0, 0
	for seed := range int64(30) {
		rng := rand.New(rand.NewSource(seed))
		server := must(sync.NewServerSession(crdt.NewServerModel(1), 0))
		must(server.Edit(func(tx *crdt.Tx) error {
			tx.SetVal(crdt.ZeroID, tx.JSONWithOptions(map[string]any{"x": "locked", "y": "öpen 😀", "list": []any{1, "a"}}, crdt.JSONOptions{
				Kind: func(path []any, _ any) crdt.NodeKind {
					if len(path) == 1 && path[0] != "list" {
						return crdt.KindStr
					}
					return crdt.KindDefault
				}}))
			return nil
		}, nil, nil))
		locked := false
		policy := func(paths []observe.Path, _ *crdt.Patch) error {
			if locked && slices.ContainsFunc(paths, observe.Path{observe.Key("x")}.Overlaps) {
				return sync.ErrRejected
			}
			return nil
		}

		// Both directions of each connection may reorder and repeat messages.
		type client struct {
			session   int
			sid       uint64
			up        []patch
			down      []sync.Commit
			rejection []string
		}
		var clients []*client
		snapshot, rev := server.Snapshot()
		for i := range 2 {
			c := &client{session: int(seed)*2 + i, sid: crdt.MinSessionID + uint64(i)}
			d.must(c.session, nil, "create", map[string]any{"snapshot": data(must(crdt.SpecBinaryModelCodec{}.Encode(snapshot))), "rev": rev, "sessionId": c.sid})
			clients = append(clients, c)
		}
		broadcast := func(commit sync.Commit) {
			for _, c := range clients {
				c.down = append(c.down, commit)
			}
		}
		change := func(c *client) {
			var e *edit
			var node struct{ ID string }
			field := []string{"x", "y", "y", "list", ""}[rng.Intn(5)]
			switch field {
			case "":
				d.must(c.session, &node, "node", []any{})
				d.must(c.session, &e, "objSet", node.ID, "note", []any{rng.Intn(100), nil, true, "ü", map[string]any{"$text": "t"}, []any{1.5}}[rng.Intn(6)])
			case "list":
				var list []any
				d.must(c.session, &list, "value", []any{field})
				d.must(c.session, &node, "node", []any{field})
				if len(list) > 0 && rng.Intn(3) == 0 {
					d.must(c.session, &e, "arrDelete", node.ID, rng.Intn(len(list)))
				} else {
					d.must(c.session, &e, "arrInsert", node.ID, rng.Intn(len(list)+1), rng.Intn(100), map[string]any{"k": data{1, 2}})
				}
			default:
				var text string
				d.must(c.session, &text, "value", []any{field})
				d.must(c.session, &node, "node", []any{field})
				size := len(utf16.Encode([]rune(text)))
				at := rng.Intn(size + 1)
				if err := d.call(c.session, &e, "strReplace", node.ID, at, rng.Intn(min(3, size-at)+1), []string{"", "ab", "😀"}[rng.Intn(3)]); err != nil {
					return // an emoji in the way
				}
			}
			if e != nil {
				if len(e.Events) == 0 {
					t.Fatalf("seed %d: edit without events", seed)
				}
				c.up = append(c.up, e.patch)
			}
		}
		step := func(c *client) (busy bool) {
			switch kind := rng.Intn(3); {
			case kind == 0 && len(c.up) > 0:
				i := rng.Intn(len(c.up))
				p := c.up[i]
				commit, err := server.Submit(c.sid, must(crdt.SpecBinaryPatchCodec{}.Decode(p.Patch)), policy, nil)
				if errors.Is(err, sync.ErrMissingDependency) {
					return true
				}
				if rng.Intn(5) > 0 {
					c.up = slices.Delete(c.up, i, i+1)
				}
				if errors.Is(err, sync.ErrRejected) {
					c.rejection = append(c.rejection, p.ID)
				} else {
					must(commit, err)
					broadcast(commit)
				}
			case kind == 1 && len(c.down) > 0:
				i := rng.Intn(min(3, len(c.down)))
				d.must(c.session, nil, "receive", c.down[i].Rev, data(must(crdt.SpecBinaryPatchCodec{}.Encode(c.down[i].Patch))))
				applied++
				if rng.Intn(5) > 0 {
					c.down = slices.Delete(c.down, i, i+1)
				}
			case kind == 2 && len(c.rejection) > 0:
				var lost []patch
				d.must(c.session, &lost, "reject", c.rejection[0])
				c.rejection = c.rejection[1:]
				rejected += len(lost)
				c.up = slices.DeleteFunc(c.up, func(p patch) bool {
					return slices.ContainsFunc(lost, func(l patch) bool { return l.ID == p.ID })
				})
			}
			return len(c.up)+len(c.down)+len(c.rejection) > 0
		}

		for range 60 {
			locked = locked != (rng.Intn(15) == 0)
			if c := clients[rng.Intn(2)]; rng.Intn(3) == 0 {
				change(c)
			} else {
				step(c)
			}
		}
		for busy := true; busy; {
			busy = false
			for _, c := range clients {
				busy = step(c) || busy
			}
		}

		m, rev := server.Snapshot()
		want := fingerprint(m)
		for _, c := range clients {
			var view any
			var raw data
			var pending []patch
			d.must(c.session, &view, "value")
			d.must(c.session, &raw, "encode")
			d.must(c.session, &pending, "pending")
			if wantView := jsonOf(server.View()); !reflect.DeepEqual(plain(view), wantView) || len(pending) > 0 {
				t.Fatalf("seed %d: client has\n%v and %d pending, server\n%v at %d", seed, view, len(pending), wantView, rev)
			}
			if got := fingerprint(must(crdt.SpecBinaryModelCodec{}.Decode(raw, crdt.SessionServer))); !bytes.Equal(got, want) {
				t.Fatalf("seed %d: the encoded states differ\n%x\n%x", seed, got, want)
			}
			d.must(c.session, nil, "destroy")
		}
	}
	if rejected < 20 || applied < 300 {
		t.Errorf("only %d rejections and %d commits; the test lost its bite", rejected, applied)
	}
}

// plain replaces the representation of bytes by that of encoding/json.
func plain(v any) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = plain(v[i])
		}
	case map[string]any:
		if b, ok := v["$bytes"]; ok {
			return b
		}
		for k := range v {
			v[k] = plain(v[k])
		}
	}
	return v
}

func TestLoad(t *testing.T) {
	node, dir := build(t)
	if out, err := exec.Command(node, "testdata/load.mjs", dir).CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// Go converts anything to a string, such as undefined to "<undefined>", which must
// not end up in a document.
func TestArgumentsOfTheWrongType(t *testing.T) {
	d := startDriver(t)
	d.must(0, nil, "create", map[string]any{})
	var obj, str, arr, bin struct{ ID string }
	d.must(0, nil, "setRoot", map[string]any{"str": map[string]any{"$text": "abc"}, "arr": []any{1}})
	d.must(0, &obj, "node", []any{})
	d.must(0, &str, "node", []any{"str"})
	d.must(0, &arr, "node", []any{"arr"})
	bin.ID = str.ID // the bytes are checked first
	expr := func(code string) any { return map[string]any{"$js": code} }
	nan := expr("NaN")
	remote := data(must(crdt.SpecBinaryPatchCodec{}.Encode(crdt.NewPatch(crdt.NewID(crdt.SessionServer, 100), []crdt.Operation{crdt.NewObjOp()}))))
	snapshot := data(must(crdt.SpecBinaryModelCodec{}.Encode(crdt.NewServerModel(1))))
	var before, after any
	d.must(0, &before, "value")
	var pending []patch
	d.must(0, &pending, "pending")

	huge := map[string]any{"length": 1e15}
	op := func(name, id string, fields map[string]any) []any {
		fields["op"], fields["id"] = name, id
		return []any{[]any{fields}}
	}
	for _, tc := range []struct {
		method string
		args   []any
	}{
		{"strInsert", []any{str.ID, 0, 5}}, {"strInsert", []any{str.ID, 0, nil}}, {"strInsert", []any{str.ID, 0}},
		{"strInsert", []any{5, 0, "a"}}, {"strInsert", []any{str.ID, "0", "a"}},
		{"objSet", []any{obj.ID, 5, 1}}, {"objSet", []any{obj.ID, nil, 1}}, {"objDelete", []any{obj.ID}},
		{"edit", []any{"ab"}}, {"edit", []any{map[string]any{"length": 1}}}, {"edit", []any{[]any{5}}}, {"edit", []any{[]any{map[string]any{}}}},
		{"edit", op("arrInsert", arr.ID, map[string]any{"index": 0, "values": "ab"})},
		{"edit", op("arrInsert", arr.ID, map[string]any{"index": 0, "values": huge})},
		{"edit", op("binInsert", bin.ID, map[string]any{"offset": 0, "bytes": huge})},
		{"edit", op("binInsert", bin.ID, map[string]any{"offset": 0, "bytes": []any{1, 2}})},
		{"value", []any{"str"}}, {"value", []any{[]any{5}}}, {"value", []any{[]any{"arr", "0"}}}, {"node", []any{map[string]any{"length": 0}}},
		{"receive", []any{1, huge}}, {"receive", []any{1, "abc"}}, {"receive", []any{1}}, {"resync", []any{huge, 1}}, {"resync", []any{nil, 1}}, {"anchorAt", []any{str.ID, 0, "up"}}, {"reject", []any{nil}},
		{"anchorAt", []any{str.ID, 0, 1}}, {"resolveAnchor", []any{huge}}, {"resolveSelection", []any{"a"}}, {"receivePresence", []any{huge}},
		{"setPresence", []any{map[string]any{"path": "str"}}}, {"setPresence", []any{map[string]any{"path": huge}}},
		{"setPresence", []any{map[string]any{"path": []any{true}}}}, {"setPresence", []any{map[string]any{"selection": huge}}},
		{"setPresence", []any{map[string]any{"path": ""}}}, {"setPresence", []any{map[string]any{"path": false}}},
		{"strInsert", []any{str.ID, nan, "a"}}, {"strInsert", []any{str.ID, 0.5, "a"}}, {"strDelete", []any{str.ID, 0, nan}}, {"strDelete", []any{str.ID, 0, int64(1 << 53)}},
		{"arrInsert", []any{arr.ID, nan, 1}}, {"arrDelete", []any{arr.ID, 0, 0.5}}, {"value", []any{[]any{"arr", nan}}}, {"node", []any{[]any{"arr", 0.5}}},
		{"receive", []any{nan, remote}}, {"receive", []any{-1, remote}}, {"receive", []any{1.5, remote}}, {"receive", []any{expr("Infinity"), remote}}, {"receive", []any{int64(1 << 53), remote}},
		{"resync", []any{snapshot, nan}}, {"resync", []any{snapshot, -1}},
		{"anchorAt", []any{str.ID, nan}}, {"selectionAt", []any{str.ID, 0, nan}}, {"selectionAt", []any{str.ID, 0.5}}, {"setPresence", []any{map[string]any{"path": []any{"arr", nan}}}},
		{"setRoot", []any{expr("new Date()")}}, {"objSet", []any{obj.ID, "k", []any{expr("new Map([[1, 2]])")}}}, {"objSet", []any{obj.ID, "k", expr("new ArrayBuffer(4)")}},
		{"objSet", []any{obj.ID, "k", expr("new Float32Array(4)")}}, {"objSet", []any{obj.ID, "k", expr("new (class A { b = 1 })()")}}, {"setPresence", []any{map[string]any{"user": expr("new Date()")}}},
		{"setPresence", []any{map[string]any{"selection": 0}}}, {"setPresence", []any{map[string]any{"selection": ""}}},
	} {
		err := d.call(0, nil, tc.method, tc.args...)
		if err == nil || strings.Contains(err.Error(), "runtime error") {
			t.Errorf("%s%v: got %v", tc.method, tc.args, err)
		}
	}
	for _, options := range []any{
		map[string]any{"rev": nan}, map[string]any{"rev": -1}, map[string]any{"rev": 0.5},
		map[string]any{"presenceTtl": nan}, map[string]any{"presenceTtl": -1}, map[string]any{"presenceTtl": "5"},
		map[string]any{"snapshot": huge}, map[string]any{"snapshot": "abc"}, map[string]any{"sessionId": "x"}} {
		if err := d.call(1, nil, "create", options); err == nil {
			t.Errorf("create%v: no error", options)
		}
	}
	if d.must(0, &after, "value"); !reflect.DeepEqual(after, before) {
		t.Errorf("got %v, want %v", after, before)
	}
	if d.must(0, &pending, "pending"); len(pending) != 1 {
		t.Errorf("%d pending edits", len(pending))
	}
	var e edit
	if d.must(0, &e, "strInsert", str.ID, 3, "d"); len(e.Events) != 1 || e.Events[0].Text != "d" {
		t.Errorf("got %+v", e.Events)
	}
}

func TestJavaScriptAPI(t *testing.T) {
	d := startDriver(t)
	server := must(sync.NewServerSession(crdt.NewServerModel(1), 0))
	const a, b = 0, 1
	d.must(a, nil, "create", map[string]any{"sessionId": crdt.MinSessionID})
	d.must(b, nil, "create", map[string]any{})
	send := func(from int, sid uint64, e edit) {
		commit := must(server.Submit(sid, must(crdt.SpecBinaryPatchCodec{}.Decode(e.Patch)), nil, nil))
		for _, to := range []int{a, b} {
			d.must(to, nil, "receive", commit.Rev, e.Patch)
		}
	}
	var e edit
	var text struct{ ID, Type string }
	d.must(a, &e, "setRoot", map[string]any{"text": map[string]any{"$text": "hello world"}, "blob": data{0, 255}})
	send(a, crdt.MinSessionID, e)
	d.must(a, &text, "node", []any{"text"})
	if text.Type != "str" {
		t.Errorf("got %+v", text)
	}

	// Selections and presence travel from A via the server to B.
	var selection, update data
	d.must(b, &selection, "selectionAt", text.ID, 6, 11)
	d.must(a, &selection, "selectionAt", text.ID, 6, 11)
	d.must(a, &update, "setPresence", map[string]any{"user": map[string]any{"name": "A"}, "path": []any{"text"}, "selection": selection})
	relay := presence.NewStore(time.Minute)
	must(relay.ApplyFrom(crdt.MinSessionID, update))
	var changed []string
	d.must(b, &changed, "receivePresence", data(must(relay.Encode())))
	var peers []struct {
		SessionID string
		User      any
		Path      []any
		Selection data
	}
	d.must(b, &peers, "peers")
	if len(peers) != 1 || !slices.Equal(changed, []string{peers[0].SessionID}) || fmt.Sprint(peers[0].User, peers[0].Path) != "map[name:A] [text]" {
		t.Fatalf("got %+v, changed %v", peers, changed)
	}
	d.must(a, &e, "strInsert", text.ID, 0, "😀 ")
	if len(e.Events) != 1 || !reflect.DeepEqual(e.Events[0], event{"text", []any{"text"}, 0, "😀 "}) {
		t.Errorf("got %+v", e.Events)
	}
	send(a, crdt.MinSessionID, e)
	var at struct{ Anchor, Head, Offset int }
	d.must(b, &at, "resolveSelection", peers[0].Selection)
	if at.Anchor != 9 || at.Head != 14 {
		t.Errorf("got %+v", at)
	}
	var anchor data
	d.must(b, &anchor, "anchorAt", text.ID, 3, "right")
	d.must(b, nil, "strInsert", text.ID, 0, "ab")
	if d.must(b, &at, "resolveAnchor", anchor); at.Offset != 5 {
		t.Errorf("got %+v", at)
	}
	d.must(a, &update, "leave")
	d.must(b, nil, "receivePresence", update)
	if d.must(b, &peers, "peers"); len(peers) != 0 {
		t.Errorf("got %+v", peers)
	}

	// Reconnecting from a snapshot keeps what the server has not seen.
	must(server.Edit(func(tx *crdt.Tx) error { return tx.ObjSet(tx.Model().Root.Value, "missed", true) }, nil, nil))
	m, rev := server.Snapshot()
	d.must(b, nil, "resync", data(must(crdt.SpecBinaryModelCodec{}.Encode(m))), rev)
	var view map[string]any
	d.must(b, &view, "value")
	if view["text"] != "ab😀 hello world" || view["missed"] != true {
		t.Errorf("got %v", view)
	}

	// Mistakes are exceptions and change nothing.
	for name, args := range map[string][]any{
		"strInsert": {text.ID, 99, "x"}, "strDelete": {text.ID, "a", 1}, "objSet": {text.ID, "k", 1},
		"objDelete": {"1.1", "k"}, "arrInsert": {"nonsense", 0, 1}, "receive": {1, data{1}}, "resync": {data{1}, 1},
		"edit": {[]any{map[string]any{"op": "strReplace", "id": text.ID, "offset": 0, "length": 0, "text": "x"}, map[string]any{"op": "?", "id": text.ID}}},
	} {
		if err := d.call(b, nil, name, args...); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// Overflowing the stack would also be an exception, but break the instance.
	cycle := map[string]any{"$cycle": true}
	for name, arg := range map[string]any{"setRoot": cycle, "setPresence": map[string]any{"user": cycle}} {
		if err := d.call(b, nil, name, arg); err == nil || !strings.Contains(err.Error(), "cyclic") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	var after map[string]any
	if d.must(b, &after, "value"); !reflect.DeepEqual(after, view) {
		t.Errorf("got %v", after)
	}
	// A key that is special in JavaScript, and peers that never expire.
	d.must(a, nil, "setRoot", map[string]any{"__proto__": 1})
	if d.must(a, &view, "value"); view["__proto__"] != 1.0 {
		t.Errorf("got %v", view)
	}
	d.must(2, nil, "create", map[string]any{"presenceTtl": map[string]any{"$js": "Infinity"}})
	d.must(2, nil, "setRoot", map[string]any{"$js": "Object.assign(Object.create(null), { a: 1 })"})
	d.must(a, &update, "setPresence", map[string]any{"path": nil, "selection": nil})
	d.must(a, &update, "setPresence", map[string]any{})
	d.must(2, nil, "receivePresence", update)
	if d.must(2, &peers, "peers"); len(peers) != 1 {
		t.Errorf("got %+v", peers)
	}
	d.must(b, nil, "destroy")
	if err := d.call(b, nil, "value"); err == nil {
		t.Error("closed session still works")
	}
	if err := d.call(5, nil, "create", map[string]any{"sessionId": 5}); err == nil {
		t.Error("reserved session ID accepted")
	}
}
