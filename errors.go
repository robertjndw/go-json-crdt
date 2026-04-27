package crdt

import "errors"

// ErrNodeNotFound is returned when a node ID does not exist in the document index.
var ErrNodeNotFound = errors.New("crdt: node not found")

// ErrWrongNodeType is returned when a node exists but is not the expected type.
var ErrWrongNodeType = errors.New("crdt: wrong node type")
