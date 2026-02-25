// Package main demonstrates the serialization capabilities of go-json-crdt.
//
// Patches and full document snapshots can be encoded in three formats:
//
//   - Compact JSON  – concise array-based encoding, suitable for network transport
//   - Verbose JSON  – human-readable map-based encoding, useful for debugging
//   - Binary        – smallest wire format (zlib-compressed binary encoding)
//
// The same formats can be decoded back to the original Go types, making it
// straightforward to persist and transfer CRDT state.
package main

import (
	"encoding/json"
	"fmt"
	"log"

	crdt "github.com/robertjndw/go-json-crdt"
)

func main() {
	// -------------------------------------------------------------------
	// 1. Build a document with a couple of patches
	// -------------------------------------------------------------------
	doc := crdt.NewDocument(0x10001)

	b := crdt.NewPatchBuilder(doc.Model().Clock)
	b.Root(map[string]interface{}{
		"project": "go-json-crdt",
		"version": 1.0,
		"tags":    []interface{}{"crdt", "json", "collaborative"},
	})
	initPatch := b.Flush()
	if err := doc.ApplyPatch(initPatch); err != nil {
		log.Fatal(err)
	}

	// A second patch that updates the version
	objID := doc.Model().Root.Value
	updatePatch, err := doc.ObjSet(objID, "version", 2.0)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println("=== Document view ===")
	printJSON("", doc.View())

	// -------------------------------------------------------------------
	// 2. Compact JSON patch encoding
	// -------------------------------------------------------------------
	fmt.Println("\n=== Compact JSON patch encoding ===")
	compact, err := crdt.EncodePatchCompact(initPatch)
	if err != nil {
		log.Fatal(err)
	}
	printJSON("initPatch (compact)", compact)

	// Round-trip: decode the compact encoding back to a Patch
	decoded, err := crdt.DecodePatchCompact(compact)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Round-trip OK: decoded patch has %d ops (original: %d ops)\n",
		len(decoded.Ops), len(initPatch.Ops))

	// -------------------------------------------------------------------
	// 3. Verbose JSON patch encoding
	// -------------------------------------------------------------------
	fmt.Println("\n=== Verbose JSON patch encoding ===")
	verbose, err := crdt.EncodePatchVerbose(updatePatch)
	if err != nil {
		log.Fatal(err)
	}
	printJSON("updatePatch (verbose)", verbose)

	verboseDecoded, err := crdt.DecodePatchVerbose(verbose)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Round-trip OK: decoded patch ID = %s (original: %s)\n",
		verboseDecoded.ID.String(), updatePatch.ID.String())

	// -------------------------------------------------------------------
	// 4. Binary patch encoding
	// -------------------------------------------------------------------
	fmt.Println("\n=== Binary patch encoding ===")
	binData, err := crdt.EncodePatchBinary(initPatch)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Binary size: %d bytes (compact JSON bytes: ~%d)\n",
		len(binData), len(mustMarshal(compact)))

	binDecoded, err := crdt.DecodePatchBinary(binData)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Round-trip OK: decoded patch has %d ops\n", len(binDecoded.Ops))

	// -------------------------------------------------------------------
	// 5. Full document snapshot serialization
	// -------------------------------------------------------------------
	fmt.Println("\n=== Full document snapshot (verbose model encoding) ===")
	snapshot, err := crdt.EncodeModelVerbose(doc.Model())
	if err != nil {
		log.Fatal(err)
	}
	printJSON("Snapshot", snapshot)

	// Restore the document from the snapshot on a new peer.
	// DecodeModelVerbose returns a *Model which can be used directly.
	restored, err := crdt.DecodeModelVerbose(snapshot, 0x20001)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("\nRestored view: %v\n", restored.View())

	// Verify restored state matches original
	origJSON := mustMarshal(doc.View())
	restJSON := mustMarshal(restored.View())
	if string(origJSON) == string(restJSON) {
		fmt.Println("Restored document matches original.")
	} else {
		fmt.Println("Mismatch!")
	}

	// -------------------------------------------------------------------
	// 6. Typical network sync workflow
	// -------------------------------------------------------------------
	fmt.Println("\n=== Network sync workflow ===")

	// Server sends a compact-encoded patch to a new client
	wire, err := crdt.EncodePatchCompact(initPatch)
	if err != nil {
		log.Fatal(err)
	}
	wireBytes, _ := json.Marshal(wire)
	fmt.Printf("Patch bytes sent over wire: %d bytes\n", len(wireBytes))

	// Client receives the bytes, unmarshal the outer JSON array, then decode the patch
	var received []interface{}
	if err := json.Unmarshal(wireBytes, &received); err != nil {
		log.Fatal(err)
	}
	clientPatch, err := crdt.DecodePatchCompact(received)
	if err != nil {
		log.Fatal(err)
	}

	// Client applies the patch to its own (empty) document
	client := crdt.NewDocument(0x30001)
	if err := client.ApplyPatch(clientPatch); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Client view after applying wire patch: %v\n", client.View())
}

func printJSON(label string, v interface{}) {
	data, _ := json.MarshalIndent(v, "", "  ")
	if label != "" {
		fmt.Printf("\n%s:\n%s\n", label, string(data))
	} else {
		fmt.Println(string(data))
	}
}

func mustMarshal(v interface{}) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}
