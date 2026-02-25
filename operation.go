package crdt

// OpType represents the type of a JSON CRDT Patch operation.
type OpType int

const (
	OpNewCon OpType = iota // 0
	OpNewVal               // 1
	OpNewObj               // 2
	OpNewVec               // 3
	OpNewStr               // 4
	OpNewBin               // 5
	OpNewArr               // 6
	_                      // 7 (reserved)
	_                      // 8 (reserved)
	OpInsVal               // 9
	OpInsObj               // 10
	OpInsVec               // 11
	OpInsStr               // 12
	OpInsBin               // 13
	OpInsArr               // 14
	OpUpdArr               // 15
	OpDel                  // 16
	OpNop                  // 17
)

// Operation represents a single JSON CRDT Patch operation.
// Fields are used depending on the Op type:
//   - new_con: ID, Value
//   - new_val, new_obj, new_vec, new_str, new_bin, new_arr: ID
//   - ins_val: ID, Node, Value (as ConTimestamp holding the target ID)
//   - ins_obj: ID, Node, ObjEntries
//   - ins_vec: ID, Node, VecEntries
//   - ins_str: ID, Node, Ref, StrData
//   - ins_bin: ID, Node, Ref, BinData
//   - ins_arr: ID, Node, Ref, ArrData
//   - upd_arr: ID, Node, Ref, UpdArrID
//   - del: ID, Node, Spans
//   - nop: ID, NopLen
type Operation struct {
	Op   OpType
	ID   ID // Operation ID (implicitly computed from patch position)
	Node ID // Target node ID (for ins/del operations)
	Ref  ID // Reference element ID (for ins_str, ins_bin, ins_arr)

	// Payloads (only one is used per operation type)
	Value      interface{} // For new_con: the constant value
	InsValID   ID          // For ins_val: the new value reference
	ObjEntries []ObjEntry  // For ins_obj: key-value pairs
	VecEntries []VecEntry  // For ins_vec: index-value pairs
	StrData    string      // For ins_str: text to insert
	BinData    []byte      // For ins_bin: binary data to insert
	ArrData    []ID        // For ins_arr: element references to insert
	UpdArrID   ID          // For upd_arr: new value reference for a specific arr element
	Spans      []IDSpan    // For del: ranges to delete
	NopLen     int         // For nop: number of ticks to skip
}

// ObjEntry represents a key-value pair for ins_obj operations.
type ObjEntry struct {
	Key   string
	Value ID
}

// VecEntry represents an index-value pair for ins_vec operations.
type VecEntry struct {
	Index int
	Value ID
}

// Span returns the number of logical clock cycles consumed by this operation.
func (op *Operation) Span() int {
	switch op.Op {
	case OpInsStr:
		return utf16Len(op.StrData)
	case OpInsBin:
		return len(op.BinData)
	case OpInsArr:
		return len(op.ArrData)
	case OpUpdArr:
		return 1
	case OpNop:
		if op.NopLen > 0 {
			return op.NopLen
		}
		return 1
	default:
		return 1
	}
}

// NewConOp creates a new_con operation.
func NewConOp(value interface{}) Operation {
	return Operation{Op: OpNewCon, Value: value}
}

// NewValOp creates a new_val operation.
func NewValOp() Operation {
	return Operation{Op: OpNewVal}
}

// NewObjOp creates a new_obj operation.
func NewObjOp() Operation {
	return Operation{Op: OpNewObj}
}

// NewVecOp creates a new_vec operation.
func NewVecOp() Operation {
	return Operation{Op: OpNewVec}
}

// NewStrOp creates a new_str operation.
func NewStrOp() Operation {
	return Operation{Op: OpNewStr}
}

// NewBinOp creates a new_bin operation.
func NewBinOp() Operation {
	return Operation{Op: OpNewBin}
}

// NewArrOp creates a new_arr operation.
func NewArrOp() Operation {
	return Operation{Op: OpNewArr}
}

// InsValOp creates an ins_val operation.
func InsValOp(node ID, value ID) Operation {
	return Operation{Op: OpInsVal, Node: node, InsValID: value}
}

// InsObjOp creates an ins_obj operation.
func InsObjOp(node ID, entries []ObjEntry) Operation {
	return Operation{Op: OpInsObj, Node: node, ObjEntries: entries}
}

// InsVecOp creates an ins_vec operation.
func InsVecOp(node ID, entries []VecEntry) Operation {
	return Operation{Op: OpInsVec, Node: node, VecEntries: entries}
}

// InsStrOp creates an ins_str operation.
func InsStrOp(node ID, ref ID, data string) Operation {
	return Operation{Op: OpInsStr, Node: node, Ref: ref, StrData: data}
}

// InsBinOp creates an ins_bin operation.
func InsBinOp(node ID, ref ID, data []byte) Operation {
	return Operation{Op: OpInsBin, Node: node, Ref: ref, BinData: data}
}

// InsArrOp creates an ins_arr operation.
func InsArrOp(node ID, ref ID, data []ID) Operation {
	return Operation{Op: OpInsArr, Node: node, Ref: ref, ArrData: data}
}

// UpdArrOp creates an upd_arr operation.
func UpdArrOp(node ID, ref ID, value ID) Operation {
	return Operation{Op: OpUpdArr, Node: node, Ref: ref, UpdArrID: value}
}

// DelOp creates a del operation.
func DelOp(node ID, spans []IDSpan) Operation {
	return Operation{Op: OpDel, Node: node, Spans: spans}
}

// NopOp creates a nop operation.
func NopOp(length int) Operation {
	return Operation{Op: OpNop, NopLen: length}
}
