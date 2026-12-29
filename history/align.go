package history

import crdt "github.com/robertjndw/go-json-crdt"

// align finds elements that two versions of a sequence have in common, as pairs of
// indices in ascending order.
//
// Elements with the same ID are the same, and never change their order. Between
// them, elements are matched by content: a text that was deleted and restored
// has new IDs, but should not be replaced once more when going back again.
func align(n, m int, idA, idB func(int) crdt.ID, equal func(i, j int) bool) [][2]int {
	inB := make(map[crdt.ID]int, m)
	for j := range m {
		inB[idB(j)] = j
	}
	var out [][2]int
	i0, j0 := 0, 0
	for i := range n {
		// j < j0 cannot happen for two versions of one document.
		if j, ok := inB[idA(i)]; ok && j >= j0 && equal(i, j) {
			out = matchContent(out, i0, i, j0, j, equal)
			out = append(out, [2]int{i, j})
			i0, j0 = i+1, j+1
		}
	}
	return matchContent(out, i0, n, j0, m, equal)
}

// maxEdits bounds the work for texts that have little in common.
// ponytail: beyond it, everything between the first and the last difference is
// replaced. Compare by line first if that turns out to be too coarse.
const maxEdits = 500

// matchContent appends the matches within a[i0:i1] and b[j0:j1], using the greedy
// algorithm from E. Myers, "An O(ND) Difference Algorithm and Its Variations".
func matchContent(out [][2]int, i0, i1, j0, j1 int, equal func(i, j int) bool) [][2]int {
	for i0 < i1 && j0 < j1 && equal(i0, j0) {
		out = append(out, [2]int{i0, j0})
		i0, j0 = i0+1, j0+1
	}
	tail := 0
	for i0 < i1-tail && j0 < j1-tail && equal(i1-tail-1, j1-tail-1) {
		tail++
	}
	out = append(out, shortestEdit(i0, i1-tail, j0, j1-tail, equal)...)
	for ; tail > 0; tail-- {
		out = append(out, [2]int{i1 - tail, j1 - tail})
	}
	return out
}

func shortestEdit(i0, i1, j0, j1 int, equal func(i, j int) bool) [][2]int {
	n, m := i1-i0, j1-j0
	if n == 0 || m == 0 {
		return nil
	}
	// reach[k] is how far a path on diagonal k = x-y gets with d edits. trace
	// keeps the part of it that was in use before each round.
	limit := min(n+m, maxEdits)
	reach := make([]int, 2*limit+3)
	at := func(k int) int { return k + limit + 1 }
	var trace [][]int
	for d := 0; d <= limit; d++ {
		trace = append(trace, append([]int(nil), reach[at(-d-1):at(d+1)+1]...))
		for k := -d; k <= d; k += 2 {
			x := reach[at(k-1)] + 1
			if k == -d || k != d && reach[at(k-1)] < reach[at(k+1)] {
				x = reach[at(k+1)]
			}
			for x < n && x-k < m && equal(i0+x, j0+x-k) {
				x++
			}
			reach[at(k)] = x
			if x >= n && x-k >= m {
				return backtrack(trace, i0, j0, n, m)
			}
		}
	}
	return nil
}

func backtrack(trace [][]int, i0, j0, x, y int) [][2]int {
	var out [][2]int
	for d := len(trace) - 1; d >= 0; d-- {
		reach := func(k int) int { return trace[d][k+d+1] }
		k := x - y
		prev := k - 1
		if k == -d || k != d && reach(k-1) < reach(k+1) {
			prev = k + 1
		}
		px, py := 0, 0
		if d > 0 {
			px = reach(prev)
			py = px - prev
		}
		for x > px && y > py {
			x, y = x-1, y-1
			out = append(out, [2]int{i0 + x, j0 + y})
		}
		x, y = px, py
	}
	for l, r := 0, len(out)-1; l < r; l, r = l+1, r-1 {
		out[l], out[r] = out[r], out[l]
	}
	return out
}

// splices calls fn for everything between the matches: a[i:iEnd] has to be
// replaced by b[j:jEnd].
func splices(matches [][2]int, n, m int, fn func(i, iEnd, j, jEnd int)) {
	i, j := 0, 0
	for _, next := range append(matches[:len(matches):len(matches)], [2]int{n, m}) {
		if i < next[0] || j < next[1] {
			fn(i, next[0], j, next[1])
		}
		i, j = next[0]+1, next[1]+1
	}
}
