// Package sync keeps the replicas of a central server and its clients in sync,
// while the server may refuse individual patches.
//
// # Protocol
//
// A client applies its edits immediately and sends the patches to the server. The
// server either commits a patch, assigning the next revision number, or rejects
// it. Commits go to all clients, including the author, for whom they are the
// acknowledgement. Rejections go to the author only.
//
//   - ServerSession.Submit returned a Commit: broadcast it, clients call Receive.
//   - The error is ErrRejected: tell the author, who calls Reject.
//   - The error is ErrMissingDependency: nothing was decided. The author sends the
//     patch again, at the latest when it reconnects, see ClientSession.Pending.
//
// Messages may be delayed, reordered and duplicated.
//
// # Why the server does not rewrite IDs
//
// Patches keep the (session, sequence) IDs chosen by the client. The server only
// adds a revision, which orders delivery but plays no role in merging. The
// alternative is a server clock that re-issues all operations under the server's
// own session ID, giving a single linear sequence of short IDs. But a client has
// usually sent, and shown to the user, further patches that refer to the old IDs
// by the time it learns the new ones. Both sides then have to translate every
// patch in flight, every cursor and every node ID held by the application, for as
// long as an old reference might still turn up; one missed translation loses text
// without an error. With stable IDs there is nothing to translate, and because
// patches commute, a client can apply a remote patch on top of its own
// unconfirmed ones and get the same result as the server.
//
// The price: of two concurrent writes to the same key, the one with the higher
// logical timestamp wins, which is not always the one the server saw last.
package sync

import (
	"errors"
	"fmt"
	gosync "sync"

	crdt "github.com/robertjndw/go-json-crdt"
	"github.com/robertjndw/go-json-crdt/observe"
)

var (
	// ErrRejected is returned when a patch is refused for good. It wraps the
	// error of the policy, if that was the reason.
	ErrRejected = errors.New("sync: patch rejected")
	// ErrInvalidPatch is the reason for refusing a malformed patch.
	ErrInvalidPatch = errors.New("sync: invalid patch")
)

const (
	// maxSeq is the largest integer that JavaScript peers represent exactly.
	maxSeq = 1<<53 - 1
	// maxLead limits how far ahead of the server a client's clock may be.
	// All clocks follow the highest sequence number seen, so without a limit a
	// single patch could use up the numbers of the whole document.
	maxLead = 1 << 32
)

// Commit is a patch that has been accepted by the server.
type Commit struct {
	Rev   uint64
	Patch *crdt.Patch
}

// Policy decides whether a patch may be committed. paths are the locations that
// it would change, see observe.PathIndex.InspectPatch; compare them to a lock
// with observe.Path.Overlaps. It runs while the session is locked, so it must not
// call methods of the ServerSession.
type Policy func(paths []observe.Path, p *crdt.Patch) error

// ServerSession owns the authoritative copy of a document. It is safe for
// concurrent use.
type ServerSession struct {
	mu    gosync.Mutex
	doc   *crdt.Document
	index *observe.PathIndex
	rev   uint64

	// Remembers the outcome for every patch, so that a resent patch gets the same
	// answer. In particular, a rejected patch must not slip in after the lock was
	// released: its author has already discarded it.
	// ponytail: grows with the number of patches, like the document itself; prune
	// by age if sessions live long enough for this to matter.
	decided map[crdt.ID]decision
}

type decision struct {
	commit Commit
	err    error
}

// NewServerSession starts a session with a document at the given revision. The
// model must use the server clock: create it with crdt.NewServerModel, or decode
// a snapshot with crdt.SessionServer as session ID. The session takes ownership.
func NewServerSession(m *crdt.Model, rev uint64) (*ServerSession, error) {
	if m.Clock.SessionID != crdt.SessionServer {
		return nil, fmt.Errorf("sync: model belongs to session %d instead of the server", m.Clock.SessionID)
	}
	return &ServerSession{
		doc:     crdt.NewDocumentFromModel(m),
		index:   observe.NewPathIndex(m),
		rev:     rev,
		decided: make(map[crdt.ID]decision),
	}, nil
}

// Submit commits a client's patch unless policy, which may be nil, refuses it.
// See the package documentation for how to handle the result. Submitting a patch
// again returns the original outcome.
//
// sessionID is the session of the client the patch came from, as established when
// it connected. Never take it from the patch: clients could then speak for each
// other.
func (s *ServerSession) Submit(sessionID uint64, p *crdt.Patch, policy Policy) (Commit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Must not leave a decision behind that affects the real owner of the ID.
	if err := s.validate(sessionID, p); err != nil {
		return Commit{}, fmt.Errorf("%w: %w", ErrRejected, err)
	}
	if d, ok := s.decided[p.ID]; ok {
		return d.commit, d.err
	}
	if err := CheckDependencies(s.doc.Model(), p); err != nil {
		return Commit{}, err
	}
	paths, err := s.index.InspectPatch(p)
	if err == nil && policy != nil {
		err = policy(paths, p)
	}
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrRejected, err)
		s.decided[p.ID] = decision{err: err}
		return Commit{}, err
	}
	return s.commit(p)
}

// Edit commits a change made by the server itself, for example generated text.
// It bypasses the policy. The Commit has a nil Patch if fn did nothing.
func (s *ServerSession) Edit(fn func(tx *crdt.Tx) error) (Commit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.doc.BuildPatch(fn)
	if err != nil || p == nil {
		return Commit{Rev: s.rev}, err
	}
	return s.commit(p)
}

func (s *ServerSession) commit(p *crdt.Patch) (Commit, error) {
	if err := s.doc.ApplyPatch(p); err != nil {
		return Commit{}, fmt.Errorf("%w: %w", ErrRejected, err)
	}
	s.index.Update(p)
	s.rev++
	c := Commit{Rev: s.rev, Patch: p}
	s.decided[p.ID] = decision{commit: c}
	return c, nil
}

// validate checks what Model.Apply takes for granted.
func (s *ServerSession) validate(sessionID uint64, p *crdt.Patch) error {
	if p == nil || len(p.Ops) == 0 {
		return fmt.Errorf("%w: no operations", ErrInvalidPatch)
	}
	if p.ID.SessionID < crdt.MinSessionID || p.ID.SessionID > maxSeq {
		return fmt.Errorf("%w: session ID %d", ErrInvalidPatch, p.ID.SessionID)
	}
	if p.ID.SessionID != sessionID {
		return fmt.Errorf("%w: from session %d with an ID of session %d", ErrInvalidPatch, sessionID, p.ID.SessionID)
	}
	if p.ID.Seq == 0 || p.ID.Seq > s.doc.Model().Clock.Seq+maxLead {
		return fmt.Errorf("%w: sequence number %d", ErrInvalidPatch, p.ID.Seq)
	}
	next := p.ID
	for i := range p.Ops {
		if p.Ops[i].ID != next {
			return fmt.Errorf("%w: operation %d has ID %v instead of %v", ErrInvalidPatch, i, p.Ops[i].ID, next)
		}
		next = next.Tick(uint64(p.Ops[i].Span()))
		if next.Seq > min(p.ID.Seq+maxLead, maxSeq) {
			return fmt.Errorf("%w: too long", ErrInvalidPatch)
		}
	}
	return nil
}

// Snapshot returns a copy of the document and its revision, for a client that
// connects or for storage.
func (s *ServerSession) Snapshot() (*crdt.Model, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.doc.Model().Clone(), s.rev
}

// View returns the current JSON view of the document.
func (s *ServerSession) View() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.doc.View()
}
