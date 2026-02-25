// Package main demonstrates collaborative plain-text editing with go-json-crdt.
//
// JSON CRDT uses the Replicated Growable Array (RGA) algorithm for strings.
// Each inserted character gets its own logical timestamp, which means:
//   - Inserts from different peers can be interleaved without conflicts.
//   - Deletes are always safe: a character's ID is stable across all replicas.
//   - Concurrent inserts at the same position are ordered deterministically
//     by session ID, so all peers converge to the same text.
package main

import (
	"fmt"
	"log"

	crdt "github.com/robertjndw/go-json-crdt"
)

func main() {
	// 1. Alice starts a collaborative text document.
	alice := crdt.NewDocument(0x10001)

	strID, _, err := alice.SetRootStr()
	if err != nil {
		log.Fatal(err)
	}

	// Alice types the initial text. p1.ID is the timestamp of the first
	// character ('H'); subsequent characters have IDs p1.ID.Tick(1..N-1).
	p1, err := alice.StrInsert(strID, strID, "Hello, World!")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Alice: %q\n", alice.View())

	// 2. Bob joins by forking Alice's document.
	bob := alice.Fork(0x10002)
	fmt.Printf("Bob (after fork): %q\n", bob.View())
	bobStrID := bob.Model().Root.Value

	// 3. Concurrent edits.
	// Alice deletes "World" (offsets 7-11 → IDs p1.ID.Tick(7..11))
	// then inserts "Go" after the comma+space (ref = p1.ID.Tick(6) = ' ').
	worldStart := p1.ID.Tick(7)
	if _, err := alice.StrDelete(strID, []crdt.IDSpan{{ID: worldStart, Length: 5}}); err != nil {
		log.Fatal(err)
	}
	p2, err := alice.StrInsert(strID, p1.ID.Tick(6), "Go")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("\nAlice (after editing): %q\n", alice.View())

	// Bob independently appends a question. '!' is at offset 12 → p1.ID.Tick(12).
	lastCharID := p1.ID.Tick(12)
	p3, err := bob.StrInsert(bobStrID, lastCharID, " How are you?")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Bob (after editing):   %q\n", bob.View())

	// 4. Sync: exchange patches.

	// Alice applies Bob's append.
	if err := alice.ApplyPatch(p3); err != nil {
		log.Fatal(err)
	}

	// Bob applies Alice's delete then her insert.
	b := crdt.NewPatchBuilder(bob.Model().Clock)
	b.Del(bobStrID, []crdt.IDSpan{{ID: worldStart, Length: 5}})
	if err := bob.ApplyPatch(b.Flush()); err != nil {
		log.Fatal(err)
	}
	if err := bob.ApplyPatch(p2); err != nil {
		log.Fatal(err)
	}

	fmt.Printf("\n--- After sync ---\n")
	fmt.Printf("Alice: %q\n", alice.View())
	fmt.Printf("Bob:   %q\n", bob.View())

	// 5. Append-only log example.
	fmt.Println("\n--- Append-only collaborative log ---")
	doc := crdt.NewDocument(0x20001)
	logStrID, _, err := doc.SetRootStr()
	if err != nil {
		log.Fatal(err)
	}

	lines := []string{"Line 1: Init\n", "Line 2: Update\n", "Line 3: Done\n"}
	ref := logStrID // insert after the str node head = prepend / start
	for _, line := range lines {
		p, err := doc.StrInsert(logStrID, ref, line)
		if err != nil {
			log.Fatal(err)
		}
		// Advance ref to the last character of this insert so the next
		// line is appended after it.
		ref = p.ID.Tick(uint64(len([]rune(line)) - 1))
	}
	fmt.Printf("Log text:\n%v", doc.View())
}
