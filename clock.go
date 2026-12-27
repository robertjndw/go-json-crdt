// Package crdt implements the JSON CRDT and JSON CRDT Patch specifications.
// It provides conflict-free replicated data types for JSON-like documents
// that can be concurrently edited by multiple clients and merged deterministically.
package crdt

import (
	"fmt"
	"strconv"
)

// MinSessionID is the minimum session ID that can be assigned to a client.
// Session IDs below this value are reserved for internal use.
const MinSessionID = 0x10000 // 65536

// Reserved session IDs for internal use.
const (
	SessionSystem uint64 = 0 // Used for ORIGIN / root node
	SessionServer uint64 = 1 // Used in centralized server mode
)

// ID represents a logical timestamp, which is a globally unique identifier
// composed of a session ID and a sequence counter. Logical timestamps are
// used to identify CRDT nodes, order concurrent edits, and timestamp metadata.
type ID struct {
	// SessionID is a globally unique identifier assigned to each client.
	// It is a 53-bit positive integer. The first 65,535 values are reserved.
	SessionID uint64
	// Seq is a non-negative sequence counter that increments each time
	// a new logical timestamp is generated for a given session ID.
	Seq uint64
}

// ZeroID is the zero/default logical timestamp used for the root node.
var ZeroID = ID{SessionID: 0, Seq: 0}

// NewID creates a new logical timestamp from a session ID and sequence number.
func NewID(sessionID, seq uint64) ID {
	return ID{SessionID: sessionID, Seq: seq}
}

// Compare compares two logical timestamps.
// Returns -1 if a < b, 0 if a == b, 1 if a > b.
// Timestamps are compared by sequence number first, then by session ID.
func (a ID) Compare(b ID) int {
	if a.Seq != b.Seq {
		if a.Seq < b.Seq {
			return -1
		}
		return 1
	}
	if a.SessionID != b.SessionID {
		if a.SessionID < b.SessionID {
			return -1
		}
		return 1
	}
	return 0
}

// GreaterThan returns true if a is greater than b.
func (a ID) GreaterThan(b ID) bool {
	return a.Compare(b) > 0
}

// LessThan returns true if a is less than b.
func (a ID) LessThan(b ID) bool {
	return a.Compare(b) < 0
}

// Equal returns true if a equals b.
func (a ID) Equal(b ID) bool {
	return a.SessionID == b.SessionID && a.Seq == b.Seq
}

// IsZero returns true if the ID is the zero timestamp.
func (a ID) IsZero() bool {
	return a.SessionID == 0 && a.Seq == 0
}

// Tick returns a new ID with the sequence number incremented by delta.
func (a ID) Tick(delta uint64) ID {
	return ID{SessionID: a.SessionID, Seq: a.Seq + delta}
}

// String returns a human-readable representation of the logical timestamp.
func (a ID) String() string {
	b := make([]byte, 0, 41) // two numbers of up to 20 digits
	b = strconv.AppendUint(b, a.SessionID, 10)
	b = append(b, '.')
	return string(strconv.AppendUint(b, a.Seq, 10))
}

// Clock represents a logical clock for a single session in a JSON CRDT document.
// It tracks the current sequence number and can generate new timestamps.
type Clock struct {
	SessionID uint64
	Seq       uint64
}

// NewClock creates a new logical clock with the given session ID.
// The sequence counter starts at 1 (0 is reserved for the root node).
// Panics if sessionID is below MinSessionID (reserved for internal use).
func NewClock(sessionID uint64) *Clock {
	if sessionID < MinSessionID {
		panic(fmt.Sprintf("crdt: session ID %d is below minimum %d (reserved for internal use)", sessionID, MinSessionID))
	}
	return &Clock{
		SessionID: sessionID,
		Seq:       1,
	}
}

// Next generates the next logical timestamp and advances the clock.
func (c *Clock) Next() ID {
	id := ID{SessionID: c.SessionID, Seq: c.Seq}
	c.Seq++
	return id
}

// Advance advances the clock by the given number of ticks and returns
// the ID at the start of the advancement.
func (c *Clock) Advance(ticks uint64) ID {
	id := ID{SessionID: c.SessionID, Seq: c.Seq}
	c.Seq += ticks
	return id
}

// Observe updates the clock to be at least as recent as the observed timestamp.
// This implements the rule where the sequence counter jumps to the maximum
// observed value from remote clients.
func (c *Clock) Observe(id ID) {
	if id.Seq >= c.Seq {
		c.Seq = id.Seq + 1
	}
}

// CurrentID returns the current ID without advancing the clock.
func (c *Clock) CurrentID() ID {
	return ID{SessionID: c.SessionID, Seq: c.Seq}
}

// NewServerClock creates a clock for centralized server mode.
// Server clocks use SessionServer (1) as SID, which is below MinSessionID.
func NewServerClock(startTime uint64) *Clock {
	if startTime == 0 {
		startTime = 1
	}
	return &Clock{
		SessionID: SessionServer,
		Seq:       startTime,
	}
}

// ClockVector extends Clock with peer tracking for multi-peer scenarios.
// It tracks the latest observed sequence number for each remote session,
// enabling causality checking and proper merge semantics.
type ClockVector struct {
	*Clock
	Peers map[uint64]uint64 // remote sessionID -> latest observed seq
}

// NewClockVector creates a new ClockVector with the given session ID.
// Panics if sessionID is below MinSessionID (reserved for internal use).
func NewClockVector(sessionID uint64) *ClockVector {
	return &ClockVector{
		Clock: NewClock(sessionID),
		Peers: make(map[uint64]uint64),
	}
}

// Observe updates the local clock and tracks the remote peer's latest sequence.
func (cv *ClockVector) Observe(id ID) {
	cv.Clock.Observe(id)
	if id.SessionID != cv.SessionID {
		if current, ok := cv.Peers[id.SessionID]; !ok || id.Seq > current {
			cv.Peers[id.SessionID] = id.Seq
		}
	}
}

// Fork creates a new ClockVector with a different session ID,
// preserving peer knowledge. The original session is added to the new peers.
func (cv *ClockVector) Fork(newSessionID uint64) *ClockVector {
	newCV := NewClockVector(newSessionID)
	newCV.Clock.Seq = cv.Clock.Seq
	for sid, seq := range cv.Peers {
		newCV.Peers[sid] = seq
	}
	newCV.Peers[cv.SessionID] = cv.Clock.Seq - 1
	return newCV
}

// Clone creates a deep copy of the ClockVector with the same session ID.
func (cv *ClockVector) Clone() *ClockVector {
	newCV := &ClockVector{
		Clock: &Clock{SessionID: cv.SessionID, Seq: cv.Seq},
		Peers: make(map[uint64]uint64, len(cv.Peers)),
	}
	for sid, seq := range cv.Peers {
		newCV.Peers[sid] = seq
	}
	return newCV
}
