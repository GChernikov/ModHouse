package engine

import (
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// A database read through a cluster (sqlfile.ClusterRef) is one of the servers of that
// cluster: a name equal to that of the dumped database does not say that it is this one.
// The dump writes it as a variable of the cluster and the database, the same for every
// object of the module, and keeps what the author wrote there instead (docs/spec/CLI.md,
// "Portable dump").

// inCluster is where reservedNames finds a variable of a sqlfile.ClusterRef.
const inCluster = "the arguments of cluster()"

// clusterNames are the bindings of the previous schema files of a module.
type clusterNames struct {
	module string
	lookup envsub.Lookup
	// files are the references of the previous file of each object.
	files map[string][]sqlfile.ClusterRef
	// databases and clusters are what the files write for a database of a cluster (both as
	// the server shows them) and for its cluster there: more than one, when they disagree.
	databases, clusters map[clusterDatabase][]string
}

// clusterDatabase is a database of a cluster, the context its variable belongs to.
type clusterDatabase struct{ cluster, database string }

// newClusterNames reads the files of m and compares them with the live objects of g.
func newClusterNames(m *Module, g *ddl.Graph, lookup envsub.Lookup) *clusterNames {
	c := &clusterNames{
		module: m.Name, lookup: lookup, files: map[string][]sqlfile.ClusterRef{},
		databases: map[clusterDatabase][]string{}, clusters: map[clusterDatabase][]string{},
	}
	files := schemaObjects(m)
	for _, object := range slices.Sorted(maps.Keys(files)) {
		c.files[object] = sqlfile.ClusterRefs(string(files[object].Content))
		o := g.Objects[object]
		if o == nil {
			continue
		}
		live := sqlfile.ClusterRefs(strings.ReplaceAll(o.Create, "${", "$${"))
		for n, was := range c.matched(object, live) {
			key := clusterDatabase{live[n].Cluster, live[n].Database}
			if len(envsub.Scan(was.Database)) > 0 && !slices.Contains(c.databases[key], was.Database) {
				c.databases[key] = append(c.databases[key], was.Database)
			}
			if len(envsub.Scan(was.Cluster)) > 0 && !slices.Contains(c.clusters[key], was.Cluster) {
				c.clusters[key] = append(c.clusters[key], was.Cluster)
			}
		}
	}

	return c
}

// matched returns the references of the previous file of object that live, those of the
// object now, still has, by the index in live: first the ones that give it with the values
// of this run, then, where as many of a table are left in both, in their order. The second
// does not hold for a variable a dump named after a database: it stands for that one only.
func (c *clusterNames) matched(object string, live []sqlfile.ClusterRef) map[int]sqlfile.ClusterRef {
	out := make(map[int]sqlfile.ClusterRef)
	var rest []sqlfile.ClusterRef
	for _, was := range c.files[object] {
		n := slices.IndexFunc(live, func(r sqlfile.ClusterRef) bool {
			_, taken := out[slices.Index(live, r)]

			return !taken && c.gives(was.Table, r.Table) && c.gives(was.Cluster, r.Cluster) &&
				(c.gives(was.Database, r.Database) || was.Database == c.variable(r) && !c.hasValue(r))
		})
		switch {
		case n >= 0:
			out[n] = was
		case !strings.HasPrefix(was.Database, "${"+envsub.Name(c.module, "cluster")+"."):
			rest = append(rest, was)
		}
	}
	free := make(map[string][]int)
	for n, r := range live {
		if _, taken := out[n]; !taken {
			free[r.Table] = append(free[r.Table], n)
		}
	}
	left := make(map[string][]sqlfile.ClusterRef)
	for _, was := range rest {
		left[was.Table] = append(left[was.Table], was)
	}
	for table, all := range left {
		if len(all) == len(free[table]) {
			for i, n := range free[table] {
				out[n] = all[i]
			}
		}
	}

	return out
}

// variable is what a dump writes for the database of r.
func (c *clusterNames) variable(r sqlfile.ClusterRef) string {
	return "${" + envsub.Name(c.module, "cluster", r.Cluster, r.Database) + "}"
}

// hasValue reports whether the variable of r has a value in this run.
func (c *clusterNames) hasValue(r sqlfile.ClusterRef) bool {
	_, ok := c.lookup(envsub.Name(c.module, "cluster", r.Cluster, r.Database))

	return ok
}

// gives reports whether text, with the values of this run, is the live name.
func (c *clusterNames) gives(text, live string) bool {
	want, err := sqlfile.Expand(text, c.lookup)
	if err != nil {
		return false
	}
	got, err := sqlfile.Expand(live, c.lookup) // '$${' is the server's own ${

	return err == nil && want == got
}

// literal returns text, the file of object, with the live names in its references that
// dumped still has: their variables are kept by clusterRefs.
func (c *clusterNames) literal(object, text, dumped string) string {
	refs, live := sqlfile.ClusterRefs(text), sqlfile.ClusterRefs(dumped)
	if len(refs) != len(c.files[object]) {
		return text
	}
	for n, was := range c.matched(object, live) {
		i := slices.Index(c.files[object], was)
		refs[i].Cluster, refs[i].Database = live[n].Cluster, live[n].Database
	}

	text, _ = sqlfile.BindClusterRefs(text, refs) // as many as it has

	return text
}

// clusterRefs returns the references of dumped, the DDL of object, with what the dump
// writes for each: the variables its previous file has there, those the module has for the
// same database of the same cluster, or a variable named after the two.
func (p *PortableDump) clusterRefs(object, dumped string) []sqlfile.ClusterRef {
	refs := sqlfile.ClusterRefs(dumped)
	matched := p.clusters.matched(object, refs)
	for n := range refs {
		live := clusterDatabase{refs[n].Cluster, refs[n].Database}
		place := "cluster." + live.cluster + "." + live.database
		was, ok := matched[n]
		to := live
		if known := p.clusters.clusters[live]; len(known) == 1 {
			to.cluster = known[0]
		}
		if ok { // its own file says it
			to.cluster = was.Cluster
		}
		switch known := p.clusters.databases[live]; {
		case ok && len(envsub.Scan(was.Database)) > 0:
			to.database = was.Database
		case len(known) == 1:
			to.database = known[0]
		default:
			to.database = p.clusterVariable(object, place, refs[n])
		}
		if len(envsub.Scan(to.cluster)) == 0 {
			to.cluster = live.cluster
			p.dependsOn(object, live.cluster)
		}
		p.observeCluster(object, place, to.cluster, live.cluster)
		p.observeCluster(object, place, to.database, live.database)
		refs[n].Cluster, refs[n].Database = to.cluster, to.database
	}

	return refs
}

// clusterVariable is the variable of a database of a cluster, the same for every object of
// the module. The schema files that have it elsewhere are a conflict.
func (p *PortableDump) clusterVariable(object, place string, r sqlfile.ClusterRef) string {
	text := p.clusters.variable(r)
	for _, at := range p.reserved[strings.Trim(text, "${}")] {
		if at != inCluster {
			p.keeper.conflict(object, text+", the variable of this place, stands at "+at+" in the schema "+
				"files: give that one another name", place)
		}
	}

	return text
}

// dependsOn records the cluster an object names as it is.
func (p *PortableDump) dependsOn(object, cluster string) {
	d := ddl.Dependency{Kind: "cluster", Name: cluster, Object: object}
	if !slices.Contains(p.Dependencies, d) {
		p.Dependencies = append(p.Dependencies, d)
	}
}

// observeCluster records the variables of text, which the dump writes for the live name
// at place, and a conflict where they cannot give it.
func (p *PortableDump) observeCluster(object, place, text, live string) {
	vars := envsub.Scan(text)
	if len(vars) == 0 {
		return
	}
	b := p.keeper.observe(object, place, sqlfile.QuoteString(text), sqlfile.QuoteString(live))
	if !b.alone && !p.clusters.gives(text, live) {
		p.keeper.conflict(object, "with the values of this run the placeholders do not give "+live, place)
	}
	for _, ph := range vars {
		v := Variable{Name: ph.Name, Object: object, Place: place, Value: b.value}
		if ph.Name != p.dbVar && !slices.Contains(p.Variables, v) {
			p.Variables = append(p.Variables, v)
		}
	}
}
