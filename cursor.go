package crdt

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// AnchorBias selects the neighbor that an anchor sticks to.
type AnchorBias uint8

const (
	// BiasLeft sticks to the element before the position. Content inserted at
	// the position ends up behind the anchor. This is the usual choice for a caret.
	//
	// Once that element is deleted, content inserted at the position ends up before
	// the anchor instead: it follows the remaining element on the left, which comes
	// before the deleted one.
	BiasLeft AnchorBias = iota
	// BiasRight sticks to the element after the position. Content inserted at
	// the position pushes the anchor along.
	BiasRight
)

// Anchor is a position in a str, bin or arr node that stays in place while the
// content around it changes. It refers to an element by ID instead of counting
// elements, so any replica that has the element can resolve it.
//
// If ElemID equals NodeID there is no neighbor to stick to: the anchor is the
// very start (BiasLeft) or the very end (BiasRight) of the sequence, whatever
// is inserted there later.
type Anchor struct {
	NodeID ID
	ElemID ID
	Bias   AnchorBias
}

// Selection is a range between two anchors. Head is the moving end (the caret),
// so it precedes Anchor in a backward selection. A caret has Anchor == Head.
type Selection struct {
	Anchor Anchor
	Head   Anchor
}

// AnchorAt returns an anchor for an offset in a str (UTF-16 code units), bin
// (bytes) or arr (elements) node.
func AnchorAt(node Node, offset int, bias AnchorBias) (Anchor, error) {
	if bias > BiasRight {
		return Anchor{}, fmt.Errorf("crdt: invalid anchor bias %d", bias)
	}
	var elem ID
	var err error
	switch n := node.(type) {
	case *StrNode:
		if elem, err = rgaAnchor(n.ID, n.Chunks, offset, bias); err == nil && n.insideSurrogatePair(offset) {
			err = ErrSurrogateBoundary
		}
	case *BinNode:
		elem, err = rgaAnchor(n.ID, n.Chunks, offset, bias)
	case *ArrNode:
		elem, err = rgaAnchor(n.ID, n.Chunks, offset, bias)
	default:
		err = ErrWrongNodeType
	}
	if err != nil {
		return Anchor{}, err
	}
	return Anchor{NodeID: node.NodeID(), ElemID: elem, Bias: bias}, nil
}

// rgaAnchor returns the live element next to the offset, or nodeID at the edge.
func rgaAnchor[T any](nodeID ID, chunks []*RGAChunk[T], offset int, bias AnchorBias) (ID, error) {
	before, _, err := rgaResolveRange(nodeID, chunks, offset, 0)
	if err != nil || bias == BiasLeft {
		return before, err
	}
	_, after, err := rgaResolveRange(nodeID, chunks, offset, 1)
	if err != nil {
		return nodeID, nil // the offset is valid, so it is the end
	}
	return after[0].ID, nil
}

// ResolveAnchor returns the current offset of an anchor. If the element it
// sticks to was deleted, that is the gap where the element used to be. It
// returns false if the anchor belongs to another node, or refers to an element
// that has not arrived yet.
func ResolveAnchor(node Node, a Anchor) (offset int, ok bool) {
	if node == nil || node.NodeID() != a.NodeID {
		return 0, false
	}
	switch n := node.(type) {
	case *StrNode:
		return rgaResolveAnchor(n.Chunks, a)
	case *BinNode:
		return rgaResolveAnchor(n.Chunks, a)
	case *ArrNode:
		return rgaResolveAnchor(n.Chunks, a)
	}
	return 0, false
}

func rgaResolveAnchor[T any](chunks []*RGAChunk[T], a Anchor) (int, bool) {
	edge := a.ElemID == a.NodeID
	if edge && a.Bias == BiasLeft {
		return 0, true
	}
	offset := 0
	for _, c := range chunks {
		if !edge && c.containsID(a.ElemID) {
			if !c.IsDeleted {
				offset += int(a.ElemID.Seq - c.ID.Seq)
				if a.Bias == BiasLeft {
					offset++
				}
			}
			return offset, true
		}
		if !c.IsDeleted {
			offset += c.Span
		}
	}
	return offset, edge
}

// SelectionAt returns the selection between two offsets of a node. The anchors
// stick to the selected content, so that text inserted at either edge stays
// outside of it. This does not hold at the right edge once the last selected
// element was deleted, see BiasLeft. If both offsets are equal, the result is a
// caret.
func SelectionAt(node Node, anchor, head int) (Selection, error) {
	anchorBias, headBias := BiasLeft, BiasLeft
	if anchor < head {
		anchorBias = BiasRight
	} else if head < anchor {
		headBias = BiasRight
	}
	a, err := AnchorAt(node, anchor, anchorBias)
	if err != nil {
		return Selection{}, err
	}
	h, err := AnchorAt(node, head, headBias)
	if err != nil {
		return Selection{}, err
	}
	return Selection{Anchor: a, Head: h}, nil
}

// ResolveSelection returns the current offsets of a selection. If everything
// that was selected is gone, both offsets are equal.
func ResolveSelection(node Node, s Selection) (anchor, head int, ok bool) {
	anchor, ok = ResolveAnchor(node, s.Anchor)
	if !ok {
		return 0, 0, false
	}
	head, ok = ResolveAnchor(node, s.Head)
	if !ok {
		return 0, 0, false
	}
	return anchor, head, true
}

var errInvalidAnchor = errors.New("crdt: invalid anchor encoding")

// AppendBinary appends a compact encoding of the anchor to b: five varints.
func (a Anchor) AppendBinary(b []byte) ([]byte, error) {
	b = append(b, byte(a.Bias))
	for _, v := range [...]uint64{a.NodeID.SessionID, a.NodeID.Seq, a.ElemID.SessionID, a.ElemID.Seq} {
		b = binary.AppendUvarint(b, v)
	}
	return b, nil
}

// MarshalBinary implements encoding.BinaryMarshaler.
func (a Anchor) MarshalBinary() ([]byte, error) { return a.AppendBinary(nil) }

// UnmarshalBinary implements encoding.BinaryUnmarshaler.
func (a *Anchor) UnmarshalBinary(data []byte) error {
	rest, err := a.decode(data)
	if err == nil && len(rest) > 0 {
		return errInvalidAnchor
	}
	return err
}

func (a *Anchor) decode(data []byte) (rest []byte, err error) {
	if len(data) == 0 || data[0] > byte(BiasRight) {
		return nil, errInvalidAnchor
	}
	bias := AnchorBias(data[0])
	data = data[1:]
	var v [4]uint64
	for i := range v {
		n := 0
		if v[i], n = binary.Uvarint(data); n <= 0 {
			return nil, errInvalidAnchor
		}
		data = data[n:]
	}
	*a = Anchor{NodeID: NewID(v[0], v[1]), ElemID: NewID(v[2], v[3]), Bias: bias}
	return data, nil
}

// AppendBinary appends a compact encoding of the selection to b.
func (s Selection) AppendBinary(b []byte) ([]byte, error) {
	b, _ = s.Anchor.AppendBinary(b)
	return s.Head.AppendBinary(b)
}

// MarshalBinary implements encoding.BinaryMarshaler.
func (s Selection) MarshalBinary() ([]byte, error) { return s.AppendBinary(nil) }

// UnmarshalBinary implements encoding.BinaryUnmarshaler.
func (s *Selection) UnmarshalBinary(data []byte) error {
	var out Selection
	rest, err := out.Anchor.decode(data)
	if err != nil {
		return err
	}
	if err := out.Head.UnmarshalBinary(rest); err != nil {
		return err
	}
	*s = out
	return nil
}
