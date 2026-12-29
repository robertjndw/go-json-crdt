// Package observe relates CRDT nodes and patches to locations in the JSON view:
// which paths a patch would change, before it is applied, and what exactly
// changed, afterwards.
package observe

import (
	"cmp"
	"errors"
	"slices"
	"strconv"
	"strings"

	crdt "github.com/robertjndw/go-json-crdt"
)

// ErrTooComplex is returned for a patch that nests nodes too deeply, or shares
// them such that the JSON view would be vastly larger than the document. Both
// take only a few operations, so a server has to refuse them: just reading the
// view could exhaust its memory.
var ErrTooComplex = errors.New("observe: document would be nested too deeply or share nodes too often")

const (
	maxPaths = 1024 // to a single node
	maxDepth = 1000 // nodes between a node and the root
	// maxCopies limits how many bytes the view may take up because nodes are used in
	// several places. A document without shared nodes can be of any size.
	maxCopies = 64 << 20
	// maxSegments limits the total length of the paths computed for one patch.
	maxSegments = 1 << 20
)

// NewElement is the index of an array element that a patch has yet to insert.
const NewElement = -1

// PathSegment is one step of a Path: an object key, or the index of an array or
// vector element.
type PathSegment struct {
	Key     string
	Index   int
	IsIndex bool
}

// Key returns the segment for an object key.
func Key(key string) PathSegment { return PathSegment{Key: key} }

// Index returns the segment for an array or vector index.
func Index(i int) PathSegment { return PathSegment{Index: i, IsIndex: true} }

// Path is a location in the JSON view of a document. The empty path is the root.
type Path []PathSegment

var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

// String formats the path as a JSON Pointer (RFC 6901), such as /items/0/name.
func (p Path) String() string {
	var b strings.Builder
	for _, s := range p {
		b.WriteByte('/')
		switch {
		case !s.IsIndex:
			b.WriteString(pointerEscaper.Replace(s.Key))
		case s.Index == NewElement:
			b.WriteByte('-')
		default:
			b.WriteString(strconv.Itoa(s.Index))
		}
	}
	return b.String()
}

// Compare orders paths segment by segment; a prefix comes first.
func (p Path) Compare(q Path) int {
	return slices.CompareFunc(p, q, func(a, b PathSegment) int {
		if a.IsIndex != b.IsIndex {
			if a.IsIndex {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.Index, b.Index), strings.Compare(a.Key, b.Key))
	})
}

// HasPrefix reports whether p is prefix or a location inside of it.
func (p Path) HasPrefix(prefix Path) bool {
	return len(p) >= len(prefix) && slices.Equal(p[:len(prefix)], prefix)
}

// Overlaps reports whether one of the paths contains the other. A change at p
// affects the value at q if and only if they overlap, which makes this the test
// for locks.
func (p Path) Overlaps(q Path) bool {
	return p.HasPrefix(q) || q.HasPrefix(p)
}

// with returns a copy of p extended by segs.
func (p Path) with(segs ...PathSegment) Path {
	return append(p[:len(p):len(p)], segs...)
}

// PathIndex finds the paths of nodes in a model. It has to learn about every
// patch: either apply patches with Apply, or call Update after each Model.Apply,
// or let Attach do that.
//
// It remembers which nodes have ever referred to a node and consults the model
// to see which of them still do. Memory use is therefore proportional to the
// number of references ever made, like that of the model itself.
//
// It is not safe for concurrent use. This includes InspectPatch.
type PathIndex struct {
	model   *crdt.Model
	parents map[crdt.ID][]crdt.ID

	// How many bytes the view takes up because nodes are shared, see countCopies.
	// This is only known once a patch has made it matter, and as long as each patch
	// goes through InspectPatch before it is applied. Reading the whole document
	// again for every change of a shared node would let clients block a server.
	copies    int64
	counted   bool
	inspected inspection
}

// inspection is what InspectPatch leaves for Update.
type inspection struct {
	patch  *crdt.Patch
	nodes  map[crdt.ID]bool // all whose content or number of paths can change
	copies int64            // of these nodes, before the patch
}

// NewPathIndex indexes the current content of a model.
func NewPathIndex(m *crdt.Model) *PathIndex {
	x := &PathIndex{model: m, parents: make(map[crdt.ID][]crdt.ID)}
	x.link(m.Root.Value, crdt.ZeroID)
	for id, node := range m.Index.Nodes() {
		switch n := node.(type) {
		case *crdt.ValNode:
			x.link(n.Value, id)
		case *crdt.ObjNode:
			for _, child := range n.Map {
				x.link(child, id)
			}
		case *crdt.VecNode:
			for _, child := range n.Map {
				x.link(child, id)
			}
		case *crdt.ArrNode:
			for _, c := range n.Chunks {
				for _, child := range c.Data {
					x.link(child, id)
				}
			}
		}
	}
	return x
}

// Attach keeps the index up to date by chaining onto the model's OnPatch hook.
// A hook that is installed later must call the previous one.
func (x *PathIndex) Attach() {
	next := x.model.OnPatch
	x.model.OnPatch = func(p *crdt.Patch) {
		x.Update(p)
		if next != nil {
			next(p)
		}
	}
}

// Update records the references made by a patch that was applied to the model.
func (x *PathIndex) Update(p *crdt.Patch) {
	for i := range p.Ops {
		op := &p.Ops[i]
		eachLink(op, func(child crdt.ID, _ ...PathSegment) { x.link(child, op.Node) })
	}
	if x.counted = x.counted && x.inspected.patch == p; x.counted {
		x.copies += x.copiesOf(x.inspected.nodes, x.pathCounter()) - x.inspected.copies
	}
	x.inspected = inspection{}
}

func (x *PathIndex) link(child, parent crdt.ID) {
	if child.GreaterThan(parent) && !slices.Contains(x.parents[child], parent) {
		x.parents[child] = append(x.parents[child], parent)
	}
}

// eachLink calls fn for every reference that an operation adds to op.Node.
func eachLink(op *crdt.Operation, fn func(child crdt.ID, seg ...PathSegment)) {
	switch op.Op {
	case crdt.OpInsVal:
		fn(op.InsValID)
	case crdt.OpInsObj:
		for _, e := range op.ObjEntries {
			fn(e.Value, Key(e.Key))
		}
	case crdt.OpInsVec:
		for _, e := range op.VecEntries {
			fn(e.Value, Index(e.Index))
		}
	case crdt.OpInsArr:
		for _, child := range op.ArrData {
			fn(child, Index(NewElement))
		}
	case crdt.OpUpdArr:
		fn(op.UpdArrID, Index(NewElement))
	}
}

// Paths returns every path at which a node is currently visible, sorted. The
// result is empty if the node was replaced, deleted, or never linked. A val node
// has the same path as its value.
func (x *PathIndex) Paths(id crdt.ID) ([]Path, error) {
	return x.resolver().paths(id)
}

// InspectPatch returns the paths whose content the patch would change, without
// applying it. Test them against a lock with Path.Overlaps.
//
// It fails with ErrTooComplex if the patch must not be applied at all.
//
// The result is conservative: a write that loses against a concurrent one is
// reported as well. Nodes that the patch creates and links are reported at their
// future path; below an element that is yet to be inserted, the index is
// NewElement. Changes to nodes that are not visible have no path, but a patch
// that makes them visible is reported at the place where they appear.
func (x *PathIndex) InspectPatch(p *crdt.Patch) ([]Path, error) {
	if p == nil {
		return nil, crdt.ErrNilPatch
	}
	r := x.resolver()
	links := make(map[crdt.ID][]crdt.ID) // parent -> children added by the patch
	added := make(map[crdt.ID]int64)     // node -> size of what the patch adds to it
	for i := range p.Ops {
		op := &p.Ops[i]
		if id, size := addedSize(op); size > 0 {
			added[id] += size
		}
		eachLink(op, func(child crdt.ID, seg ...PathSegment) {
			if !child.GreaterThan(op.Node) {
				return // has no effect
			}
			if op.Op == crdt.OpUpdArr {
				seg = []PathSegment{Index(x.elementIndex(op.Node, op.Ref))}
			}
			r.added[child] = append(r.added[child], edge{op.Node, seg})
			links[op.Node] = append(links[op.Node], child)
		})
	}
	count := x.pathCounter()
	nodes, copies, err := x.checkComplexity(links, added, count)
	if err != nil {
		return nil, err
	}
	if copies > 0 {
		if !x.counted {
			if x.copies, err = x.countCopies(); err != nil {
				return nil, err
			}
			x.counted = true
		}
		if x.copies+copies > maxCopies {
			return nil, ErrTooComplex
		}
	}
	x.inspected = inspection{}
	if x.counted {
		nodes = x.withRemoved(nodes, p)
		x.inspected = inspection{p, nodes, x.copiesOf(nodes, count)}
	}

	var out []Path
	type location struct {
		node   crdt.ID
		seg    PathSegment
		hasSeg bool
	}
	seen := make(map[location]bool)
	report := func(id crdt.ID, seg ...PathSegment) error {
		at := location{node: id}
		if len(seg) > 0 {
			at.seg, at.hasSeg = seg[0], true
		}
		if seen[at] {
			return nil
		}
		seen[at] = true
		paths, err := r.paths(id)
		if err != nil {
			return err
		}
		for _, path := range paths {
			if err := r.spend(len(path) + 1); err != nil {
				return err
			}
			out = append(out, path.with(seg...))
		}
		return nil
	}
	for i := range p.Ops {
		op := &p.Ops[i]
		var err error
		switch op.Op {
		case crdt.OpNewCon, crdt.OpNewVal, crdt.OpNewObj, crdt.OpNewVec, crdt.OpNewStr, crdt.OpNewBin, crdt.OpNewArr:
			// Matters if an earlier patch already refers to this ID.
			err = report(op.ID)
		case crdt.OpInsObj:
			for _, e := range op.ObjEntries {
				err = errors.Join(err, report(op.Node, Key(e.Key)))
			}
		case crdt.OpInsVec:
			length := 0
			if n, ok := x.model.Index.Get(op.Node).(*crdt.VecNode); ok {
				for i := range n.Map {
					length = max(length, i+1)
				}
			}
			for _, e := range op.VecEntries {
				if e.Index < 0 || e.Index > 255 {
					continue // has no effect
				}
				// Writing past the end fills the gap with null.
				for gap := length; gap < e.Index; gap++ {
					err = errors.Join(err, report(op.Node, Index(gap)))
				}
				err = errors.Join(err, report(op.Node, Index(e.Index)))
			}
		case crdt.OpUpdArr:
			err = report(op.Node, Index(x.elementIndex(op.Node, op.Ref)))
		case crdt.OpNop:
		default:
			err = report(op.Node)
		}
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(out, Path.Compare)
	return slices.CompactFunc(out, func(a, b Path) bool { return slices.Equal(a, b) }), nil
}

// Check returns ErrTooComplex if the JSON view of the document would be vastly
// larger than the document, or nested so deeply that reading it could overflow
// the stack. A few hundred bytes are enough for that, so call it before anything
// else, View in particular, after decoding a model from an untrusted source.
// InspectPatch keeps documents within the same limits.
func (x *PathIndex) Check() error {
	copies, err := x.countCopies()
	if err == nil && copies > maxCopies {
		err = ErrTooComplex
	}
	return err
}

// checkComplexity follows the references that a patch adds to visible nodes, and
// returns ErrTooComplex if anything below them would exceed the limits. This
// matters for nodes created earlier: as long as they were not linked, nobody
// could tell where they would end up.
//
// existing returns the number of paths to a node that there are already.
// Otherwise the limit could be passed by adding a few paths at a time, and Check
// would then refuse to load the document.
//
// nodes are those that get more paths or, as described by added, more content.
// copies is by how many bytes this makes the view larger because of shared nodes,
// at most: what the patch replaces is not subtracted.
func (x *PathIndex) checkComplexity(links map[crdt.ID][]crdt.ID, added map[crdt.ID]int64, existing func(crdt.ID) int) (nodes map[crdt.ID]bool, copies int64, err error) {
	before := x.resolver()
	ways, depth := make(map[crdt.ID]int), make(map[crdt.ID]int) // ways are the added paths
	nodes = make(map[crdt.ID]bool)
	var stack []crdt.ID
	visit := func(child crdt.ID, w, d int) {
		ways[child] = min(ways[child]+w, maxPaths+1)
		depth[child] = max(depth[child], d)
		if !nodes[child] {
			nodes[child] = true
			stack = append(stack, child)
		}
	}
	for parent, children := range links {
		paths, err := before.paths(parent)
		if err != nil {
			return nil, 0, err
		}
		for _, child := range children {
			if len(paths) > 0 {
				visit(child, len(paths), before.memo[parent].depth+1)
			}
		}
	}
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		x.eachChild(id, links, func(child crdt.ID) { visit(child, 0, 0) })
	}

	// A node always has a greater ID than its parents, so by the time a node is
	// its turn, all ways that lead there are known.
	order := make([]crdt.ID, 0, len(nodes))
	for id := range nodes {
		order = append(order, id)
	}
	slices.SortFunc(order, crdt.ID.Compare)
	for _, id := range order {
		had := existing(id)
		n := had + ways[id]
		if n > maxPaths || depth[id] > maxDepth {
			return nil, 0, ErrTooComplex
		}
		if n > 1 {
			size := nodeSize(x.model.Index.Get(id))
			copies += int64(n-1)*(size+added[id]) - int64(max(had-1, 0))*size
		}
		x.eachChild(id, links, func(child crdt.ID) { visit(child, ways[id], depth[id]+1) })
	}
	for id, size := range added {
		if !nodes[id] {
			nodes[id] = true
			copies += int64(max(existing(id)-1, 0)) * size
		}
	}
	return nodes, copies, nil
}

// countCopies returns how many bytes the view takes up because nodes are used in
// several places. It reads the whole document.
func (x *PathIndex) countCopies() (int64, error) {
	// As if the root was only linked now.
	links := map[crdt.ID][]crdt.ID{crdt.ZeroID: {x.model.Root.Value}}
	_, copies, err := x.checkComplexity(links, nil, func(crdt.ID) int { return 0 })
	return copies, err
}

// copiesOf is countCopies for some of the nodes.
func (x *PathIndex) copiesOf(nodes map[crdt.ID]bool, count func(crdt.ID) int) (copies int64) {
	for id := range nodes {
		if n := count(id); n > 1 {
			copies += int64(n-1) * nodeSize(x.model.Index.Get(id))
		}
	}
	return copies
}

// withRemoved adds the nodes that lose content or paths if the patch is applied.
func (x *PathIndex) withRemoved(nodes map[crdt.ID]bool, p *crdt.Patch) map[crdt.ID]bool {
	seen := make(map[crdt.ID]bool)
	var unlink func(id crdt.ID)
	unlink = func(id crdt.ID) {
		if !seen[id] {
			seen[id], nodes[id] = true, true
			x.eachChild(id, nil, unlink)
		}
	}
	for i := range p.Ops {
		op := &p.Ops[i]
		if op.Op == crdt.OpInsVal && op.Node.IsZero() {
			unlink(x.model.Root.Value)
			continue
		}
		if op.Op == crdt.OpDel {
			nodes[op.Node] = true
		}
		switch n := x.model.Index.Get(op.Node).(type) {
		case *crdt.ValNode:
			unlink(n.Value)
		case *crdt.ObjNode:
			for _, e := range op.ObjEntries {
				unlink(n.Map[e.Key])
			}
		case *crdt.VecNode:
			for _, e := range op.VecEntries {
				unlink(n.Map[e.Index])
			}
		case *crdt.ArrNode:
			if op.Op == crdt.OpUpdArr {
				_, child := x.element(op.Node, op.Ref)
				unlink(child)
			}
			for _, s := range op.Spans {
				for _, c := range n.Chunks {
					if c.IsDeleted || c.ID.SessionID != s.ID.SessionID {
						continue
					}
					from, to := max(c.ID.Seq, s.ID.Seq), min(c.ID.Seq+uint64(c.Span), s.ID.Seq+uint64(max(s.Length, 0)))
					for ; from < to; from++ {
						unlink(c.Data[from-c.ID.Seq])
					}
				}
			}
		}
	}
	return nodes
}

// pathCounter returns a function that counts the paths to a node, up to a little
// more than maxPaths. It reads every node only once, unlike resolver.
func (x *PathIndex) pathCounter() func(crdt.ID) int {
	references := make(map[crdt.ID]map[crdt.ID]int) // parent -> child -> how often
	counts := map[crdt.ID]int{crdt.ZeroID: 1}
	var count func(id crdt.ID) int
	count = func(id crdt.ID) int {
		if n, ok := counts[id]; ok {
			return n
		}
		counts[id] = 0 // references cannot form cycles, but do not rely on it
		n := 0
		for _, parent := range x.parents[id] {
			above := count(parent)
			if above == 0 {
				continue
			}
			children := references[parent]
			if children == nil {
				children = make(map[crdt.ID]int)
				references[parent] = children
				if parent.IsZero() {
					children[x.model.Root.Value]++
				}
				x.eachChild(parent, nil, func(child crdt.ID) { children[child]++ })
			}
			n = min(n+above*min(children[id], maxPaths+1), maxPaths+1)
		}
		counts[id] = n
		return n
	}
	return count
}

// Rough numbers of bytes in a view.
const (
	sizeOfValue = 16
	sizeOfNode  = 64
)

// nodeSize returns the size of a node in the view, without its children.
func nodeSize(n crdt.Node) int64 {
	size := int64(sizeOfNode)
	switch n := n.(type) {
	case nil:
		return 0
	case *crdt.ConNode:
		size += constantSize(n.Value)
	case *crdt.ObjNode:
		for key := range n.Map {
			size += sizeOfValue + int64(len(key))
		}
	case *crdt.VecNode:
		length := 0
		for i := range n.Map {
			length = max(length, i+1)
		}
		size += sizeOfValue * int64(length)
	case *crdt.StrNode:
		for _, c := range n.Chunks {
			size += int64(len(c.Data)) // empty if deleted
		}
	case *crdt.BinNode:
		for _, c := range n.Chunks {
			size += int64(len(c.Data))
		}
	case *crdt.ArrNode:
		for _, c := range n.Chunks {
			size += sizeOfValue * int64(len(c.Data))
		}
	}
	return size
}

// addedSize returns by how much an operation makes a node larger, at most.
func addedSize(op *crdt.Operation) (node crdt.ID, size int64) {
	switch op.Op {
	case crdt.OpNewCon:
		return op.ID, sizeOfNode + constantSize(op.Value)
	case crdt.OpNewVal, crdt.OpNewObj, crdt.OpNewVec, crdt.OpNewStr, crdt.OpNewBin, crdt.OpNewArr:
		return op.ID, sizeOfNode
	case crdt.OpInsObj:
		for _, e := range op.ObjEntries {
			size += sizeOfValue + int64(len(e.Key))
		}
	case crdt.OpInsVec:
		for _, e := range op.VecEntries {
			if e.Index < 256 { // others have no effect
				size = max(size, sizeOfValue*int64(e.Index+1))
			}
		}
	case crdt.OpInsStr:
		size = int64(len(op.StrData))
	case crdt.OpInsBin:
		size = int64(len(op.BinData))
	case crdt.OpInsArr:
		size = sizeOfValue * int64(len(op.ArrData))
	}
	return op.Node, size
}

func constantSize(v any) int64 {
	size := int64(sizeOfValue)
	switch v := v.(type) {
	case string:
		size += int64(len(v))
	case []byte:
		size += int64(len(v))
	case []any:
		for _, e := range v {
			size += constantSize(e)
		}
	case map[string]any:
		for key, e := range v {
			size += int64(len(key)) + constantSize(e)
		}
	}
	return size
}

// eachChild calls fn for every current reference in a node, and every added one.
func (x *PathIndex) eachChild(id crdt.ID, added map[crdt.ID][]crdt.ID, fn func(child crdt.ID)) {
	call := func(child crdt.ID) {
		if child.GreaterThan(id) {
			fn(child)
		}
	}
	switch n := x.model.Index.Get(id).(type) {
	case *crdt.ValNode:
		call(n.Value)
	case *crdt.ObjNode:
		for _, child := range n.Map {
			call(child)
		}
	case *crdt.VecNode:
		for _, child := range n.Map {
			call(child)
		}
	case *crdt.ArrNode:
		for _, c := range n.Chunks {
			for _, child := range c.Data {
				call(child)
			}
		}
	}
	for _, child := range added[id] {
		call(child)
	}
}

// elementIndex returns the index of a live array element, or NewElement.
func (x *PathIndex) elementIndex(arr, elem crdt.ID) int {
	i, _ := x.element(arr, elem)
	return i
}

// element returns the index and value of a live array element.
func (x *PathIndex) element(arr, elem crdt.ID) (int, crdt.ID) {
	if n, ok := x.model.Index.Get(arr).(*crdt.ArrNode); ok {
		index := 0
		for _, c := range n.Chunks {
			if c.IsDeleted {
				continue
			}
			if c.ID.SessionID == elem.SessionID && elem.Seq >= c.ID.Seq && elem.Seq-c.ID.Seq < uint64(c.Span) {
				at := int(elem.Seq - c.ID.Seq)
				return index + at, c.Data[at]
			}
			index += c.Span
		}
	}
	return NewElement, crdt.ZeroID
}

// edge leads from a node to one of its parents. seg is empty for val nodes.
type edge struct {
	parent crdt.ID
	seg    []PathSegment
}

// resolver walks from nodes up to the root, visiting each node once.
type resolver struct {
	x        *PathIndex
	added    map[crdt.ID][]edge // references of a patch that is not applied yet
	memo     map[crdt.ID]*resolved
	segments int // total length of all paths so far
	parents  map[crdt.ID]*parent
}

// parent remembers the references in a node, if many of its children are resolved.
type parent struct {
	lookups  int
	children map[crdt.ID][]edge
}

type resolved struct {
	paths []Path
	depth int // number of nodes between this one and the root
}

func (x *PathIndex) resolver() *resolver {
	return &resolver{x: x, added: make(map[crdt.ID][]edge), memo: make(map[crdt.ID]*resolved), parents: make(map[crdt.ID]*parent)}
}

func (r *resolver) spend(segments int) error {
	if r.segments += segments; r.segments > maxSegments {
		return ErrTooComplex
	}
	return nil
}

func (r *resolver) paths(id crdt.ID) ([]Path, error) {
	res, err := r.resolve(id, 0)
	if err != nil {
		return nil, err
	}
	return res.paths, nil
}

func (r *resolver) resolve(id crdt.ID, recursion int) (*resolved, error) {
	if known, ok := r.memo[id]; ok {
		return known, nil
	}
	if recursion > maxDepth+1 {
		return nil, ErrTooComplex
	}
	res := &resolved{}
	r.memo[id] = res // references cannot form cycles, but do not rely on it
	if id.IsZero() {
		res.paths = []Path{{}}
		return res, nil
	}
	for _, e := range append(r.edges(id), r.added[id]...) {
		above, err := r.resolve(e.parent, recursion+1)
		if err != nil {
			return nil, err
		}
		if len(res.paths)+len(above.paths) > maxPaths {
			return nil, ErrTooComplex
		}
		for _, p := range above.paths {
			if err := r.spend(len(p) + 1); err != nil {
				return nil, err
			}
			res.paths = append(res.paths, p.with(e.seg...))
		}
		if len(above.paths) > 0 {
			res.depth = max(res.depth, above.depth+1)
		}
	}
	slices.SortFunc(res.paths, Path.Compare)
	return res, nil
}

// edges returns the current references to a node. Reading all of a parent for each
// of its children would take quadratic time, so this happens only a few times.
func (r *resolver) edges(child crdt.ID) []edge {
	var out []edge
	for _, id := range r.x.parents[child] {
		p := r.parents[id]
		if p == nil {
			p = &parent{}
			r.parents[id] = p
		}
		if p.lookups++; p.lookups <= 4 {
			r.x.eachEdge(id, func(c crdt.ID, seg PathSegment, hasSeg bool) {
				if c == child {
					out = append(out, newEdge(id, seg, hasSeg))
				}
			})
			continue
		}
		if p.children == nil {
			p.children = make(map[crdt.ID][]edge)
			r.x.eachEdge(id, func(c crdt.ID, seg PathSegment, hasSeg bool) {
				p.children[c] = append(p.children[c], newEdge(id, seg, hasSeg))
			})
		}
		out = append(out, p.children[child]...)
	}
	return out
}

func newEdge(parent crdt.ID, seg PathSegment, hasSeg bool) edge {
	if !hasSeg {
		return edge{parent, nil}
	}
	return edge{parent, []PathSegment{seg}}
}

// eachEdge calls fn for every current reference in a node, or in the root. There
// is no segment if the node is a val.
func (x *PathIndex) eachEdge(parent crdt.ID, fn func(child crdt.ID, seg PathSegment, hasSeg bool)) {
	if parent.IsZero() {
		fn(x.model.Root.Value, PathSegment{}, false)
		return
	}
	switch n := x.model.Index.Get(parent).(type) {
	case *crdt.ValNode:
		fn(n.Value, PathSegment{}, false)
	case *crdt.ObjNode:
		for key, id := range n.Map {
			fn(id, Key(key), true)
		}
	case *crdt.VecNode:
		for i, id := range n.Map {
			fn(id, Index(i), true)
		}
	case *crdt.ArrNode:
		index := 0
		for _, c := range n.Chunks {
			for _, id := range c.Data { // empty if deleted
				fn(id, Index(index), true)
				index++
			}
		}
	}
}
