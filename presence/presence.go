// Package presence shares short-lived information about who is connected: names,
// the field somebody is in, selections. It is deliberately separate from the
// document, so that moving a cursor never ends up in the version history.
//
// Every participant regularly publishes its own state, see Store.Set. The others
// keep the latest one of each and forget it if nothing is heard for a while.
// Messages may be lost, reordered and duplicated.
package presence

import (
	"errors"
	"math"
	"slices"
	"sync"
	"time"

	crdt "github.com/robertjndw/go-json-crdt"
	"github.com/robertjndw/go-json-crdt/observe"
)

var (
	// ErrInvalidUpdate is returned for malformed updates.
	ErrInvalidUpdate = errors.New("presence: invalid update")
	// ErrForeignUpdate is returned if a client sends the state of somebody else.
	ErrForeignUpdate = errors.New("presence: update about another peer")
)

// State is what a peer tells about itself. All fields are optional.
type State struct {
	User      any          // defined by the application, see crdt.MarshalCBOR for the types
	Path      observe.Path // the active field; nil if there is none
	Selection *crdt.Selection
}

func (s *State) clone() *State {
	out := State{User: cloneValue(s.User), Path: slices.Clone(s.Path)}
	if s.Selection != nil {
		selection := *s.Selection
		out.Selection = &selection
	}
	return &out
}

// cloneValue copies whatever can be modified in a value that has a CBOR encoding.
func cloneValue(v any) any {
	switch v := v.(type) {
	case []byte:
		return slices.Clone(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = cloneValue(v[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key := range v {
			out[key] = cloneValue(v[key])
		}
		return out
	}
	return v
}

// Peer is the state of a peer as known locally.
type Peer struct {
	State
	UpdatedAt time.Time // on the local clock
}

// Store holds the state of all peers, by session ID. It is safe for concurrent
// use.
type Store struct {
	ttl time.Duration
	now func() time.Time

	mu    sync.Mutex
	peers map[uint64]entry
}

type entry struct {
	version uint64 // only ever compared to other versions of the same peer
	state   *State // nil if the peer is gone; kept to recognize late messages
	at      time.Time
}

// NewStore creates a store that forgets peers after the given time without an
// update. Clients should call Set at least twice in that period.
func NewStore(ttl time.Duration) *Store {
	return &Store{ttl: ttl, now: time.Now, peers: make(map[uint64]entry)}
}

// Set changes the state of the local peer and returns the update to send to the
// others.
func (s *Store) Set(sessionID uint64, state State) ([]byte, error) {
	return s.publish(sessionID, &state)
}

// Leave removes the local peer and returns the update to send to the others. A
// server calls it for a client that has disconnected.
func (s *Store) Leave(sessionID uint64) ([]byte, error) {
	return s.publish(sessionID, nil)
}

func (s *Store) publish(sessionID uint64, state *State) ([]byte, error) {
	if sessionID > maxInteger {
		return nil, crdt.ErrNotEncodable // others would refuse the update
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Based on the time, so that it still increases after the entry was forgotten.
	// Not so when leaving: the clock of a server may be ahead of that of the client,
	// which would be ignored for a while when it comes back.
	known, ok := s.peers[sessionID]
	version := known.version + 1
	if state != nil || !ok {
		version = max(version, uint64(max(s.now().UnixMilli(), 0)))
	}
	version = min(version, maxInteger) // others would refuse the update
	update, err := crdt.MarshalCBOR([]any{encodeEntry(sessionID, version, state)})
	if err != nil {
		return nil, err
	}
	if state != nil {
		state = state.clone() // the original belongs to the caller
	}
	s.peers[sessionID] = entry{version, state, s.now()}
	return update, nil
}

// Encode returns an update with the state of all peers, for somebody who has just
// connected.
func (s *Store) Encode() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := []any{}
	for _, id := range s.active() {
		entries = append(entries, encodeEntry(id, s.peers[id].version, s.peers[id].state))
	}
	return crdt.MarshalCBOR(entries)
}

// Apply merges an update from a trusted source, usually the server, and returns
// the peers whose state has changed.
func (s *Store) Apply(update []byte) (changed []uint64, err error) {
	return s.apply(update, nil)
}

// ApplyFrom is Apply for a server that receives an update from a client. It fails
// if the update is about anybody else. sessionID must be known from the
// connection, not from the message.
func (s *Store) ApplyFrom(sessionID uint64, update []byte) (changed []uint64, err error) {
	return s.apply(update, &sessionID)
}

func (s *Store) apply(update []byte, only *uint64) ([]uint64, error) {
	raw, err := crdt.UnmarshalCBOR(update)
	if err != nil {
		return nil, err
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, ErrInvalidUpdate
	}
	received := make(map[uint64]entry, len(list))
	for _, item := range list {
		id, e, ok := decodeEntry(item)
		if !ok {
			return nil, ErrInvalidUpdate
		}
		if only != nil && id != *only {
			return nil, ErrForeignUpdate
		}
		if only != nil && e.version == maxInteger {
			return nil, ErrInvalidUpdate // Leave could not exceed it
		}
		if known, ok := received[id]; !ok || e.version > known.version {
			received[id] = e
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	var changed []uint64
	for id, e := range received {
		if known, ok := s.peers[id]; ok && known.version >= e.version {
			continue
		}
		e.at = s.now()
		s.peers[id] = e
		changed = append(changed, id)
	}
	slices.Sort(changed)
	return changed, nil
}

// Prune forgets peers that have not been heard of for too long, and returns them.
// Call it every now and then.
func (s *Store) Prune() (gone []uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, e := range s.peers {
		if !s.expired(e) {
			continue
		}
		if e.state == nil {
			delete(s.peers, id)
			continue
		}
		// Keep the version for another period: somebody else may not have noticed
		// yet, and still pass on the last state.
		s.peers[id] = entry{version: e.version, at: s.now()}
		gone = append(gone, id)
	}
	slices.Sort(gone)
	return gone
}

// Peers returns all active peers, including the local one.
func (s *Store) Peers() map[uint64]Peer {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[uint64]Peer)
	for _, id := range s.active() {
		out[id] = Peer{*s.peers[id].state.clone(), s.peers[id].at}
	}
	return out
}

func (s *Store) expired(e entry) bool { return s.now().Sub(e.at) > s.ttl }

func (s *Store) active() []uint64 {
	var ids []uint64
	for id, e := range s.peers {
		if e.state != nil && !s.expired(e) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// An update is a CBOR array of [session ID, version, state]. The state is null, or
// [user, path or null, selection or null].

func encodeEntry(id, version uint64, state *State) any {
	if state == nil {
		return []any{id, version, nil}
	}
	var path, selection any
	if state.Path != nil {
		segments := make([]any, len(state.Path))
		for i, seg := range state.Path {
			if seg.IsIndex {
				segments[i] = seg.Index
			} else {
				segments[i] = seg.Key
			}
		}
		path = segments
	}
	if state.Selection != nil {
		selection, _ = state.Selection.MarshalBinary() // never fails
	}
	return []any{id, version, []any{state.User, path, selection}}
}

const maxInteger = 1<<53 - 1

// integer accepts only what is still the same after encoding it again. Otherwise a
// client could make the state of everybody unreadable.
func integer(v any) (int64, bool) {
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || math.Abs(f) > maxInteger {
		return 0, false
	}
	return int64(f), true
}

func decodeEntry(raw any) (id uint64, e entry, ok bool) {
	tuple, _ := raw.([]any)
	if len(tuple) != 3 {
		return 0, e, false
	}
	idValue, ok1 := integer(tuple[0])
	version, ok2 := integer(tuple[1])
	if !ok1 || !ok2 || idValue < 0 || version < 0 {
		return 0, e, false
	}
	id, e.version = uint64(idValue), uint64(version)
	if tuple[2] == nil {
		return id, e, true
	}
	fields, _ := tuple[2].([]any)
	if len(fields) != 3 {
		return 0, e, false
	}
	e.state = &State{User: fields[0]}
	switch path := fields[1].(type) {
	case nil:
	case []any:
		e.state.Path = observe.Path{}
		for _, seg := range path {
			switch seg := seg.(type) {
			case string:
				e.state.Path = append(e.state.Path, observe.Key(seg))
			case float64:
				index, ok := integer(seg)
				if !ok {
					return 0, e, false
				}
				e.state.Path = append(e.state.Path, observe.Index(int(index)))
			default:
				return 0, e, false
			}
		}
	default:
		return 0, e, false
	}
	switch selection := fields[2].(type) {
	case nil:
	case []byte:
		e.state.Selection = &crdt.Selection{}
		if e.state.Selection.UnmarshalBinary(selection) != nil {
			return 0, e, false
		}
	default:
		return 0, e, false
	}
	return id, e, true
}
