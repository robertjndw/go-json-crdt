//go:build js && wasm

// Command wasm exposes the client side of this module to JavaScript. index.mjs
// wraps it in a friendlier API, which index.d.mts documents.
//
// A session lives in Go and is addressed by a number. Only patches, changes and
// requested values cross the boundary, never the whole document. Bytes use the
// binary codecs, which keeps JSON and its reflection out of the binary.
package main

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"syscall/js"
	"time"

	crdt "github.com/robertjndw/go-json-crdt"
	"github.com/robertjndw/go-json-crdt/observe"
	"github.com/robertjndw/go-json-crdt/presence"
	"github.com/robertjndw/go-json-crdt/sync"
)

var (
	patches crdt.PatchCodec = crdt.SpecBinaryPatchCodec{}
	models  crdt.ModelCodec = crdt.SpecBinaryModelCodec{}

	sessions = map[int]*session{}
	lastID   int
)

type session struct {
	id       uint64
	client   *sync.ClientSession
	presence *presence.Store
}

func main() {
	api := map[string]any{"create": function(create)}
	for name, method := range map[string]func(*session, []js.Value) (any, error){
		"edit":             (*session).edit,
		"receive":          (*session).receive,
		"reject":           (*session).reject,
		"resync":           (*session).resync,
		"pending":          (*session).pending,
		"rev":              func(s *session, _ []js.Value) (any, error) { return s.client.Rev(), nil },
		"encode":           (*session).encode,
		"value":            (*session).value,
		"node":             (*session).node,
		"anchorAt":         (*session).anchorAt,
		"resolveAnchor":    (*session).resolveAnchor,
		"selectionAt":      (*session).selectionAt,
		"resolveSelection": (*session).resolveSelection,
		"setPresence":      (*session).setPresence,
		"leave":            func(s *session, _ []js.Value) (any, error) { return s.presence.Leave(s.id) },
		"receivePresence":  (*session).receivePresence,
		"peers":            (*session).peers,
	} {
		api[name] = function(func(args []js.Value) (any, error) {
			s := sessions[args[0].Int()]
			if s == nil {
				return nil, errors.New("session is closed")
			}
			return method(s, args[1:])
		})
	}
	api["destroy"] = function(func(args []js.Value) (any, error) {
		delete(sessions, args[0].Int())
		return nil, nil
	})
	js.Global().Call("__goJsonCrdtReady", api)
	select {}
}

// function converts the result of fn. Go cannot throw, so errors are returned as
// Error objects, including those from arguments of the wrong type.
func function(fn func(args []js.Value) (any, error)) js.Func {
	return js.FuncOf(func(_ js.Value, args []js.Value) (result any) {
		defer func() {
			if r := recover(); r != nil {
				message := "invalid argument"
				if err, ok := r.(error); ok {
					message += ": " + err.Error()
				}
				result = js.Global().Get("Error").New(message)
			}
		}()
		v, err := fn(args)
		if err != nil {
			return js.Global().Get("Error").New(err.Error())
		}
		return toJS(v)
	})
}

// create(sessionID, snapshot | null, rev, presenceTTL in ms)
func create(args []js.Value) (any, error) {
	id, err := strconv.ParseUint(text(args[0]), 10, 64)
	if err != nil {
		return nil, err
	}
	if id < crdt.MinSessionID || id >= 1<<53 {
		return nil, crdt.ErrReservedSession
	}
	m := crdt.NewServerModel(1)
	if v := args[1]; isSet(v) {
		if m, err = models.Decode(toBytes(v), crdt.SessionServer); err != nil {
			return nil, err
		}
	}
	client, err := sync.NewClientSession(id, m, revision(args[2]))
	if err != nil {
		return nil, err
	}
	ttl := min(args[3].Float(), 1e12) // may be Infinity
	if !(ttl >= 0) {
		return nil, errors.New("presenceTtl must not be negative or NaN")
	}
	lastID++
	sessions[lastID] = &session{
		id:       id,
		client:   client,
		presence: presence.NewStore(time.Duration(ttl) * time.Millisecond),
	}
	return lastID, nil
}

// edit(operations) applies operations as one patch.
func (s *session) edit(args []js.Value) (any, error) {
	p, events, err := s.client.Edit(func(tx *crdt.Tx) error {
		for _, op := range array(args[0]) {
			if err := s.operation(tx, op); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || p == nil {
		return nil, err
	}
	out, err := encodePatch(p)
	if err != nil {
		return nil, err
	}
	out["events"] = eventsToJS(events)
	return out, nil
}

func (s *session) operation(tx *crdt.Tx, op js.Value) error {
	name := text(op.Get("op"))
	if name == "setRoot" {
		id, err := newNode(tx, op.Get("value"), 0)
		tx.SetVal(crdt.ZeroID, id)
		return err
	}
	id, err := parseID(op.Get("id"))
	if err != nil {
		return err
	}
	number := func(name string) int { return integer(op.Get(name)) }
	switch name {
	case "strReplace":
		return tx.StrReplaceRange(id, number("offset"), number("length"), text(op.Get("text")))
	case "binInsert":
		return tx.BinInsertAt(id, number("offset"), toBytes(op.Get("bytes")))
	case "binDelete":
		return tx.BinDeleteRange(id, number("offset"), number("length"))
	case "arrInsert":
		values := array(op.Get("values"))
		ids := make([]crdt.ID, len(values))
		for i := range ids {
			if ids[i], err = newNode(tx, values[i], 0); err != nil {
				return err
			}
		}
		return tx.ArrInsertAt(id, number("index"), ids)
	case "arrDelete":
		return tx.ArrDeleteRange(id, number("index"), number("length"))
	case "objDelete":
		return tx.ObjDelete(id, text(op.Get("key")))
	case "objSet", "vecSet":
		node := s.client.Model().Index.Get(id)
		if node == nil {
			return crdt.ErrNodeNotFound
		}
		value, err := newNode(tx, op.Get("value"), 0)
		if err != nil {
			return err
		}
		switch node.(type) {
		case *crdt.ObjNode:
			if name == "objSet" {
				tx.SetObj(id, []crdt.ObjEntry{{Key: text(op.Get("key")), Value: value}})
				return nil
			}
		case *crdt.VecNode:
			if index := number("index"); name == "vecSet" {
				if index < 0 || index > 255 {
					return crdt.ErrIndexOutOfRange
				}
				tx.SetVec(id, []crdt.VecEntry{{Index: index, Value: value}})
				return nil
			}
		}
		return crdt.ErrWrongNodeType
	}
	return errors.New("unknown operation " + name)
}

// errTooDeep prevents that a cyclic value overflows the stack, after which the
// whole instance is unusable. Servers refuse such documents as well.
var errTooDeep = errors.New("value is cyclic or nested too deeply")

const maxDepth = 1000

// newNode creates nodes for a JavaScript value: collaborative objects, arrays and
// Text instances, constants for everything else.
func newNode(tx *crdt.Tx, v js.Value, depth int) (crdt.ID, error) {
	if depth > maxDepth {
		return crdt.ZeroID, errTooDeep
	}
	switch v.Type() {
	case js.TypeUndefined:
		return tx.Con(crdt.Undefined{}), nil
	case js.TypeNull:
		return tx.Con(nil), nil
	case js.TypeBoolean:
		return tx.Con(v.Bool()), nil
	case js.TypeNumber:
		return tx.Con(v.Float()), nil
	case js.TypeString:
		return tx.Con(v.String()), nil
	case js.TypeObject:
	default:
		return crdt.ZeroID, errors.New("cannot store a " + v.Type().String())
	}
	if isBytes(v) {
		return tx.Con(toBytes(v)), nil
	}
	if s := v.Get("crdtText"); s.Type() == js.TypeString {
		id := tx.Str()
		tx.InsStr(id, id, s.String())
		return id, nil
	}
	if isArray(v) {
		id := tx.Arr()
		items := make([]crdt.ID, v.Length())
		for i := range items {
			var err error
			if items[i], err = newNode(tx, v.Index(i), depth+1); err != nil {
				return id, err
			}
		}
		tx.InsArr(id, id, items)
		return id, nil
	}
	checkPlain(v)
	id := tx.Obj()
	keys := js.Global().Get("Object").Call("keys", v)
	entries := make([]crdt.ObjEntry, keys.Length())
	for i := range entries {
		key := keys.Index(i).String()
		value, err := newNode(tx, v.Get(key), depth+1)
		if err != nil {
			return id, err
		}
		entries[i] = crdt.ObjEntry{Key: key, Value: value}
	}
	if len(entries) > 0 {
		tx.SetObj(id, entries)
	}
	return id, nil
}

// receive(rev, patch) handles a commit: a remote patch, or an acknowledgement.
func (s *session) receive(args []js.Value) (any, error) {
	p, err := patches.Decode(toBytes(args[1]))
	if err != nil {
		return nil, err
	}
	events, err := s.client.Receive(sync.Commit{Rev: revision(args[0]), Patch: p})
	return eventsToJS(events), err
}

// reject(patch ID) returns the discarded patches.
func (s *session) reject(args []js.Value) (any, error) {
	id, err := parseID(args[0])
	if err != nil {
		return nil, err
	}
	lost, err := s.client.Reject(id)
	if err != nil {
		return nil, err
	}
	return encodePatches(lost)
}

func (s *session) resync(args []js.Value) (any, error) {
	m, err := models.Decode(toBytes(args[0]), crdt.SessionServer)
	if err != nil {
		return nil, err
	}
	return nil, s.client.Resync(m, revision(args[1]))
}

func (s *session) pending([]js.Value) (any, error) { return encodePatches(s.client.Pending()) }

func (s *session) encode([]js.Value) (any, error) { return models.Encode(s.client.Model()) }

func encodePatches(list []*crdt.Patch) (any, error) {
	out := make([]any, len(list))
	for i, p := range list {
		var err error
		if out[i], err = encodePatch(p); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func encodePatch(p *crdt.Patch) (map[string]any, error) {
	b, err := patches.Encode(p)
	return map[string]any{"id": p.ID, "patch": b}, err
}

// find returns the node at a path. Like in the paths of events, val nodes are
// not visible; the result is what they refer to.
func (s *session) find(path js.Value) crdt.Node {
	m := s.client.Model()
	next := func(id crdt.ID) crdt.Node {
		for {
			n := m.Index.Get(id)
			val, ok := n.(*crdt.ValNode)
			if !ok {
				return n
			}
			id = val.Value
		}
	}
	n := next(m.Root.Value)
	for _, seg := range array(path) {
		var child crdt.ID
		switch n := n.(type) {
		case *crdt.ObjNode:
			child = n.Map[text(seg)]
		case *crdt.VecNode:
			child = n.Map[integer(seg)]
		case *crdt.ArrNode:
			index := integer(seg)
			for _, c := range n.Chunks {
				if c.IsDeleted {
					continue
				}
				if index >= 0 && index < c.Span {
					child = c.Data[index]
					break
				}
				index -= c.Span
			}
		}
		n = next(child)
	}
	return n
}

// value(path) returns the JSON view of one part of the document.
func (s *session) value(args []js.Value) (any, error) {
	n := s.find(args[0])
	if n == nil {
		return crdt.Undefined{}, nil
	}
	return n.View(s.client.Model().Index), nil
}

func (s *session) node(args []js.Value) (any, error) {
	n := s.find(args[0])
	if n == nil {
		return nil, nil
	}
	return map[string]any{"id": n.NodeID(), "type": n.NodeType()}, nil
}

func (s *session) nodeByID(v js.Value) (crdt.Node, error) {
	id, err := parseID(v)
	if err != nil {
		return nil, err
	}
	n := s.client.Model().Index.Get(id)
	if n == nil {
		return nil, crdt.ErrNodeNotFound
	}
	return n, nil
}

// anchorAt(node ID, offset, "left" | "right")
func (s *session) anchorAt(args []js.Value) (any, error) {
	n, err := s.nodeByID(args[0])
	if err != nil {
		return nil, err
	}
	bias := crdt.BiasLeft
	switch text(args[2]) {
	case "left":
	case "right":
		bias = crdt.BiasRight
	default:
		return nil, errors.New("bias must be left or right")
	}
	a, err := crdt.AnchorAt(n, integer(args[1]), bias)
	if err != nil {
		return nil, err
	}
	return a.MarshalBinary()
}

func (s *session) resolveAnchor(args []js.Value) (any, error) {
	var a crdt.Anchor
	if err := a.UnmarshalBinary(toBytes(args[0])); err != nil {
		return nil, err
	}
	if offset, ok := crdt.ResolveAnchor(s.client.Model().Index.Get(a.NodeID), a); ok {
		return map[string]any{"id": a.NodeID, "offset": offset}, nil
	}
	return nil, nil
}

// selectionAt(node ID, anchor, head)
func (s *session) selectionAt(args []js.Value) (any, error) {
	n, err := s.nodeByID(args[0])
	if err != nil {
		return nil, err
	}
	sel, err := crdt.SelectionAt(n, integer(args[1]), integer(args[2]))
	if err != nil {
		return nil, err
	}
	return sel.MarshalBinary()
}

func (s *session) resolveSelection(args []js.Value) (any, error) {
	var sel crdt.Selection
	if err := sel.UnmarshalBinary(toBytes(args[0])); err != nil {
		return nil, err
	}
	if anchor, head, ok := crdt.ResolveSelection(s.client.Model().Index.Get(sel.Head.NodeID), sel); ok {
		return map[string]any{"id": sel.Head.NodeID, "anchor": anchor, "head": head}, nil
	}
	return nil, nil
}

// setPresence({user, path, selection}) returns the update for the others.
func (s *session) setPresence(args []js.Value) (any, error) {
	state := presence.State{User: toConstant(args[0].Get("user"), 0)}
	if crdt.IsUndefined(state.User) {
		state.User = nil
	}
	if path := args[0].Get("path"); isSet(path) {
		state.Path = observe.Path{}
		for _, seg := range array(path) {
			if seg.Type() == js.TypeNumber {
				state.Path = append(state.Path, observe.Index(integer(seg)))
			} else {
				state.Path = append(state.Path, observe.Key(text(seg)))
			}
		}
	}
	if sel := args[0].Get("selection"); isSet(sel) {
		state.Selection = &crdt.Selection{}
		if err := state.Selection.UnmarshalBinary(toBytes(sel)); err != nil {
			return nil, err
		}
	}
	return s.presence.Set(s.id, state)
}

// receivePresence(update) returns the session IDs of the peers that changed.
func (s *session) receivePresence(args []js.Value) (any, error) {
	changed, err := s.presence.Apply(toBytes(args[0]))
	return sessionIDs(changed), err
}

// peers returns the active peers other than this one.
func (s *session) peers([]js.Value) (any, error) {
	s.presence.Prune()
	out := []any{}
	for id, p := range s.presence.Peers() {
		if id == s.id {
			continue
		}
		peer := map[string]any{"sessionId": strconv.FormatUint(id, 10), "user": p.User, "path": nil, "selection": nil}
		if p.Path != nil {
			peer["path"] = p.Path
		}
		if p.Selection != nil {
			b, err := p.Selection.MarshalBinary()
			if err != nil {
				return nil, err
			}
			peer["selection"] = b
		}
		out = append(out, peer)
	}
	return out, nil
}

func sessionIDs(ids []uint64) any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = strconv.FormatUint(id, 10)
	}
	return out
}

// ---------- Conversion ----------

func eventsToJS(events []observe.Event) any {
	out := make([]any, len(events))
	for i, e := range events {
		event := map[string]any{"id": e.NodeID, "path": e.Path}
		if e.Kind == observe.Set {
			event["kind"], event["old"], event["new"] = "set", e.Old, e.New
		} else {
			event["offset"], event["deleteLength"] = e.Offset, e.DeleteLen
			switch e.Kind {
			case observe.TextSplice:
				event["kind"], event["text"] = "text", e.Text
			case observe.BinSplice:
				event["kind"], event["bytes"] = "bin", append([]byte{}, e.Bytes...)
			case observe.ArrSplice:
				event["kind"], event["items"] = "arr", append([]any{}, e.Items...)
			}
		}
		out[i] = event
	}
	return out
}

func toJS(v any) any {
	switch v := v.(type) {
	case crdt.Undefined:
		return js.Undefined()
	case crdt.ID:
		return v.String()
	case []byte:
		out := js.Global().Get("Uint8Array").New(len(v))
		js.CopyBytesToJS(out, v)
		return out
	case observe.Path:
		out := make([]any, len(v))
		for i, seg := range v {
			if out[i] = seg.Key; seg.IsIndex {
				out[i] = seg.Index
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = toJS(v[i])
		}
		return out
	case map[string]any:
		out := js.Global().Get("Object").New()
		for key := range v {
			if key == "__proto__" { // assigning it would change the prototype
				js.Global().Get("Object").Call("defineProperty", out, key, map[string]any{
					"value": toJS(v[key]), "enumerable": true, "configurable": true, "writable": true,
				})
				continue
			}
			out.Set(key, toJS(v[key]))
		}
		return out
	}
	return v
}

// toConstant converts a JavaScript value without creating nodes.
func toConstant(v js.Value, depth int) any {
	if depth > maxDepth {
		panic(errTooDeep) // see function
	}
	switch v.Type() {
	case js.TypeNull:
		return nil
	case js.TypeBoolean:
		return v.Bool()
	case js.TypeNumber:
		return v.Float()
	case js.TypeString:
		return v.String()
	case js.TypeObject:
		if isBytes(v) {
			return toBytes(v)
		}
		if isArray(v) {
			out := make([]any, v.Length())
			for i := range out {
				out[i] = toConstant(v.Index(i), depth+1)
			}
			return out
		}
		checkPlain(v)
		out := map[string]any{}
		keys := js.Global().Get("Object").Call("keys", v)
		for i := range keys.Length() {
			key := keys.Index(i).String()
			out[key] = toConstant(v.Get(key), depth+1)
		}
		return out
	}
	return crdt.Undefined{}
}

func isSet(v js.Value) bool { return !v.IsNull() && !v.IsUndefined() }

func isBytes(v js.Value) bool { return v.InstanceOf(js.Global().Get("Uint8Array")) }

func isArray(v js.Value) bool { return js.Global().Get("Array").Call("isArray", v).Bool() }

// The following functions panic if v has another type, which function turns into
// an error. The methods of js.Value are not strict enough: String converts
// undefined to "<undefined>", and any object can claim to have a huge length.

func text(v js.Value) string {
	if v.Type() != js.TypeString {
		panic(errors.New("expected a string, not " + v.Type().String()))
	}
	return v.String()
}

// integer refuses fractions, NaN and everything that a double cannot count exactly.
// Converting them would result in arbitrary numbers.
func integer(v js.Value) int {
	f := v.Float()
	if f != math.Trunc(f) || math.Abs(f) > 1<<53-1 {
		panic(errors.New("expected an integer"))
	}
	return int(f)
}

func revision(v js.Value) uint64 {
	n := integer(v)
	if n < 0 {
		panic(errors.New("revision must not be negative"))
	}
	return uint64(n)
}

// checkPlain refuses Date, Map and other instances of classes, whose content is
// not in their properties. The prototype of a plain object is null, or has no
// prototype itself; this also works for objects from another frame.
func checkPlain(v js.Value) {
	prototype := js.Global().Get("Object").Get("getPrototypeOf")
	if p := prototype.Invoke(v); !p.IsNull() && !prototype.Invoke(p).IsNull() {
		panic(errors.New("cannot store an instance of a class, only plain objects, arrays and Uint8Array"))
	}
}

func array(v js.Value) []js.Value {
	if !isArray(v) {
		panic(errors.New("expected an array"))
	}
	out := make([]js.Value, v.Length())
	for i := range out {
		out[i] = v.Index(i)
	}
	return out
}

func toBytes(v js.Value) []byte {
	if !isBytes(v) {
		panic(errors.New("expected a Uint8Array"))
	}
	b := make([]byte, v.Get("length").Int())
	js.CopyBytesToGo(b, v)
	return b
}

func parseID(v js.Value) (crdt.ID, error) {
	sid, seq, _ := strings.Cut(text(v), ".")
	a, err1 := strconv.ParseUint(sid, 10, 64)
	b, err2 := strconv.ParseUint(seq, 10, 64)
	return crdt.NewID(a, b), errors.Join(err1, err2)
}
