package main

// This example shows how to load a plain JSON string into a CRDT document,
// apply collaborative edits, and export the result back to JSON.
//
// This is the typical entry-point for a collaborative web editor: the server
// receives the initial document as a JSON payload, hydrates it into a CRDT,
// then exchanges patches with connected clients.

import (
	"encoding/json"
	"fmt"
	"log"

	crdt "github.com/robertjndw/go-json-crdt"
)

func main() {
	// 1. Hydrate a CRDT document from a JSON string
	//    (e.g. the payload arriving from a web editor or REST API).
	//
	// json.Unmarshal decodes JSON objects as map[string]interface{},
	// arrays as []interface{}, numbers as float64, etc.
	// PatchBuilder.Root() then recursively maps those Go types to CRDT nodes:
	//   map[string]interface{} -> obj node (LWW-Object)
	//   []interface{}          -> arr node (RGA-Array)
	//   scalar                 -> con node (immutable constant)
	rawJSON := []byte(`{"title":"Meeting notes","attendees":["Alice","Bob"],"summary":"","done":false}`)

	var initial interface{}
	if err := json.Unmarshal(rawJSON, &initial); err != nil {
		log.Fatal("unmarshal:", err)
	}

	doc := crdt.NewDocument(0x10001)
	b := crdt.NewPatchBuilder(doc.Model().Clock)
	b.Root(initial)
	if err := doc.ApplyPatch(b.Flush()); err != nil {
		log.Fatal("apply:", err)
	}

	fmt.Println("=== Loaded from JSON ===")
	printJSON(doc.View())

	// 2. A second client joins by forking the document.
	client := doc.Fork(0x10002)

	// 3. Both peers make concurrent edits.
	serverObjID := doc.Model().Root.Value
	clientObjID := client.Model().Root.Value

	// Server writes the summary.
	serverPatch, err := doc.ObjSet(serverObjID, "summary", "Discussed Q1 roadmap.")
	if err != nil {
		log.Fatal(err)
	}

	// Client marks the doc as done and appends an attendee.
	clientPatch1, err := client.ObjSet(clientObjID, "done", true)
	if err != nil {
		log.Fatal(err)
	}

	// To append to the attendees array we need its CRDT node ID,
	// stored in the obj node's map under the "attendees" key.
	objNode := doc.Model().Index.Get(serverObjID).(*crdt.ObjNode)
	attendeesArrID := objNode.Map["attendees"]

	// Find the last element ID in the arr so we can append after it.
	arrNode := client.Model().Index.Get(attendeesArrID).(*crdt.ArrNode)
	lastRef := lastArrElemID(arrNode)

	// Batch the con creation and arr insert into one patch so the server
	// receives both the new value and the insert instruction together.
	ab := crdt.NewPatchBuilder(client.Model().Clock)
	charlieID := ab.Con("Charlie")
	ab.InsArr(attendeesArrID, lastRef, []crdt.ID{charlieID})
	clientPatch2 := ab.Flush()
	if err := client.ApplyPatch(clientPatch2); err != nil {
		log.Fatal(err)
	}

	// 4. Sync: exchange patches.
	for _, p := range []*crdt.Patch{clientPatch1, clientPatch2} {
		if err := doc.ApplyPatch(p); err != nil {
			log.Fatal("server apply:", err)
		}
	}
	if err := client.ApplyPatch(serverPatch); err != nil {
		log.Fatal("client apply:", err)
	}

	fmt.Println("\n=== After collaborative edits ===")
	printJSON(doc.View())

	// 5. Export the merged document back to a JSON string for storage or sending.
	finalJSON, err := json.MarshalIndent(doc.View(), "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("\n=== Final JSON ===\n%s\n", finalJSON)

	// Verify convergence.
	sJSON, _ := json.Marshal(doc.View())
	cJSON, _ := json.Marshal(client.View())
	if string(sJSON) == string(cJSON) {
		fmt.Println("\nConvergence confirmed: server and client agree.")
	}
}

// lastArrElemID returns the ID of the last visible element in an ArrNode,
// or the array node's own ID if it is empty (acts as the insert-at-head sentinel).
func lastArrElemID(arr *crdt.ArrNode) crdt.ID {
	last := arr.ID
	for _, chunk := range arr.Chunks {
		if !chunk.IsDeleted && len(chunk.Data) > 0 {
			last = chunk.ID.Tick(uint64(len(chunk.Data) - 1))
		}
	}
	return last
}

func printJSON(v interface{}) {
	data, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(data))
}
