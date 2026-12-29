// Package crdttest has helpers for the randomized tests of several packages.
package crdttest

import (
	"fmt"
	"math/rand"
	"slices"

	crdt "github.com/robertjndw/go-json-crdt"
)

// RandomPatch applies a few random edits of every kind to a document. It returns
// nil if they had no effect.
func RandomPatch(rng *rand.Rand, doc *crdt.Document) *crdt.Patch {
	m := doc.Model()
	var ids []crdt.ID
	for id := range m.Index.Nodes() {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, crdt.ID.Compare)
	pick := func() crdt.ID {
		if len(ids) == 0 {
			return crdt.ZeroID
		}
		return ids[rng.Intn(len(ids))]
	}
	p, err := doc.Transaction(func(tx *crdt.Tx) error {
		value := func() crdt.ID {
			switch rng.Intn(9) {
			case 0:
				return tx.JSON(map[string]any{"a": 1, "b": []any{"x", map[string]any{"c": true}}})
			case 1, 2:
				id := tx.Str()
				tx.InsStr(id, id, "aß😀c")
				return id
			case 3:
				id := tx.Val()
				tx.SetVal(id, tx.Con("in val"))
				return id
			case 4:
				id := tx.Vec()
				tx.SetVec(id, []crdt.VecEntry{{Index: 1, Value: tx.Con("v")}})
				return id
			case 5:
				id := tx.Bin()
				tx.InsBin(id, id, []byte{1, 2, 3})
				return id
			case 6:
				return pick()
			case 7:
				return tx.Con(crdt.Undefined{})
			default:
				return tx.Con(rng.Intn(100))
			}
		}
		for n := 1 + rng.Intn(4); n > 0; n-- {
			id := pick()
			switch node := m.Index.Get(id).(type) {
			case nil:
				tx.Root(map[string]any{"a": []any{}, "b": 1})
			case *crdt.ConNode:
				if rng.Intn(40) == 0 {
					tx.SetVal(crdt.ZeroID, value())
				}
			case *crdt.ValNode:
				tx.SetVal(id, value())
			case *crdt.ObjNode:
				tx.SetObj(id, []crdt.ObjEntry{{Key: string(rune('a' + rng.Intn(4))), Value: value()}})
			case *crdt.VecNode:
				tx.SetVec(id, []crdt.VecEntry{{Index: rng.Intn(3), Value: value()}})
			case *crdt.StrNode:
				// Offsets relate to the state before the transaction; collisions with
				// surrogate pairs and with earlier edits are simply skipped.
				at := rng.Intn(node.Len() + 1)
				_ = tx.StrReplaceRange(id, at, rng.Intn(min(4, node.Len()-at)+1), []string{"", "xy", "ü😀"}[rng.Intn(3)])
				if rng.Intn(10) == 0 && len(node.Chunks) > 0 { // cut a pair in half on purpose
					c := node.Chunks[rng.Intn(len(node.Chunks))]
					tx.InsStr(id, c.ID.Tick(uint64(rng.Intn(c.Span))), "|")
				}
			case *crdt.BinNode:
				_ = tx.BinInsertAt(id, 0, []byte{9})
				_ = tx.BinDeleteRange(id, 1, rng.Intn(2))
			case *crdt.ArrNode:
				switch size := len(node.View(m.Index).([]any)); {
				case size > 0 && rng.Intn(3) == 0:
					_ = tx.ArrDeleteRange(id, rng.Intn(size), 1)
				case size > 0 && rng.Intn(3) == 0:
					for _, c := range node.Chunks {
						if !c.IsDeleted {
							tx.UpdArr(id, c.ID.Tick(uint64(rng.Intn(c.Span))), value())
							break
						}
					}
				default:
					_ = tx.ArrInsertAt(id, rng.Intn(size+1), []crdt.ID{value(), value()})
				}
			}
		}
		return nil
	})
	if err != nil {
		panic(err)
	}
	return p
}

// SameJSON compares two views. It ignores the difference between nil and empty byte slices.
func SameJSON(a, b any) bool {
	return fmt.Sprintf("%#v", normalize(a)) == fmt.Sprintf("%#v", normalize(b))
}

func normalize(v any) any {
	switch v := v.(type) {
	case []byte:
		return string(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = normalize(v[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k := range v {
			out[k] = normalize(v[k])
		}
		return out
	}
	return v
}
