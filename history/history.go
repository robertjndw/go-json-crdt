// Package history loads, compares and restores earlier versions of a document.
//
// It works on what the application has stored: checkpoints, and the patches that
// were committed after them. An old version must never replace the state of a live
// document, since the edits of everybody who is still connected refer to nodes and
// characters that the old state does not have. Restore instead makes a new edit
// that brings the old content back, and which merges like any other.
package history

import (
	"errors"
	"fmt"

	crdt "github.com/robertjndw/go-json-crdt"
	"github.com/robertjndw/go-json-crdt/observe"
)

var (
	// ErrMissingRevision is returned if the entries do not lead to a revision.
	ErrMissingRevision = errors.New("history: missing revision")
	// ErrTxNotEmpty is returned if Restore is combined with other edits.
	ErrTxNotEmpty = errors.New("history: restore needs a transaction of its own")
)

// Checkpoint is a stored snapshot. The zero value is the empty document; at any
// later revision, there has to be a snapshot.
type Checkpoint struct {
	Rev      uint64
	Snapshot []byte
	Meta     any // for the application, for example the author or a title
}

// Entry is a stored patch, which led to revision Rev.
type Entry struct {
	Rev   uint64
	Patch *crdt.Patch
	Meta  any // for the application
}

// Checkout returns the document at a revision. The entries must be in order, and
// include all from the checkpoint to the revision; others are ignored. decode
// reads the snapshot, for example crdt.UnmarshalModelVerbose. It may be nil if
// there is none.
//
// The result is for reading only: it uses the session ID of the server.
func Checkout(from Checkpoint, entries []Entry, rev uint64, decode func(snapshot []byte, sessionID uint64) (*crdt.Model, error)) (*crdt.Model, error) {
	if rev < from.Rev {
		return nil, fmt.Errorf("%w: %d is before the checkpoint at %d", ErrMissingRevision, rev, from.Rev)
	}
	m := crdt.NewServerModel(1)
	switch {
	case from.Snapshot == nil && from.Rev > 0:
		return nil, fmt.Errorf("history: checkpoint %d has no snapshot", from.Rev)
	case from.Snapshot != nil && decode == nil:
		return nil, fmt.Errorf("history: no function to decode checkpoint %d", from.Rev)
	case from.Snapshot != nil:
		var err error
		if m, err = decode(from.Snapshot, crdt.SessionServer); err != nil {
			return nil, fmt.Errorf("history: checkpoint %d: %w", from.Rev, err)
		}
	}
	at := from.Rev
	for _, e := range entries {
		if e.Rev <= at {
			continue
		}
		if at == rev || e.Rev != at+1 {
			break
		}
		if err := m.Apply(e.Patch); err != nil {
			return nil, fmt.Errorf("history: revision %d: %w", e.Rev, err)
		}
		at = e.Rev
	}
	if at != rev {
		return nil, fmt.Errorf("%w: %d", ErrMissingRevision, at+1)
	}
	return m, nil
}

// Diff returns the changes that lead from the view of one version of a document
// to that of another, in either direction. See observe.PathIndex.Apply for how to
// read them. Node IDs of events may refer to nodes that exist in neither version.
func Diff(from, to *crdt.Model) ([]observe.Event, error) {
	doc := crdt.NewDocumentFromModel(from.Clone())
	p, err := doc.BuildPatch(Restore(to))
	if err != nil || p == nil {
		return nil, err
	}
	return observe.NewPathIndex(doc.Model()).Apply(p)
}
