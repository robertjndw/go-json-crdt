package crdt

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"unicode/utf8"
)

// RGAChunk represents a block of consecutive elements in an RGA sorted list.
// Consecutive elements with consecutive IDs (same session, incrementing seq)
// are stored together in a single chunk.
// T is the data type: string for str, []byte for bin, []ID for arr.
//
// IsDeleted marks tombstoned (logically deleted) chunks. Deleted chunks remain
// in the list to preserve ordering for concurrent insertions; callers iterating
// Chunks directly must skip chunks where IsDeleted is true to obtain the live
// content. The View method on each node type handles this automatically.
//
// Chunk boundaries carry no meaning: adjacent chunks whose IDs are contiguous
// and whose IsDeleted flags match are merged after every edit. Only live text is
// kept in blocks, see startsTextBlock.
//
// In a str chunk, Data is UTF-8, except that when an edit separates the two
// halves of a UTF-16 surrogate pair each half is kept as a 3-byte (WTF-8)
// sequence. StrNode.View never exposes those bytes.
type RGAChunk[T any] struct {
	ID        ID   // ID of the first element in the chunk
	Data      T    // The chunk data (zero value when IsDeleted is true)
	IsDeleted bool // Whether the chunk is a tombstone
	Span      int  // Number of elements in this chunk
}

// overlaps reports whether any ID in [id, id+span) belongs to this chunk.
func (c *RGAChunk[T]) overlaps(id ID, span int) bool {
	return c.ID.SessionID == id.SessionID &&
		id.Seq < c.ID.Seq+uint64(c.Span) &&
		c.ID.Seq < id.Seq+uint64(span)
}

// containsID returns true if the given ID falls within this chunk's range.
func (c *RGAChunk[T]) containsID(id ID) bool {
	return c.overlaps(id, 1)
}

// Slice returns the data of elements [from, to), counted from the start of a
// live chunk. The result may share memory with the chunk.
func (c *RGAChunk[T]) Slice(from, to int) T {
	data := c.Data
	if to < c.Span {
		data, _ = splitData(data, to)
	}
	if from > 0 {
		_, data = splitData(data, from)
	}
	return data
}

// RGAInsertStr inserts text into an RGA-String node following the RGA insertion algorithm.
// node is the str node ID, ref is the ID of the element after which to insert,
// opID is the ID of the first inserted element, and data is the text to insert.
func RGAInsertStr(n *StrNode, ref ID, opID ID, data string) {
	data = toValidUTF8(data)
	n.Chunks = rgaInsert(n.ID, n.Chunks, ref, textBlocks(&RGAChunk[string]{ID: opID, Data: data, Span: utf16Len(data)})...)
}

// RGAInsertBin inserts binary data into an RGA-Binary node.
func RGAInsertBin(n *BinNode, ref ID, opID ID, data []byte) {
	n.Chunks = rgaInsert(n.ID, n.Chunks, ref, &RGAChunk[[]byte]{ID: opID, Data: slices.Clone(data), Span: len(data)})
}

// RGAInsertArr inserts element references into an RGA-Array node.
func RGAInsertArr(n *ArrNode, ref ID, opID ID, data []ID) {
	n.Chunks = rgaInsert(n.ID, n.Chunks, ref, &RGAChunk[[]ID]{ID: opID, Data: slices.Clone(data), Span: len(data)})
}

// rgaInsert runs the spec's rga.insert() routine for a whole block of elements,
// given as one or more contiguous chunks, and returns the updated chunk list. The
// list is left untouched if the elements are already present or if ref does not
// exist.
func rgaInsert[T any](nodeID ID, chunks []*RGAChunk[T], ref ID, added ...*RGAChunk[T]) []*RGAChunk[T] {
	id, span := added[0].ID, 0
	for _, c := range added {
		span += c.Span
	}
	if span == 0 {
		return chunks
	}

	// Look for duplicates (step 4) before touching anything: the block may have
	// been split by later inserts, or merged into a larger chunk.
	refAt := -1
	for i, existing := range chunks {
		if existing.overlaps(id, span) {
			return chunks
		}
		if refAt < 0 && existing.containsID(ref) {
			refAt = i
		}
	}

	// Steps 1-2: place the cursor right after ref.
	cursor := 0
	if !ref.Equal(nodeID) {
		if refAt < 0 {
			return chunks
		}
		chunks = splitChunkAt(chunks, refAt, int(ref.Seq-chunks[refAt].ID.Seq)+1)
		cursor = refAt + 1
	}

	// Step 3: skip elements with greater IDs. IDs ascend within a chunk, so
	// comparing the first one decides for the whole chunk.
	for cursor < len(chunks) && chunks[cursor].ID.GreaterThan(id) {
		cursor++
	}

	// Step 5.
	chunks = slices.Insert(chunks, cursor, added...)

	// Right to left, so that earlier indices stay valid.
	chunks = mergeChunkAt(chunks, cursor+len(added)-1)
	chunks = mergeChunkAt(chunks, cursor-1)
	if refAt >= 0 && refAt < cursor-1 {
		chunks = mergeChunkAt(chunks, refAt) // undo the split if the cursor moved on
	}
	return chunks
}

// splitChunkAt splits chunk i into [0..offset) and [offset..span).
// It is a no-op if offset is not strictly inside the chunk.
func splitChunkAt[T any](chunks []*RGAChunk[T], i int, offset int) []*RGAChunk[T] {
	left := chunks[i]
	if offset <= 0 || offset >= left.Span {
		return chunks
	}
	right := &RGAChunk[T]{
		ID:        left.ID.Tick(uint64(offset)),
		IsDeleted: left.IsDeleted,
		Span:      left.Span - offset,
	}
	if !left.IsDeleted {
		left.Data, right.Data = splitData(left.Data, offset)
	}
	left.Span = offset
	return slices.Insert(chunks, i+1, right)
}

// canMerge reports whether r directly continues l and belongs into the same chunk.
func canMerge[T any](l, r *RGAChunk[T]) bool {
	if l.IsDeleted != r.IsDeleted || l.ID.Tick(uint64(l.Span)) != r.ID {
		return false
	}
	text, ok := any(l.Data).(string)
	return !ok || l.IsDeleted || !startsTextBlock(r.ID.Seq, endsInLowSurrogate(text), startsWithLowSurrogate(any(r.Data).(string)))
}

// textBlockLen is the number of UTF-16 code units in a block of text. It is a
// variable for tests only.
var textBlockLen uint64 = 4096

// startsTextBlock reports whether a chunk of live text ends before the code unit
// with this sequence number. Strings are immutable, so typing at the end of a
// chunk copies it, and chunks must not grow with the text.
//
// The answer depends on nothing but the code unit and the one before it. All
// replicas therefore end up with the same chunks, in whatever order the patches
// arrive. Blocks begin at multiples of textBlockLen, or one later if that would
// separate a surrogate pair.
func startsTextBlock(seq uint64, afterLow, isLow bool) bool {
	switch seq % textBlockLen {
	case 0:
		return !isLow
	case 1:
		return afterLow
	}
	return false
}

func startsWithLowSurrogate(s string) bool { return surrogateAt(s) >= 0xDC00 }

func endsInLowSurrogate(s string) bool {
	if n := len(s); n >= 3 && startsWithLowSurrogate(s[n-3:]) {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s)
	return r >= 0x10000
}

// textBlocks cuts a chunk of text where blocks start.
func textBlocks(c *RGAChunk[string]) []*RGAChunk[string] {
	if c.IsDeleted {
		return []*RGAChunk[string]{c}
	}
	var out []*RGAChunk[string]
	start, span, afterLow := 0, 0, false
	id := c.ID
	for i := 0; i < len(c.Data); {
		size, units := utf16Width(c.Data[i:])
		isLow := startsWithLowSurrogate(c.Data[i:])
		if i > start && startsTextBlock(id.Seq+uint64(span), afterLow, isLow) {
			out = append(out, &RGAChunk[string]{ID: id, Data: c.Data[start:i], Span: span})
			id, start, span = id.Tick(uint64(span)), i, 0
		}
		i += size
		span += units
		afterLow = isLow || units == 2
	}
	if start == 0 {
		return []*RGAChunk[string]{c}
	}
	return append(out, &RGAChunk[string]{ID: id, Data: c.Data[start:], Span: span})
}

func inTextBlocks(chunks []*RGAChunk[string]) []*RGAChunk[string] {
	var out []*RGAChunk[string]
	for _, c := range chunks {
		out = append(out, textBlocks(c)...)
	}
	return out
}

// mergeInto appends r's elements to l.
func mergeInto[T any](l, r *RGAChunk[T]) {
	if !l.IsDeleted {
		l.Data = joinData(l.Data, r.Data)
	}
	l.Span += r.Span
}

// mergeChunkAt merges chunk i with chunk i+1 if they are contiguous.
func mergeChunkAt[T any](chunks []*RGAChunk[T], i int) []*RGAChunk[T] {
	if i < 0 || i+1 >= len(chunks) || !canMerge(chunks[i], chunks[i+1]) {
		return chunks
	}
	mergeInto(chunks[i], chunks[i+1])
	return slices.Delete(chunks, i+1, i+2)
}

// splitData splits chunk data at an element offset. The left part of a slice
// has its capacity clipped so that growing it cannot overwrite the right part.
func splitData[T any](data T, offset int) (left, right T) {
	switch d := any(data).(type) {
	case string:
		l, r := splitStringAtUTF16Offset(d, offset)
		return any(l).(T), any(r).(T)
	case []byte:
		return any(d[:offset:offset]).(T), any(d[offset:]).(T)
	case []ID:
		return any(d[:offset:offset]).(T), any(d[offset:]).(T)
	}
	return left, right
}

func joinData[T any](left, right T) T {
	switch l := any(left).(type) {
	case string:
		return any(joinStrings(l, any(right).(string))).(T)
	case []byte:
		return any(append(l, any(right).([]byte)...)).(T)
	case []ID:
		return any(append(l, any(right).([]ID)...)).(T)
	}
	return left
}

// RGADeleteStr marks elements as deleted in an RGA-String node.
// spans is a list of (ID, length) pairs identifying elements to delete.
func RGADeleteStr(n *StrNode, spans []IDSpan) {
	n.Chunks = rgaDelete(n.Chunks, spans)
}

// RGADeleteBin marks elements as deleted in an RGA-Binary node.
func RGADeleteBin(n *BinNode, spans []IDSpan) {
	n.Chunks = rgaDelete(n.Chunks, spans)
}

// RGADeleteArr marks elements as deleted in an RGA-Array node.
func RGADeleteArr(n *ArrNode, spans []IDSpan) {
	n.Chunks = rgaDelete(n.Chunks, spans)
}

// IDSpan represents a range of consecutive IDs to be deleted.
type IDSpan struct {
	ID     ID
	Length int
}

// NormalizeSpans returns the same set of IDs as the fewest possible spans,
// sorted by session and sequence number.
func NormalizeSpans(spans []IDSpan) []IDSpan {
	sorted := make([]IDSpan, 0, len(spans))
	for _, s := range spans {
		if s.Length > 0 {
			sorted = append(sorted, s)
		}
	}
	slices.SortFunc(sorted, func(a, b IDSpan) int {
		return cmp.Or(cmp.Compare(a.ID.SessionID, b.ID.SessionID), cmp.Compare(a.ID.Seq, b.ID.Seq))
	})
	out := sorted[:0]
	for _, s := range sorted {
		if n := len(out); n > 0 && out[n-1].ID.SessionID == s.ID.SessionID {
			last := &out[n-1]
			lastEnd, end := last.ID.Seq+uint64(last.Length), s.ID.Seq+uint64(s.Length)
			if end <= lastEnd {
				continue
			}
			if s.ID.Seq <= lastEnd {
				if end-last.ID.Seq <= math.MaxInt {
					last.Length = int(end - last.ID.Seq)
					continue
				}
				// Too long for one span: keep only what is new.
				s = IDSpan{ID: s.ID.Tick(lastEnd - s.ID.Seq), Length: int(end - lastEnd)}
			}
		}
		out = append(out, s)
	}
	return out
}

// rgaDelete tombstones every element whose ID is covered by spans, in a single
// sweep over the chunks. Chunks may hold the IDs of one span in any order (a
// session can insert later text before its earlier text), so each chunk is
// intersected with the spans independently.
func rgaDelete[T any](chunks []*RGAChunk[T], spans []IDSpan) []*RGAChunk[T] {
	spans = NormalizeSpans(spans)
	remaining := uint64(0) // covered elements not seen yet, or a very large number
	for _, s := range spans {
		remaining = min(remaining+uint64(s.Length), 1<<62) // must not overflow
	}
	first, last := len(chunks), -1 // range of chunks that changed
	for i := 0; i < len(chunks) && remaining > 0; i++ {
		c := chunks[i]
		// First span that ends after the chunk starts.
		s := sort.Search(len(spans), func(j int) bool {
			if spans[j].ID.SessionID != c.ID.SessionID {
				return spans[j].ID.SessionID > c.ID.SessionID
			}
			return spans[j].ID.Seq+uint64(spans[j].Length) > c.ID.Seq
		})
		if s == len(spans) || !c.overlaps(spans[s].ID, spans[s].Length) {
			continue
		}
		start, end := spans[s].ID.Seq, spans[s].ID.Seq+uint64(spans[s].Length)
		if start > c.ID.Seq {
			// Keep the head; the next iteration handles the rest.
			chunks = splitChunkAt(chunks, i, int(start-c.ID.Seq))
			continue
		}
		if end < c.ID.Seq+uint64(c.Span) {
			chunks = splitChunkAt(chunks, i, int(end-c.ID.Seq))
		}
		remaining -= uint64(c.Span)
		var zero T
		c.IsDeleted, c.Data = true, zero
		first, last = min(first, i), i
	}

	// Merge the changed chunks with each other and with their neighbors.
	first, last = max(first-1, 0), min(last+1, len(chunks)-1)
	if first >= last {
		return chunks
	}
	end := first // last merged chunk
	for _, c := range chunks[first+1 : last+1] {
		if canMerge(chunks[end], c) {
			mergeInto(chunks[end], c)
		} else {
			end++
			chunks[end] = c
		}
	}
	return slices.Delete(chunks, end+1, last+1)
}

// rgaResolveRange translates a range of live elements into IDs: ref is the
// element before the range (the node itself at offset 0), spans covers exactly
// the elements inside it.
//
// This, like all RGA routines, scans the chunk list. BenchmarkScatteredEdits
// (50 KB of text, 20,000 random edits, 32,000 chunks at the end) stays below
// 100 µs per edit on average; a balanced tree is the way out if that is not enough.
func rgaResolveRange[T any](nodeID ID, chunks []*RGAChunk[T], offset, length int) (ref ID, spans []IDSpan, err error) {
	if offset < 0 || length < 0 {
		return ZeroID, nil, ErrOffsetOutOfRange
	}
	ref = nodeID
	for _, c := range chunks {
		if offset == 0 && length == 0 {
			break
		}
		if c.IsDeleted {
			continue
		}
		skip := min(offset, c.Span)
		if skip > 0 {
			offset -= skip
			ref = c.ID.Tick(uint64(skip - 1))
		}
		if take := min(length, c.Span-skip); take > 0 {
			length -= take
			spans = append(spans, IDSpan{ID: c.ID.Tick(uint64(skip)), Length: take})
		}
	}
	if offset > 0 || length > 0 {
		return ZeroID, nil, ErrOffsetOutOfRange
	}
	return ref, NormalizeSpans(spans), nil
}
