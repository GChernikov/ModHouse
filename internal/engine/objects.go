package engine

import (
	"cmp"
	"container/heap"
	"fmt"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/kind"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// object is a schema object of the project as a run sees it (docs/DESIGN.md, "Order",
// "Kinds and policies"): kind, engine, references and class from schema.lock (from the
// schema file in a scratch install), what module.yaml and the folders of its file say
// of it (project.EffectOf).
type object struct {
	module string
	name   string
	file   *File
	kind   string
	// after are the objects of the project the object references, sorted.
	after  []string
	class  ddl.ClassOf
	effect project.Effect
	tags   []string
	// skipped says why SkipTags skips the object, "" when it does not.
	skipped string
}

// objectSet are the schema objects of every module of the project.
type objectSet struct {
	byName   map[string]*object
	byModule map[string][]*object // in file order
}

// objects returns the schema objects of the project (computed once per run). The
// first CREATE of a file is its object; files without one and repeated names are left
// to the project errors.
func (r *run) objects() *objectSet {
	if r.objs != nil {
		return r.objs
	}
	set := &objectSet{byName: make(map[string]*object), byModule: make(map[string][]*object)}
	var locked []ddl.Locked
	lockAfter := make(map[string]map[string]string)
	db := ""
	if r.srv != nil {
		db = r.srv.Database
	}
	for _, m := range r.p.Modules {
		for _, f := range m.Schema {
			o, l, ok := r.newObject(m, f, db)
			if !ok || set.byName[o.name] != nil {
				continue
			}
			if entry, ok := r.lockEntry(m, o.name); ok {
				lockAfter[o.name] = entry.After
			}
			locked = append(locked, l)
			set.byName[o.name] = o
			set.byModule[m.Name] = append(set.byModule[m.Name], o)
		}
	}
	g := ddl.GraphOf(db, locked)
	classes := g.Classes(r.e.classesWith(r.p, g))
	for name, o := range set.byName {
		o.class = classes[name]
		if after, ok := lockAfter[name]; ok {
			for to := range after {
				if set.byName[to] != nil {
					o.after = append(o.after, to)
				}
			}
			slices.Sort(o.after)
		} else {
			o.after = g.Objects[name].RefNames()
		}
	}
	r.skip(set)
	r.objs = set

	return set
}

// newObject is the object of a schema file with what the graph needs of it: from the
// schema.lock entry, or from the file (the tables an MV reads are those it may fire
// on).
func (r *run) newObject(m *Module, f *File, db string) (*object, ddl.Locked, bool) {
	c, text, ok := r.e.firstCreate(f)
	if !ok {
		return nil, ddl.Locked{}, false
	}
	o := &object{module: m.Name, name: c.Name, file: f}
	var engine string
	o.kind, engine = sqlfile.Source(c, text)
	l := ddl.Locked{Name: c.Name, Kind: o.kind, Engine: engine, DDL: text}
	if entry, ok := r.lockEntry(m, c.Name); ok {
		o.kind, l.Kind, l.DDL = entry.Kind, entry.Kind, entry.DDL
		for to, kind := range entry.After {
			if kind == string(ddl.RefFiresOn) {
				l.FiresOn = append(l.FiresOn, to)
			}
		}
	} else if o.kind == kind.MV {
		l.FiresOn = selectRefs(text, db)
	}
	o.effect = project.EffectOf(m, c.Name, o.kind, engine, m.SchemaPath(f), r.e.opts.topology.Replicated)
	o.tags = o.effect.Tags

	return o, l, true
}

// firstCreate returns the first CREATE of a schema file and the file with its variables
// expanded (the raw file when a variable is undefined: lint reports it).
func (e *Engine) firstCreate(f *File) (sqlfile.Create, string, bool) {
	text := string(f.Content)
	if expanded, err := sqlfile.Expand(text, e.lookup()); err == nil {
		text = expanded
	}
	for _, st := range sqlfile.Statements(text) {
		if c, ok := sqlfile.ParseCreateOf(st, f.Stem()); ok {
			return c, text, true
		}
	}

	return sqlfile.Create{}, "", false
}

// lockEntry is the schema.lock entry of an object, unless the run orders by the source.
func (r *run) lockEntry(m *Module, name string) (project.LockObject, bool) {
	if r.ro.sourceOrder || m.Lock == nil {
		return project.LockObject{}, false
	}
	o, ok := m.Lock.Objects[name]

	return o, ok
}

// selectRefs are the tables a materialized view reads, as the source tells them: the
// tables it may fire on.
func selectRefs(text, db string) []string {
	var out []string
	for _, ref := range sqlfile.ScanRefs(text).Refs {
		if ref.Kind == sqlfile.RefSelect && (ref.Database == "" || ref.Database == db) {
			out = append(out, ref.Name)
		}
	}

	return out
}

// skip marks the objects SkipTags skips: those with a skipped tag, then everything
// that references a skipped object (docs/DESIGN.md, "Kinds and policies").
func (r *run) skip(set *objectSet) {
	if len(r.ro.skipTags) == 0 {
		return
	}
	var seeds []string
	for _, o := range set.byName {
		for _, t := range o.tags {
			if slices.Contains(r.ro.skipTags, t) {
				o.skipped = "tag " + t
				seeds = append(seeds, o.name)
				break
			}
		}
	}
	depth := dependentClosure(set.byName, nil, seeds)
	for name, d := range depth {
		if d == 1 {
			continue // preserve the explicit tag reason
		}
		o := set.byName[name]
		// A shortest path to an explicitly skipped object always has a
		// predecessor at depth d-1. The first such dependency gives a stable
		// reason, independent of map and queue iteration order.
		for _, to := range o.after {
			if depth[to] == d-1 {
				o.skipped = "references skipped " + to
				break
			}
		}
	}
}

// reverseDependencies indexes the edges within the selected object set.
func reverseDependencies(nodes map[string]*object, in func(string) bool) map[string][]string {
	reverse := make(map[string][]string)
	for name, o := range nodes {
		if !in(name) {
			continue
		}
		for _, to := range o.after {
			if in(to) {
				reverse[to] = append(reverse[to], name)
			}
		}
	}
	return reverse
}

// dependentClosure follows reverse dependencies from seeds within selected (nil:
// all objects). Each reached object has distance from the nearest seed plus one;
// zero denotes an unreached object. Every vertex and edge is visited at most a
// constant number of times, even in the presence of cycles.
func dependentClosure(nodes map[string]*object, selected map[string]bool, seeds []string) map[string]int {
	depth := make(map[string]int, len(seeds))
	if len(seeds) == 0 {
		return depth
	}
	in := func(name string) bool { return nodes[name] != nil && (selected == nil || selected[name]) }
	reverse := reverseDependencies(nodes, in)
	var queue []string
	for _, name := range seeds {
		if in(name) && depth[name] == 0 {
			depth[name] = 1
			queue = append(queue, name)
		}
	}
	for i := 0; i < len(queue); i++ {
		name := queue[i]
		for _, next := range reverse[name] {
			if depth[next] == 0 {
				depth[next] = depth[name] + 1
				queue = append(queue, next)
			}
		}
	}
	return depth
}

// moduleObjects returns the objects of a module not skipped by tag, in file order.
func (r *run) moduleObjects(m *Module) []*object {
	var out []*object
	for _, o := range r.objects().byModule[m.Name] {
		if o.skipped == "" {
			out = append(out, o)
		}
	}

	return out
}

// objectNames returns the names of moduleObjects.
func (r *run) objectNames(m *Module) []string {
	objs := r.moduleObjects(m)
	out := make([]string, len(objs))
	for i, o := range objs {
		out[i] = o.name
	}

	return out
}

// declaredNames returns the names of all objects of a module, skipped ones included.
func (r *run) declaredNames(m *Module) []string {
	objs := r.objects().byModule[m.Name]
	out := make([]string, 0, len(objs))
	for _, o := range objs {
		out = append(out, o.name)
	}

	return out
}

// declared are the objects of the modules of the run, skipped ones included.
func (r *run) declared() map[string]bool {
	out := make(map[string]bool)
	for _, module := range r.order {
		for _, o := range r.objects().byModule[module] {
			out[o.name] = true
		}
	}

	return out
}

// bootstrapOrder is order C (docs/DESIGN.md, "Order") for the modules bootstrapped by a
// run, given in install order: per module its objects outside the tail, passive
// before triggers wherever the references allow; then one tail of the initiators and
// of everything that references one, by module. Ties are broken by name. Skipped
// objects keep their place.
func (r *run) bootstrapOrder(modules []string) (map[string][]*object, []*object, error) {
	set := r.objects()
	rank := make(map[string]int, len(modules))
	in := make(map[string]bool)
	for i, m := range modules {
		rank[m] = i
		for _, o := range set.byModule[m] {
			in[o.name] = true
		}
	}
	var seeds []string
	for n := range in {
		if set.byName[n].class.Class == ddl.Initiator {
			seeds = append(seeds, n)
		}
	}
	tail := dependentClosure(set.byName, in, seeds)
	body := make(map[string][]*object, len(modules))
	for _, m := range modules {
		var nodes []*object
		for _, o := range set.byModule[m] {
			if tail[o.name] == 0 {
				nodes = append(nodes, o)
			}
		}
		sorted, err := topo(nodes, func(a, b *object) int {
			return cmp.Or(cmp.Compare(classRank(a), classRank(b)), cmp.Compare(a.name, b.name))
		})
		if err != nil {
			return nil, nil, err
		}
		body[m] = sorted
	}
	var nodes []*object
	for n := range tail {
		nodes = append(nodes, set.byName[n])
	}
	sorted, err := topo(nodes, func(a, b *object) int {
		return cmp.Or(cmp.Compare(rank[a.module], rank[b.module]), cmp.Compare(a.name, b.name))
	})

	return body, sorted, err
}

func classRank(o *object) int {
	if o.class.Class == ddl.Passive {
		return 0
	}

	return 1
}

// topo sorts nodes so that every node comes after the nodes of the set it references,
// taking the least ready node by less each time. Kahn's algorithm visits each edge
// once; a heap preserves the priority among ready nodes in O(log V).
func topo(nodes []*object, less func(a, b *object) int) ([]*object, error) {
	ranked := slices.Clone(nodes)
	slices.SortStableFunc(ranked, less)
	index := make(map[string]int, len(ranked))
	for i, o := range ranked {
		if _, exists := index[o.name]; exists {
			return nil, fmt.Errorf("%w: duplicate object %s/%s", ErrReferenceCycle, o.module, o.name)
		}
		index[o.name] = i
	}
	pending := make([]int, len(ranked))
	dependents := make([][]int, len(ranked))
	ready := &readyRanks{}
	for i, o := range ranked {
		for _, to := range o.after {
			if j, ok := index[to]; ok {
				pending[i]++
				dependents[j] = append(dependents[j], i)
			}
		}
		if pending[i] == 0 {
			*ready = append(*ready, i)
		}
	}
	heap.Init(ready)
	out := make([]*object, 0, len(nodes))
	for ready.Len() > 0 {
		i, _ := heap.Pop(ready).(int) // readyRanks stores only ints
		out = append(out, ranked[i])
		for _, j := range dependents[i] {
			pending[j]--
			if pending[j] == 0 {
				heap.Push(ready, j)
			}
		}
	}
	if len(out) != len(nodes) {
		var left []string
		for i, o := range ranked {
			if pending[i] > 0 {
				left = append(left, o.module+"/"+o.name)
			}
		}
		slices.Sort(left)
		return nil, fmt.Errorf("%w: %s", ErrReferenceCycle, strings.Join(left, ", "))
	}

	return out, nil
}

// readyRanks holds the positions of ready objects in the sorted priority order.
type readyRanks []int

func (r *readyRanks) Len() int           { return len(*r) }
func (r *readyRanks) Less(i, j int) bool { return (*r)[i] < (*r)[j] }
func (r *readyRanks) Swap(i, j int)      { (*r)[i], (*r)[j] = (*r)[j], (*r)[i] }
func (r *readyRanks) Push(x any) {
	i, _ := x.(int) // heap.Push is called only with an int
	*r = append(*r, i)
}

func (r *readyRanks) Pop() any {
	a := *r
	x := a[len(a)-1]
	*r = a[:len(a)-1]
	return x
}
