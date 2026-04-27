package crdt

// RGAChunk represents a block of consecutive elements in an RGA sorted list.
// Consecutive elements with consecutive IDs (same session, incrementing seq)
// are stored together in a single chunk.
// T is the data type: string for str, []byte for bin, []ID for arr.
//
// IsDeleted marks tombstoned (logically deleted) chunks. Deleted chunks remain
// in the list to preserve ordering for concurrent insertions; callers iterating
// Chunks directly must skip chunks where IsDeleted is true to obtain the live
// content. The View method on each node type handles this automatically.
type RGAChunk[T any] struct {
	ID        ID   // ID of the first element in the chunk
	Data      T    // The chunk data (undefined when IsDeleted is true)
	IsDeleted bool // Whether the chunk is a tombstone (logically deleted)
	Span      int  // Number of elements in this chunk
}

// elemID returns the ID of the element at position i within this chunk.
func (c *RGAChunk[T]) elemID(i int) ID {
	return c.ID.Tick(uint64(i))
}

// lastID returns the ID of the last element in this chunk.
func (c *RGAChunk[T]) lastID() ID {
	return c.ID.Tick(uint64(c.Span - 1))
}

// containsID returns true if the given ID falls within this chunk's range.
func (c *RGAChunk[T]) containsID(id ID) bool {
	if c.ID.SessionID != id.SessionID {
		return false
	}
	return id.Seq >= c.ID.Seq && id.Seq < c.ID.Seq+uint64(c.Span)
}

// RGAInsertStr inserts text into an RGA-String node following the RGA insertion algorithm.
// node is the str node ID, ref is the ID of the element after which to insert,
// opID is the ID of the first inserted element, and data is the text to insert.
func RGAInsertStr(n *StrNode, ref ID, opID ID, data string) {
	spanLen := utf16Len(data)
	if spanLen == 0 {
		return
	}

	// Create chunk for the new data
	newChunk := &RGAChunk[string]{
		ID:   opID,
		Data: data,
		Span: spanLen,
	}

	// Find insertion position using RGA algorithm
	pos := rgaFindInsertPos(n.ID, &n.Chunks, ref, opID)

	// Insert at position
	n.Chunks = insertChunkAt(n.Chunks, pos, newChunk)
}

// RGAInsertBin inserts binary data into an RGA-Binary node.
func RGAInsertBin(n *BinNode, ref ID, opID ID, data []byte) {
	if len(data) == 0 {
		return
	}

	newChunk := &RGAChunk[[]byte]{
		ID:   opID,
		Data: data,
		Span: len(data),
	}

	pos := rgaFindInsertPos(n.ID, &n.Chunks, ref, opID)
	n.Chunks = insertChunkAt(n.Chunks, pos, newChunk)
}

// RGAInsertArr inserts element references into an RGA-Array node.
func RGAInsertArr(n *ArrNode, ref ID, opID ID, data []ID) {
	if len(data) == 0 {
		return
	}

	newChunk := &RGAChunk[[]ID]{
		ID:   opID,
		Data: data,
		Span: len(data),
	}

	pos := rgaFindInsertPos(n.ID, &n.Chunks, ref, opID)
	n.Chunks = insertChunkAt(n.Chunks, pos, newChunk)
}

// rgaChunkInfo is a type-erased interface to inspect chunks during insertion.
type rgaChunkInfo interface {
	getID() ID
	getSpan() int
}

type strChunkInfo struct{ c *RGAChunk[string] }

func (s strChunkInfo) getID() ID    { return s.c.ID }
func (s strChunkInfo) getSpan() int { return s.c.Span }

type binChunkInfo struct{ c *RGAChunk[[]byte] }

func (s binChunkInfo) getID() ID    { return s.c.ID }
func (s binChunkInfo) getSpan() int { return s.c.Span }

type arrChunkInfo struct{ c *RGAChunk[[]ID] }

func (s arrChunkInfo) getID() ID    { return s.c.ID }
func (s arrChunkInfo) getSpan() int { return s.c.Span }

// rgaFindInsertPos finds the insert position for the RGA algorithm.
// This is a generic implementation that works with any chunk type.
// chunks is passed by pointer so that any internal splits are visible to the caller.
// Returns the index at which to insert the new chunk in the chunks slice.
func rgaFindInsertPos[T any](nodeID ID, chunks *[]*RGAChunk[T], ref ID, elemID ID) int {
	if len(*chunks) == 0 {
		if !ref.Equal(nodeID) {
			return -1
		}
		return 0
	}

	cursor := 0

	// Step 2: If ref is not the node ID, move cursor after the ref element
	if !ref.Equal(nodeID) {
		found := false
		for i, chunk := range *chunks {
			if chunk.containsID(ref) {
				// The ref is within this chunk
				offset := int(ref.Seq - chunk.ID.Seq)
				if offset < chunk.Span-1 {
					// Need to split the chunk at this position
					splitChunkAt(*chunks, i, offset+1, chunks)
					cursor = i + 1 // position after the split point
				} else {
					cursor = i + 1
				}
				found = true
				break
			}
		}
		if !found {
			// ref not found, insertion fails
			return -1
		}
	}

	// Step 3: Skip over elements with IDs greater than elemID
	for cursor < len(*chunks) {
		chunkID := (*chunks)[cursor].ID
		// For multi-element chunks, compare by the first element's ID
		if chunkID.GreaterThan(elemID) {
			cursor++
		} else if chunkID.Equal(elemID) {
			// Step 4: Element already exists, don't insert
			return -1 // signal: already exists
		} else {
			break
		}
	}

	return cursor
}

// splitChunkAt splits a chunk at the given internal offset, modifying the chunks slice.
// The chunk at index i is split into two: [0..offset) and [offset..span).
func splitChunkAt[T any](chunks []*RGAChunk[T], i int, offset int, result *[]*RGAChunk[T]) {
	chunk := chunks[i]
	if offset <= 0 || offset >= chunk.Span {
		return
	}

	var left, right *RGAChunk[T]

	// Use type assertion to handle each concrete type
	switch any(chunk.Data).(type) {
	case string:
		c := any(chunk).(*RGAChunk[string])
		leftStr, rightStr := splitStringAtUTF16Offset(c.Data, offset)
		leftChunk := &RGAChunk[string]{
			ID:        c.ID,
			Data:      leftStr,
			IsDeleted: c.IsDeleted,
			Span:      offset,
		}
		rightChunk := &RGAChunk[string]{
			ID:        c.ID.Tick(uint64(offset)),
			Data:      rightStr,
			IsDeleted: c.IsDeleted,
			Span:      c.Span - offset,
		}
		left = any(leftChunk).(*RGAChunk[T])
		right = any(rightChunk).(*RGAChunk[T])
	case []byte:
		c := any(chunk).(*RGAChunk[[]byte])
		leftData := make([]byte, offset)
		copy(leftData, c.Data[:offset])
		rightData := make([]byte, len(c.Data)-offset)
		copy(rightData, c.Data[offset:])
		leftChunk := &RGAChunk[[]byte]{
			ID:        c.ID,
			Data:      leftData,
			IsDeleted: c.IsDeleted,
			Span:      offset,
		}
		rightChunk := &RGAChunk[[]byte]{
			ID:        c.ID.Tick(uint64(offset)),
			Data:      rightData,
			IsDeleted: c.IsDeleted,
			Span:      c.Span - offset,
		}
		left = any(leftChunk).(*RGAChunk[T])
		right = any(rightChunk).(*RGAChunk[T])
	case []ID:
		c := any(chunk).(*RGAChunk[[]ID])
		leftData := make([]ID, offset)
		copy(leftData, c.Data[:offset])
		rightData := make([]ID, len(c.Data)-offset)
		copy(rightData, c.Data[offset:])
		leftChunk := &RGAChunk[[]ID]{
			ID:        c.ID,
			Data:      leftData,
			IsDeleted: c.IsDeleted,
			Span:      offset,
		}
		rightChunk := &RGAChunk[[]ID]{
			ID:        c.ID.Tick(uint64(offset)),
			Data:      rightData,
			IsDeleted: c.IsDeleted,
			Span:      c.Span - offset,
		}
		left = any(leftChunk).(*RGAChunk[T])
		right = any(rightChunk).(*RGAChunk[T])
	}

	// Replace chunks[i] with left and right
	newChunks := make([]*RGAChunk[T], 0, len(*result)+1)
	newChunks = append(newChunks, (*result)[:i]...)
	newChunks = append(newChunks, left, right)
	newChunks = append(newChunks, (*result)[i+1:]...)
	*result = newChunks
}

func insertChunkAt[T any](chunks []*RGAChunk[T], pos int, chunk *RGAChunk[T]) []*RGAChunk[T] {
	if pos < 0 {
		// Already exists signal, don't insert
		return chunks
	}
	if pos >= len(chunks) {
		return append(chunks, chunk)
	}
	result := make([]*RGAChunk[T], 0, len(chunks)+1)
	result = append(result, chunks[:pos]...)
	result = append(result, chunk)
	result = append(result, chunks[pos:]...)
	return result
}

// RGADeleteStr marks elements as deleted in an RGA-String node.
// spans is a list of (ID, length) pairs identifying elements to delete.
func RGADeleteStr(n *StrNode, spans []IDSpan) {
	for _, span := range spans {
		n.Chunks = rgaDeleteInChunks(n.Chunks, span)
	}
}

// RGADeleteBin marks elements as deleted in an RGA-Binary node.
func RGADeleteBin(n *BinNode, spans []IDSpan) {
	for _, span := range spans {
		n.Chunks = rgaDeleteInChunks(n.Chunks, span)
	}
}

// RGADeleteArr marks elements as deleted in an RGA-Array node.
func RGADeleteArr(n *ArrNode, spans []IDSpan) {
	for _, span := range spans {
		n.Chunks = rgaDeleteInChunks(n.Chunks, span)
	}
}

// IDSpan represents a range of consecutive IDs to be deleted.
type IDSpan struct {
	ID     ID
	Length int
}

// rgaDeleteInChunks marks a span of elements as deleted across chunks.
func rgaDeleteInChunks[T any](chunks []*RGAChunk[T], span IDSpan) []*RGAChunk[T] {
	remaining := span.Length
	startSeq := span.ID.Seq

	for remaining > 0 {
		found := false
		for i := 0; i < len(chunks); i++ {
			chunk := chunks[i]
			if chunk.ID.SessionID != span.ID.SessionID {
				continue
			}

			chunkStart := chunk.ID.Seq
			chunkEnd := chunkStart + uint64(chunk.Span)

			if startSeq >= chunkEnd || startSeq+uint64(remaining) <= chunkStart {
				continue
			}

			// There's an overlap
			found = true
			overlapStart := startSeq
			if overlapStart < chunkStart {
				overlapStart = chunkStart
			}
			overlapEnd := startSeq + uint64(remaining)
			if overlapEnd > chunkEnd {
				overlapEnd = chunkEnd
			}

			offsetInChunk := int(overlapStart - chunkStart)
			deleteCount := int(overlapEnd - overlapStart)

			if chunk.IsDeleted {
				// Already deleted, just advance
				deleted := deleteCount
				remaining -= deleted
				startSeq += uint64(deleted)
				continue
			}

			// Need to potentially split and delete
			if offsetInChunk == 0 && deleteCount == chunk.Span {
				// Delete entire chunk
				chunk.IsDeleted = true
				remaining -= deleteCount
				startSeq += uint64(deleteCount)
			} else if offsetInChunk == 0 {
				// Delete from start
				splitChunkAt(chunks, i, deleteCount, &chunks)
				chunks[i].IsDeleted = true
				remaining -= deleteCount
				startSeq += uint64(deleteCount)
			} else if offsetInChunk+deleteCount == chunk.Span {
				// Delete from end
				splitChunkAt(chunks, i, offsetInChunk, &chunks)
				chunks[i+1].IsDeleted = true
				remaining -= deleteCount
				startSeq += uint64(deleteCount)
			} else {
				// Delete from middle - need two splits
				splitChunkAt(chunks, i, offsetInChunk, &chunks)
				splitChunkAt(chunks, i+1, deleteCount, &chunks)
				chunks[i+1].IsDeleted = true
				remaining -= deleteCount
				startSeq += uint64(deleteCount)
			}
			break
		}
		if !found {
			break // Element not found, stop
		}
	}
	return chunks
}
