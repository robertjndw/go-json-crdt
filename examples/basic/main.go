// Package main demonstrates basic usage of the go-json-crdt library.
//
// This example shows how to:
//   - Create a new Document
//   - Set a root scalar value
//   - Build a nested JSON object as the document root
//   - Read and modify object fields
//   - Delete a field
package main

import (
	"encoding/json"
	"fmt"
	"log"

	crdt "github.com/robertjndw/go-json-crdt"
)

func main() {
	// 1. Create a document and set a scalar root value.
	doc := crdt.NewDocument(0x10001)

	patch, err := doc.SetRoot(42.0)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Root after SetRoot(42): %v  (patch ops: %d)\n", doc.View(), len(patch.Ops))

	// 2. Replace the root with an object built via PatchBuilder.
	b := crdt.NewPatchBuilder(doc.Model().Clock)
	b.Root(map[string]interface{}{
		"name":  "Alice",
		"age":   30.0,
		"admin": false,
	})
	if err := doc.ApplyPatch(b.Flush()); err != nil {
		log.Fatal(err)
	}
	printJSON("Root object", doc.View())

	// 3. Mutate individual fields.
	// The root val node points to the obj node; get its ID from the model.
	objID := doc.Model().Root.Value

	if _, err := doc.ObjSet(objID, "age", 31.0); err != nil {
		log.Fatal(err)
	}
	if _, err := doc.ObjSet(objID, "email", "alice@example.com"); err != nil {
		log.Fatal(err)
	}
	if _, err := doc.ObjDelete(objID, "admin"); err != nil {
		log.Fatal(err)
	}
	printJSON("After mutations", doc.View())

	// 4. Nested objects and arrays.
	doc2 := crdt.NewDocument(0x10002)
	b2 := crdt.NewPatchBuilder(doc2.Model().Clock)
	b2.Root(map[string]interface{}{
		"user": map[string]interface{}{
			"name":   "Bob",
			"scores": []interface{}{10.0, 20.0, 30.0},
		},
	})
	if err := doc2.ApplyPatch(b2.Flush()); err != nil {
		log.Fatal(err)
	}
	printJSON("Nested document", doc2.View())
}

func printJSON(label string, v interface{}) {
	data, _ := json.MarshalIndent(v, "", "  ")
	fmt.Printf("\n%s:\n%s\n", label, string(data))
}
