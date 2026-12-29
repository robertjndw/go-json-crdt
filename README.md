# go-json-crdt

A Go implementation of the [JSON CRDT specification](https://jsonjoy.com/specs/json-crdt) and the [JSON CRDT Patch specification](https://jsonjoy.com/specs/json-crdt-patch). This library enables collaborative, conflict-free editing of JSON-like documents by multiple peers without requiring coordination.

## Features

- Full JSON CRDT node type support: `con`, `val`, `obj`, `vec`, `str`, `bin`, `arr`
- Conflict-free merging using Last-Write-Wins (LWW) for registers/objects and RGA for sequences
- Array element updates via `upd_arr` (last-write-wins per element; [extension](#the-upd_arr-extension))
- Atomic patch application: an invalid patch is rejected before anything changes
- Idempotent patch application — applying the same patch multiple times is safe
- High-level `Document` API and a lower-level `Model` API for advanced use
- Exchangeable codecs for patches and models, including the binary formats of the specification
- Document forking for independent editing and later merging
- UTF-16 aware string operations (matching the spec)

## Installation

```bash
go get github.com/robertjndw/go-json-crdt
```

## Concepts

### Logical Timestamps (ID)

Every node and operation is identified by a logical timestamp — a pair of `(SessionID, Seq)`. Session IDs must be `≥ 0x10000` (65536); lower values are reserved.

```go
id := crdt.NewID(0x10000, 1) // session 65536, sequence 1
```

### Node Types

| Type | Description | Conflict Resolution |
|---|---|---|
| `con` | Immutable constant value | — |
| `val` | Mutable single value (register) | Last-Write-Wins |
| `obj` | JSON object (string-keyed map) | Last-Write-Wins per key |
| `vec` | Fixed-length vector (integer-keyed map) | Last-Write-Wins per index |
| `str` | Collaborative UTF-16 string | RGA |
| `bin` | Collaborative binary data | RGA |
| `arr` | Collaborative array | RGA |

### The `upd_arr` extension

`upd_arr` (opcode 15, `ArrUpdate`) is not part of the JSON CRDT specification. It treats an array element as a last-write-wins register: as for `val`, `obj` and `vec`, the value with the greater ID wins, so an element cannot be pointed back at an older node. To stay within the specification, insert `val` nodes as array elements and update those instead.

### Patches

A `Patch` is the atomic unit of change. It contains one or more `Operation`s and is applied all-or-nothing. Operations are automatically assigned logical timestamps from a `Clock`.

## Usage

### Document API (recommended)

```go
package main

import (
    "fmt"
    crdt "github.com/robertjndw/go-json-crdt"
)

func main() {
    // Create a new document with a unique session ID
    doc := crdt.NewDocument(0x10000)

    // --- Simple values ---

    // Set the root to a constant JSON value
    doc.SetRoot(42.0)
    fmt.Println(doc.View()) // 42

    // --- Objects ---

    // Create an object and make it the document root
    objID, _, _ := doc.SetRootObj()

    // Set keys on the object
    doc.ObjSet(objID, "name", "Alice")
    doc.ObjSet(objID, "age", 30.0)
    doc.ObjDelete(objID, "age")

    fmt.Println(doc.View()) // map[name:Alice]

    // --- Strings (collaborative, RGA) ---

    strID, _, _ := doc.SetRootStr()
    doc.StrInsert(strID, strID, "Hello") // insert at beginning (ref = str node itself)
    doc.StrInsert(strID, strID, ", world!")

    fmt.Println(doc.View()) // Hello, world!

    // --- Arrays ---

    arrID, _, _ := doc.SetRootArr()
    conID, _, _ := doc.CreateCon("item1")
    doc.ArrInsert(arrID, arrID, []crdt.ID{conID}) // insert at beginning

    // --- Forking & merging patches ---

    peer := doc.Fork(0x20000) // independent copy with a new session ID
    patch, _ := peer.ObjSet(objID, "role", "admin")
    doc.ApplyPatch(patch) // merge peer's change back
}
```

### Transactions and offsets

`Transaction` groups any number of edits into one atomic patch. If the function returns an error, nothing is applied and no logical clock ticks are used. String offsets count UTF-16 code units, like `selectionStart` in a browser, and must not split a surrogate pair.

```go
patch, err := doc.Transaction(func(tx *crdt.Tx) error {
    notes := tx.Str()
    tx.SetObj(objID, []crdt.ObjEntry{{Key: "notes", Value: notes}})
    if err := tx.StrInsertAt(notes, 0, "Hello wrld"); err != nil {
        return err
    }
    return tx.StrReplaceRange(notes, 6, 4, "world")
})
```

`JSONWithOptions` imports plain JSON and lets you pick which strings become collaborative text:

```go
root := tx.JSONWithOptions(value, crdt.JSONOptions{
    Kind: func(path []any, _ any) crdt.NodeKind {
        if len(path) > 0 && path[len(path)-1] == "notes" {
            return crdt.KindStr
        }
        return crdt.KindDefault // strings are constants
    },
})
tx.SetVal(crdt.ZeroID, root)
```

### Cursors and selections

An `Anchor` is a position that survives concurrent edits, including the deletion of the text around it. Any replica can turn it back into an offset.

```go
str := doc.Model().Index.Get(strID)
sel, err := crdt.SelectionAt(str, input.SelectionStart, input.SelectionEnd) // equal offsets: a caret
raw, _ := sel.MarshalBinary()                                               // or json.Marshal

// later, or on another replica
start, end, ok := crdt.ResolveSelection(str, sel)
```

`AnchorAt` and `ResolveAnchor` work on single positions. `BiasLeft` sticks to the character before the position, `BiasRight` to the one after it.

### Paths and change events

Package `observe` maps nodes to locations in the JSON view. `InspectPatch` tells what a patch would change *before* it is applied, `Apply` returns what did change.

```go
index := observe.NewPathIndex(doc.Model())

// Server: refuse patches that touch a locked field.
lock := observe.Path{observe.Key("sections"), observe.Key("s1")}
paths, err := index.InspectPatch(patch)
locked := slices.ContainsFunc(paths, lock.Overlaps)

// Client: update only what changed.
events, err := index.Apply(patch)
for _, e := range events {
    switch e.Kind {
    case observe.TextSplice: // e.Path, e.Offset, e.DeleteLen, e.Text
    case observe.Set:        // e.Path, e.Old, e.New
    }
}
```

### Client and server

Package `sync` connects clients to a central server that can refuse patches, for instance because a field is locked. Clients show their edits immediately and take back only what was refused.

```go
// Server
server, err := sync.NewServerSession(crdt.NewServerModel(1), 0)
policy := func(paths []observe.Path, p *crdt.Patch) error {
    if slices.ContainsFunc(paths, lock.Overlaps) {
        return fmt.Errorf("%w: field is locked", sync.ErrRejected) // final
    }
    return nil // any other error means "undecided"
}
persist := func(c sync.Commit) error { return store(c.Rev, c.Patch) } // before the commit takes effect
commit, err := server.Submit(sessionID, patch, policy, persist)
switch {
case err == nil:                       // broadcast commit to all clients
case errors.Is(err, sync.ErrRejected): // tell the author
default:                               // undecided and unchanged, submit it again
}

// Changes by the server itself. A nil policy bypasses the checks.
commit, err = server.Edit(func(tx *crdt.Tx) error { return tx.ObjSet(objID, "title", "New") }, policy, persist)

// Client
client, err := sync.NewClientSession(sessionID, snapshot, rev)
patch, events, err := client.Edit(func(tx *crdt.Tx) error { return tx.StrInsertAt(strID, 0, "Hi") })
events, err = client.Receive(commit)      // remote patch or confirmation of an own one
discarded, err := client.Reject(patch.ID) // also drops edits that build on the patch
```

After a restart, load the last snapshot and pass the commits that you have stored: `sync.NewServerSession(model, rev, commits...)`. A client that did not hear back submits its patch again, and then gets the original answer. Rejections are not remembered across restarts.

**Snapshots contain old values.** Replaced and deleted values stay in the document, because patches under way may still refer to them. Snapshots therefore grow with the number of edits, and everybody who loads one can read what was overwritten. To get rid of old values for good, create a new document from the view.

Messages may be delayed, reordered and duplicated. Every client session needs a fresh random session ID. The package documentation explains the protocol and why the server keeps the IDs assigned by clients. `CausalBuffer` and `CheckDependencies` handle out-of-order patches without a server.

Nodes can be shared, so a snapshot of a few hundred bytes can have a view that exhausts the memory. Sessions refuse such documents. If you load an untrusted snapshot without a session, call `observe.NewPathIndex(model).Check()` before reading it.

### Version history

Package `history` works on stored checkpoints and patches, wherever they are kept.

```go
old, err := history.Checkout(checkpoint, entries, rev, crdt.UnmarshalModelVerbose)
changes, err := history.Diff(old, current) // events, as in observe

// Bring the old content back as a new edit. Texts are edited in place, so what
// others are typing at the same time is merged into the restored version.
commit, err := server.Edit(history.Restore(old), policy, persist)
```

### Document API Reference

| Method | Description |
|---|---|
| `NewDocument(sessionID)` | Create a new empty document |
| `NewServerDocument(startTime)` | Create a document that uses the central server clock |
| `NewDocumentFromModel(model)` | Wrap an existing model, e.g. a decoded snapshot |
| `SetRoot(value)` | Set a constant JSON value as the root |
| `SetRootObj()` | Create an object node and set it as root |
| `SetRootArr()` | Create an array node and set it as root |
| `SetRootStr()` | Create a string node and set it as root |
| `ObjSet(objID, key, value)` | Set an object key to a constant value |
| `ObjSetNode(objID, key, nodeID)` | Set an object key to an existing node |
| `ObjDelete(objID, key)` | Delete a key from an object |
| `CreateObj()` | Create a standalone object node |
| `CreateStr()` | Create a standalone string node |
| `CreateArr()` | Create a standalone array node |
| `CreateCon(value)` | Create a standalone constant node |
| `StrInsert(strID, ref, text)` | Insert text after `ref` in a string |
| `StrDelete(strID, spans)` | Delete character spans from a string |
| `ArrInsert(arrID, ref, nodeIDs)` | Insert nodes after `ref` in an array |
| `ArrUpdate(arrID, ref, valueID)` | Update an existing array element by element ID |
| `ArrDelete(arrID, spans)` | Delete element spans from an array |
| `StrInsertAt`, `StrDeleteRange`, `StrReplaceRange` | Edit a string by UTF-16 offset |
| `BinInsertAt`, `BinDeleteRange` | Edit binary data by byte offset |
| `ArrInsertAt`, `ArrDeleteRange` | Edit an array by index |
| `Transaction(fn)` | Apply several edits as one atomic patch |
| `BuildPatch(fn)` | Like `Transaction`, but return the patch without applying it |
| `Fork(newSessionID)` | Fork the document into an independent copy |
| `ApplyPatch(patch)` | Apply a patch received from another peer |
| `View()` | Return the current JSON-like state |
| `Model()` | Access the underlying `Model` for low-level operations |

### Presence

Package `presence` shares who is connected and where, separately from the document.

```go
store := presence.NewStore(30 * time.Second)
update, err := store.Set(sessionID, presence.State{User: name, Path: path, Selection: &sel}) // send to the others
changed, err := store.ApplyFrom(clientID, update) // server; clients use Apply
gone := store.Prune()                             // silent for too long
```

### Browser

`wasm/build.sh` compiles the client for browsers and Node, using the same merge code as the server. It needs Go only. [index.d.mts](wasm/index.d.mts) documents the API.

```js
import { load, Text } from "./dist/index.mjs";

const crdt = await load();
const session = crdt.createSession({ snapshot, rev }); // from SpecBinaryModelCodec
const { id } = session.node(["notes"]);
const edit = session.strInsert(id, 0, "Hi");           // { id, patch, events }
socket.send(edit.patch);                               // for SpecBinaryPatchCodec
const events = session.receive(rev, patch);            // commit from the server
```

`node wasm/bench.mjs` reports the size and speed of a build. Each [release](https://github.com/robertjndw/go-json-crdt/releases) has a finished build attached.

### Codecs

`PatchCodec` and `ModelCodec` turn patches and complete documents into bytes. Choose one per connection or table; nothing else in this module depends on the format.

| Codec | Format | Keystroke | Document with 50 KB of text |
|-------|--------|----------:|----------------------------:|
| `SpecBinaryPatchCodec`, `SpecBinaryModelCodec` | Binary format of the specification | 25 B | 89 KB |
| `CompactJSONPatchCodec`, `SpecCompactModelCodec` | Compact JSON of the specification | 82 B | 160 KB |
| `VerboseJSONPatchCodec`, `VerboseJSONModelCodec` | Readable JSON | 127 B | 276 KB |
| `ZlibCompactPatchCodec` | Compressed compact JSON, not in the specification | 95 B | - |

```go
var codec crdt.ModelCodec = crdt.SpecBinaryModelCodec{}
snapshot, err := codec.Encode(doc.Model())
model, err := codec.Decode(snapshot, sessionID)
old, err := history.Checkout(checkpoint, entries, rev, codec.Decode)
```

Only the binary format represents every constant, see the documentation of `PatchCodec` for what the others change. The functions below are the building blocks of the JSON codecs.

### Patch Codec API

| Function | Description |
|---|---|
| `EncodePatchCompact(patch)` | Encode patch to compact JSON-like array form |
| `DecodePatchCompact(data)` | Decode compact JSON-like array form to `Patch` |
| `MarshalPatchCompact(patch)` | JSON-serialize compact patch representation |
| `UnmarshalPatchCompact(data)` | Parse compact JSON bytes into `Patch` |
| `EncodePatchBinary(patch)` | Encode patch to compressed binary format |
| `DecodePatchBinary(data)` | Decode compressed binary format into `Patch` |

### Low-level Model API

The `Model` type provides direct access to the CRDT internals, useful when building custom patch structures.

```go
m := crdt.NewModel(0x10000)

patch := crdt.NewPatchFromClock(m.Clock, []crdt.Operation{
    crdt.NewConOp("hello"),
    crdt.InsValOp(crdt.ZeroID, m.Clock.CurrentID()),
})

if err := m.Apply(patch); err != nil {
    // the patch was invalid and nothing was applied
    log.Fatal(err)
}

fmt.Println(m.View()) // hello
```

## Specifications

- [JSON CRDT Specification](https://jsonjoy.com/specs/json-crdt)
- [JSON CRDT Patch Specification](https://jsonjoy.com/specs/json-crdt-patch)

## Releases

Merging a change of the library into `main` runs all checks and then publishes a new patch version. For a new minor or major version, add the label `minor` or `major` to the pull request before merging it.

## Running Tests

```bash
go test ./...
go test -run xxx -fuzz FuzzConvergence -fuzztime 60s .   # randomized convergence
```