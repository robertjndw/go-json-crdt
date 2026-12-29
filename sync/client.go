package sync

import (
	"fmt"
	"slices"

	crdt "github.com/robertjndw/go-json-crdt"
	"github.com/robertjndw/go-json-crdt/observe"
)

// ClientSession is a client's replica. Edits show up immediately and remain
// pending until the server has committed or rejected them. It is not safe for
// concurrent use.
type ClientSession struct {
	confirmed *crdt.Model            // state of the server at rev
	rev       uint64                 //
	early     map[uint64]*crdt.Patch // commits that arrived before their predecessors
	pending   []*crdt.Patch          // own patches without an answer, oldest first

	local *crdt.Document // confirmed + pending
	index *observe.PathIndex
}

// NewClientSession creates a session from a snapshot of the server's document at
// the given revision and takes ownership of it. Every session needs a new,
// random session ID: reusing one, even after a restart of the same client, can
// assign IDs a second time.
//
// It fails with observe.ErrTooComplex if just reading the snapshot could exhaust
// the memory, see observe.PathIndex.Check.
func NewClientSession(sessionID uint64, snapshot *crdt.Model, rev uint64) (*ClientSession, error) {
	c := &ClientSession{confirmed: snapshot, rev: rev, early: make(map[uint64]*crdt.Patch)}
	c.setLocal(crdt.NewDocumentFromModel(snapshot).Fork(sessionID))
	if err := c.index.Check(); err != nil {
		return nil, fmt.Errorf("sync: snapshot: %w", err)
	}
	return c, nil
}

func (c *ClientSession) setLocal(doc *crdt.Document) {
	c.local = doc
	c.index = observe.NewPathIndex(doc.Model())
}

// View returns the JSON view including pending edits.
func (c *ClientSession) View() any { return c.local.View() }

// Model gives read access to the nodes, for instance to resolve anchors. It must
// not be modified, and is replaced by Reject and Resync.
func (c *ClientSession) Model() *crdt.Model { return c.local.Model() }

// Rev returns the last server revision that has been applied.
func (c *ClientSession) Rev() uint64 { return c.rev }

// Pending returns the patches that the server has not answered yet, oldest
// first. It is always safe to send them again.
func (c *ClientSession) Pending() []*crdt.Patch { return slices.Clone(c.pending) }

// Edit applies a local change and returns the patch to send to the server, and
// what changed in the view. The patch is nil if fn did nothing.
//
// A patch is accepted or rejected as a whole, so unrelated changes should be
// separate edits.
func (c *ClientSession) Edit(fn func(tx *crdt.Tx) error) (*crdt.Patch, []observe.Event, error) {
	p, err := c.local.BuildPatch(fn)
	if err != nil || p == nil {
		return nil, nil, err
	}
	events, err := c.index.Apply(p)
	if err != nil {
		return nil, nil, err
	}
	c.pending = append(c.pending, p)
	return p, events, nil
}

// Receive processes a commit from the server, be it a remote patch or the
// confirmation of an own one, and returns what changed in the view. A commit that
// arrives early takes effect once its predecessors are there; if they never
// arrive, use Resync.
func (c *ClientSession) Receive(commit Commit) ([]observe.Event, error) {
	if commit.Patch == nil {
		return nil, crdt.ErrNilPatch
	}
	if commit.Rev <= c.rev {
		c.settle(commit.Patch.ID)
		return nil, nil
	}
	c.early[commit.Rev] = commit.Patch
	return c.advance()
}

// advance applies the commits that are next in line.
func (c *ClientSession) advance() ([]observe.Event, error) {
	var events []observe.Event
	for p := c.early[c.rev+1]; p != nil; p = c.early[c.rev+1] {
		// Patches commute, so there is no need to undo the pending ones first. An
		// own patch is already part of the local state and changes nothing.
		changed, err := c.index.Apply(p)
		if err != nil {
			return events, err
		}
		if err := c.confirmed.Apply(p); err != nil {
			return events, err
		}
		events = append(events, changed...)
		c.rev++
		delete(c.early, c.rev)
		c.settle(p.ID)
	}
	return events, nil
}

// settle removes a confirmed patch from the pending ones.
func (c *ClientSession) settle(id crdt.ID) {
	c.pending = slices.DeleteFunc(c.pending, func(p *crdt.Patch) bool { return p.ID == id })
}

// Reject undoes a pending patch that the server has refused, together with all
// later ones that build on it, such as further typing in the same text. It
// returns the discarded patches, so that the user can be told. If there are any,
// the view has to be read again. Independent edits are kept.
func (c *ClientSession) Reject(id crdt.ID) ([]*crdt.Patch, error) {
	var lost, kept []*crdt.Patch
	var lostIDs []crdt.IDSpan
	for _, p := range c.pending {
		if p.ID == id || dependsOn(p, lostIDs) {
			lost = append(lost, p)
			lostIDs = crdt.NormalizeSpans(append(lostIDs, idsOf(p)))
		} else {
			kept = append(kept, p)
		}
	}
	if len(lost) == 0 {
		return nil, nil
	}
	c.pending = kept
	return lost, c.rebuild()
}

// Resync replaces the confirmed state by a new snapshot, after commits were
// missed. Pending patches are kept and should be sent again. The view has to be
// read again. A snapshot that is older than the current state is ignored: the
// missing commits have arrived in the meantime. One that NewClientSession would
// refuse is an error, and changes nothing.
func (c *ClientSession) Resync(snapshot *crdt.Model, rev uint64) error {
	if rev < c.rev {
		return nil
	}
	if err := observe.NewPathIndex(snapshot).Check(); err != nil {
		return fmt.Errorf("sync: snapshot: %w", err)
	}
	c.confirmed, c.rev = snapshot, rev
	for early := range c.early {
		if early <= rev {
			delete(c.early, early)
		}
	}
	if err := c.rebuild(); err != nil {
		return err
	}
	_, err := c.advance()
	return err
}

// rebuild recreates the local state from the confirmed one.
func (c *ClientSession) rebuild() error {
	clock := *c.local.Model().Clock
	doc := crdt.NewDocumentFromModel(c.confirmed).Fork(clock.SessionID)
	// Never go back: the IDs of discarded patches are known to the server.
	doc.Model().Clock.Seq = max(doc.Model().Clock.Seq, clock.Seq)
	for _, p := range c.pending {
		if err := doc.ApplyPatch(p); err != nil {
			return err
		}
	}
	c.setLocal(doc)
	return nil
}
