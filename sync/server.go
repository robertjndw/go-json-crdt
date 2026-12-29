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
//   - Any other error, such as ErrMissingDependency or a failure to reach the
//     database: nothing was decided and nothing has changed. The patch has to be
//     submitted again, by the server or by the author, see ClientSession.Pending.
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
	"math"
	gosync "sync"

	crdt "github.com/robertjndw/go-json-crdt"
	"github.com/robertjndw/go-json-crdt/observe"
)

var (
	// ErrRejected means that a patch is refused for good. Policies wrap it to
	// reject a patch:
	//
	//	return fmt.Errorf("%w: title is locked", sync.ErrRejected)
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
	// maxOps and maxItems limit what takes work without using up sequence
	// numbers, or a lot in relation to them: operations, and the spans, entries and
	// array elements inside of them.
	maxOps   = 1 << 16
	maxItems = 1 << 16
	// maxNesting is for constants; observe limits how deeply nodes are nested.
	// Browsers cannot display more than a few thousand levels.
	maxNesting = 1000
)

// Commit is a patch that has been accepted by the server.
type Commit struct {
	Rev   uint64
	Patch *crdt.Patch
}

// Policy decides whether a patch may be committed. paths are the locations that
// it would change, see observe.PathIndex.InspectPatch; compare them to a lock
// with observe.Path.Overlaps.
//
// Returning an error that wraps ErrRejected refuses the patch for good. Any other
// error only means that no decision could be made, for example because the locks
// could not be read, and the patch may be submitted again.
//
// It runs while the session is locked, so it must not call its methods.
type Policy func(paths []observe.Path, p *crdt.Patch) error

// Persist stores a commit before it takes effect. If it returns an error, the
// session remains as it was, and the revision number will be used again. When it
// returns nil, the commit must be durable, along with anything that has to change
// together with it. If the outcome is unknown, say after a timeout while
// committing a database transaction, load the session again from storage.
//
// It runs while the session is locked, so it must not call its methods.
type Persist func(Commit) error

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
	// The IDs in the rejected patches of each client. They will never exist.
	rejected map[uint64][]crdt.IDSpan
}

type decision struct {
	commit Commit
	err    error
}

// NewServerSession starts a session with a document at the given revision. The
// model must use the server clock: create it with crdt.NewServerModel, or decode
// a snapshot with crdt.SessionServer as session ID. The session takes ownership.
//
// It fails with observe.ErrTooComplex if just reading the document could exhaust
// the memory, see observe.PathIndex.Check. Documents that a session has produced
// always pass.
//
// After a restart, pass the commits that have been persisted, at least those that
// authors may not have heard of: they are in the document already, and only serve
// to answer patches that are submitted again. Without them, such a patch would be
// committed twice, or rejected although it is part of the document. Rejections are
// forgotten in any case, so a rejected patch is judged anew.
func NewServerSession(m *crdt.Model, rev uint64, persisted ...Commit) (*ServerSession, error) {
	if m.Clock.SessionID != crdt.SessionServer {
		return nil, fmt.Errorf("sync: model belongs to session %d instead of the server", m.Clock.SessionID)
	}
	index := observe.NewPathIndex(m)
	if err := index.Check(); err != nil {
		return nil, fmt.Errorf("sync: document: %w", err)
	}
	decided := make(map[crdt.ID]decision, len(persisted))
	for _, c := range persisted {
		if c.Patch == nil || c.Rev > rev {
			return nil, fmt.Errorf("sync: commit %d is not part of the document at revision %d", c.Rev, rev)
		}
		decided[c.Patch.ID] = decision{commit: c}
	}
	return &ServerSession{
		doc:      crdt.NewDocumentFromModel(m),
		index:    index,
		rev:      rev,
		decided:  decided,
		rejected: make(map[uint64][]crdt.IDSpan),
	}, nil
}

// Submit commits a client's patch, unless policy refuses it or persist fails. Both
// may be nil. See the package documentation for how to handle the result.
// Submitting a patch again after a decision returns the original outcome, without
// calling policy or persist; after a restart, see NewServerSession. A patch that
// builds on a rejected one is rejected as well.
//
// sessionID is the session of the client the patch came from, as established when
// it connected. Never take it from the patch: clients could then speak for each
// other.
func (s *ServerSession) Submit(sessionID uint64, p *crdt.Patch, policy Policy, persist Persist) (Commit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Must not leave a decision behind that affects the real owner of the ID.
	if err := s.validate(sessionID, p); err != nil {
		return Commit{}, fmt.Errorf("%w: %w", ErrRejected, err)
	}
	if d, ok := s.decided[p.ID]; ok {
		return d.commit, d.err
	}
	c, err := s.decide(p, policy, persist)
	if err == nil || errors.Is(err, ErrRejected) {
		s.decided[p.ID] = decision{commit: c, err: err}
	}
	if errors.Is(err, ErrRejected) {
		s.rejected[sessionID] = crdt.NormalizeSpans(append(s.rejected[sessionID], idsOf(p)))
	}
	return c, err
}

func (s *ServerSession) decide(p *crdt.Patch, policy Policy, persist Persist) (Commit, error) {
	if dependsOn(p, s.rejected[p.ID.SessionID]) {
		return Commit{}, fmt.Errorf("%w: builds on a rejected patch", ErrRejected)
	}
	if err := CheckDependencies(s.doc.Model(), p); err != nil {
		return Commit{}, err
	}
	return s.commit(p, policy, persist)
}

// Edit commits a change made by the server itself, on top of the current state.
// With a policy, it is subject to the same rules as the patches of clients; a nil
// policy bypasses them. persist may be nil, too. Nothing is remembered about a
// failed edit. If fn did nothing, the Commit has a nil Patch and is not persisted.
func (s *ServerSession) Edit(fn func(tx *crdt.Tx) error, policy Policy, persist Persist) (Commit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.doc.BuildPatch(fn)
	if err != nil {
		return Commit{}, err
	}
	if p == nil {
		return Commit{Rev: s.rev}, nil
	}
	return s.commit(p, policy, persist)
}

// commit changes the session only after nothing can fail anymore.
func (s *ServerSession) commit(p *crdt.Patch, policy Policy, persist Persist) (Commit, error) {
	paths, err := s.index.InspectPatch(p)
	if err != nil {
		return Commit{}, fmt.Errorf("%w: %w", ErrRejected, err)
	}
	if policy != nil {
		if err := policy(paths, p); err != nil {
			return Commit{}, err
		}
	}
	c := Commit{Rev: s.rev + 1, Patch: p}
	if persist != nil {
		if err := persist(c); err != nil {
			if errors.Is(err, ErrRejected) { // only a policy can reject a patch
				return Commit{}, fmt.Errorf("sync: persisting revision %d: %v", c.Rev, err)
			}
			return Commit{}, fmt.Errorf("sync: persisting revision %d: %w", c.Rev, err)
		}
	}
	if err := s.doc.ApplyPatch(p); err != nil {
		return Commit{}, err // impossible, the patch is valid
	}
	s.index.Update(p)
	s.rev = c.Rev
	return c, nil
}

// validate checks what Model.Apply takes for granted.
func (s *ServerSession) validate(sessionID uint64, p *crdt.Patch) error {
	if err := p.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidPatch, err)
	}
	if len(p.Ops) == 0 {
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
	if len(p.Ops) > maxOps {
		return fmt.Errorf("%w: %d operations", ErrInvalidPatch, len(p.Ops))
	}
	if err := checkConstant(p.Meta, 0); err != nil {
		return fmt.Errorf("%w: metadata %w", ErrInvalidPatch, err)
	}
	next, items := p.ID, 0
	for i := range p.Ops {
		op := &p.Ops[i]
		if items += len(op.Spans) + len(op.ObjEntries) + len(op.VecEntries) + len(op.ArrData); items > maxItems {
			return fmt.Errorf("%w: too many spans, entries or elements", ErrInvalidPatch)
		}
		for _, s := range op.Spans {
			if s.Length < 0 || uint64(s.Length) > maxLead || s.ID.Seq > maxSeq {
				return fmt.Errorf("%w: timespan %v of length %d", ErrInvalidPatch, s.ID, s.Length)
			}
		}
		if err := checkConstant(op.Value, 0); err != nil {
			return fmt.Errorf("%w: constant %w", ErrInvalidPatch, err)
		}
		// Snapshots contain a clock for each session, even if it only occurs here.
		if id, ok := op.Value.(crdt.ID); ok && (id.SessionID > maxSeq || id.Seq > min(s.doc.Model().Clock.Seq+maxLead, maxSeq)) {
			return fmt.Errorf("%w: constant timestamp %v", ErrInvalidPatch, id)
		}
		if op.ID != next {
			return fmt.Errorf("%w: operation %d has ID %v instead of %v", ErrInvalidPatch, i, op.ID, next)
		}
		next = next.Tick(uint64(op.Span()))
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

var (
	errTooDeep   = errors.New("is nested too deeply")
	errNotFinite = errors.New("contains NaN or an infinite number")
)

// checkConstant makes sure that every codec can represent a value. JSON has neither
// NaN nor infinite numbers.
func checkConstant(v any, depth int) error {
	switch v := v.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return errNotFinite
		}
	case float32:
		return checkConstant(float64(v), depth)
	case []any:
		if depth >= maxNesting {
			return errTooDeep
		}
		for _, item := range v {
			if err := checkConstant(item, depth+1); err != nil {
				return err
			}
		}
	case map[string]any:
		if depth >= maxNesting {
			return errTooDeep
		}
		for _, item := range v {
			if err := checkConstant(item, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}
