package crdt

import "errors"

// ErrNilPatch is returned when a nil patch is applied.
var ErrNilPatch = errors.New("crdt: nil patch")

// ErrNodeNotFound is returned when a node ID does not exist in the document index.
var ErrNodeNotFound = errors.New("crdt: node not found")

// ErrWrongNodeType is returned when a node exists but is not the expected type.
var ErrWrongNodeType = errors.New("crdt: wrong node type")

// ErrNodeTooOld is returned for a reference that would have no effect: a node can
// only refer to nodes that were created after it, and a reference is only replaced
// by one to a younger node.
var ErrNodeTooOld = errors.New("crdt: node is too old to be referred to from here")

// ErrEmptyInput is returned when an operation requires non-empty data but receives none.
var ErrEmptyInput = errors.New("crdt: empty input")

// ErrOffsetOutOfRange is returned when an offset or range exceeds a sequence.
var ErrOffsetOutOfRange = errors.New("crdt: offset out of range")

// ErrSurrogateBoundary is returned when an offset would cut a UTF-16 surrogate
// pair (such as an emoji) in half.
var ErrSurrogateBoundary = errors.New("crdt: offset inside a surrogate pair")

// ErrTxInterference is returned when a transaction function modifies the
// document directly, or calls Flush, instead of only using its Tx.
var ErrTxInterference = errors.New("crdt: document modified during transaction")

// ErrNilModel is returned when a nil model is encoded.
var ErrNilModel = errors.New("crdt: model is nil")

// ErrReservedSession is returned when a session ID below MinSessionID is used for
// anything but the server.
var ErrReservedSession = errors.New("crdt: reserved session ID")

// ErrIndexOutOfRange is returned when a vector index is outside the valid range [0, 255].
var ErrIndexOutOfRange = errors.New("crdt: index out of range [0, 255]")
