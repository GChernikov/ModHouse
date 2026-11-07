package modhouse

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// object is a schema object of the project as a run sees it (docs/DESIGN.md, "Order",
// "Kinds and policies"): kind, engine, references and class from schema.lock (from the
// schema file in a scratch install), the effect of the policies, the tags of policies
// and groups.
type object struct {
	module string
	name   string
	file   *File
	kind   string
	engine string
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
// to validate.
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
	classes := g.Classes(r.e.opts.classConfig())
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
	c, text, ok := r.firstCreate(f)
	if !ok {
		return nil, ddl.Locked{}, false
	}
	o := &object{module: m.Name, name: c.Name, file: f}
	o.kind, o.engine = sqlfile.Source(c, text)
	l := ddl.Locked{Name: c.Name, Kind: o.kind, Engine: o.engine, DDL: text}
	if entry, ok := r.lockEntry(m, c.Name); ok {
		o.kind, l.Kind, l.DDL = entry.Kind, entry.Kind, entry.DDL
		for to, kind := range entry.After {
			if kind == string(ddl.RefFiresOn) {
				l.FiresOn = append(l.FiresOn, to)
			}
		}
	} else if o.kind == project.KindMV {
		l.FiresOn = selectRefs(text, db)
	}
	o.effect = project.Apply(r.e.opts.policies, o.kind, o.engine)
	o.tags = append(slices.Clone(o.effect.Tags), project.GroupTags(r.e.opts.groups, m.SchemaPath(f))...)

	return o, l, true
}

// firstCreate returns the first CREATE of a schema file and the file with its variables
// expanded (the raw file when a variable is undefined: validate reports it).
func (r *run) firstCreate(f *File) (sqlfile.Create, string, bool) {
	text := string(f.Content)
	if lookup := r.lookup(); lookup != nil {
		if expanded, err := envsub.Expand(text, lookup); err == nil {
			text = expanded
		}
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
	for _, o := range set.byName {
		for _, t := range o.tags {
			if slices.Contains(r.ro.skipTags, t) {
				o.skipped = "tag " + t

				break
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, o := range set.byName {
			if o.skipped != "" {
				continue
			}
			for _, to := range o.after {
				if set.byName[to].skipped != "" {
					o.skipped, changed = "references skipped "+to, true

					break
				}
			}
		}
	}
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
	tail := make(map[string]bool)
	for n := range in {
		if set.byName[n].class.Class == ddl.Initiator {
			tail[n] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for n := range in {
			if !tail[n] && slices.ContainsFunc(set.byName[n].after, func(to string) bool { return tail[to] }) {
				tail[n], changed = true, true
			}
		}
	}
	body := make(map[string][]*object, len(modules))
	for _, m := range modules {
		var nodes []*object
		for _, o := range set.byModule[m] {
			if !tail[o.name] {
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
// taking the least ready node by less each time.
func topo(nodes []*object, less func(a, b *object) int) ([]*object, error) {
	in := make(map[string]bool, len(nodes))
	for _, o := range nodes {
		in[o.name] = true
	}
	done := make(map[string]bool, len(nodes))
	out := make([]*object, 0, len(nodes))
	for len(out) < len(nodes) {
		var next *object
		for _, o := range nodes {
			if done[o.name] || slices.ContainsFunc(o.after, func(to string) bool { return in[to] && !done[to] }) {
				continue
			}
			if next == nil || less(o, next) < 0 {
				next = o
			}
		}
		if next == nil {
			var left []string
			for _, o := range nodes {
				if !done[o.name] {
					left = append(left, o.module+"/"+o.name)
				}
			}
			slices.Sort(left)

			return nil, fmt.Errorf("%w: %s", ErrReferenceCycle, strings.Join(left, ", "))
		}
		done[next.name] = true
		out = append(out, next)
	}

	return out, nil
}
