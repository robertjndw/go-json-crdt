// Package main demonstrates collaborative editing with the go-json-crdt library.
//
// This example simulates two peers (Alice and Bob) that start from the same
// document state, make independent offline edits, and then sync their changes
// by exchanging and applying each other's patches.
//
// Because JSON CRDT uses Last-Write-Wins (LWW) semantics for objects, both
// peers always converge to the same final state regardless of patch order.
package main

import (
	"encoding/json"
	"fmt"
	"log"

	crdt "github.com/robertjndw/go-json-crdt"
)

func main() {
	// 1. Create the shared base document (e.g. a server snapshot).
	base := crdt.NewDocument(0x10001)
	b := crdt.NewPatchBuilder(base.Model().Clock)
	b.Root(map[string]interface{}{
		"title":  "Shared Doc",
		"status": "draft",
		"views":  0.0,
	})
	if err := base.ApplyPatch(b.Flush()); err != nil {
		log.Fatal(err)
	}
	printJSON("Base document", base.View())

	// 2. Fork the document for each peer.
	alice := base.Fork(0x10002) // Alice gets session ID 2
	bob := base.Fork(0x10003)   // Bob gets session ID 3

	fmt.Println("\n--- Peers start with identical state ---")
	printJSON("Alice's view", alice.View())
	printJSON("Bob's view", bob.View())

	// 3. Both peers make concurrent, independent edits (offline).
	aliceObjID := alice.Model().Root.Value
	bobObjID := bob.Model().Root.Value

	alicePatch1, err := alice.ObjSet(aliceObjID, "title", "Shared Doc (Alice's version)")
	if err != nil {
		log.Fatal(err)
	}
	alicePatch2, err := alice.ObjSet(aliceObjID, "status", "in-review")
	if err != nil {
		log.Fatal(err)
	}

	// Bob updates the same "status" field — this conflicts with Alice.
	bobPatch1, err := bob.ObjSet(bobObjID, "status", "published")
	if err != nil {
		log.Fatal(err)
	}
	bobPatch2, err := bob.ObjSet(bobObjID, "views", 42.0)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println("\n--- After independent (offline) edits ---")
	printJSON("Alice's local view", alice.View())
	printJSON("Bob's local view", bob.View())

	// 4. Sync: exchange patches so both peers converge.
	for _, p := range []*crdt.Patch{bobPatch1, bobPatch2} {
		if err := alice.ApplyPatch(p); err != nil {
			log.Fatal(err)
		}
	}
	for _, p := range []*crdt.Patch{alicePatch1, alicePatch2} {
		if err := bob.ApplyPatch(p); err != nil {
			log.Fatal(err)
		}
	}

	fmt.Println("\n--- After sync (both peers have identical state) ---")
	printJSON("Alice's view after sync", alice.View())
	printJSON("Bob's view after sync", bob.View())

	aliceJSON, _ := json.Marshal(alice.View())
	bobJSON, _ := json.Marshal(bob.View())
	if string(aliceJSON) == string(bobJSON) {
		fmt.Println("\nConvergence confirmed: both peers have the same document.")
	} else {
		fmt.Println("\nViews differ — convergence failed!")
	}

	// 5. Conflict resolution note.
	// Both peers wrote "status" concurrently. LWW picks the write with the
	// highest logical timestamp (highest seq, then highest session ID as
	// tiebreaker). Alice's status edit was her second local write so it
	// has a higher sequence number than Bob's first write — Alice wins.
	fmt.Println("\nNote: Alice set status='in-review', Bob set status='published'.")
	fmt.Println("LWW resolves the conflict by keeping the write with the higher")
	fmt.Println("logical timestamp. Alice's edit (seq=N+1) beats Bob's (seq=N).")
}

func printJSON(label string, v interface{}) {
	data, _ := json.MarshalIndent(v, "", "  ")
	fmt.Printf("\n%s:\n%s\n", label, string(data))
}
