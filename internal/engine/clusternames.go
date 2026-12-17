package engine

import (
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// A database read through a cluster (sqlfile.ClusterRef) is one of the servers of that
// cluster: a name equal to that of the dumped database does not say that it is this one.
// The dump writes a variable named after the cluster and the database, unless the file of
// the object has one that gives them in this run (docs/spec/CLI.md, "Portable dump").

// clusterVariable is the variable of a dump for the database of r.
func clusterVariable(module string, r sqlfile.ClusterRef) string {
	return envsub.Name(module, "cluster", r.Cluster, r.Database)
}

// databaseOfCluster returns the variable text is, and the database it is named after; ""
// when it is not a clusterVariable, of whatever module.
func databaseOfCluster(text string) (string, string) {
	name, _ := wholeVariable(text)
	if parts := envsub.Parts(name); len(parts) == 4 && parts[1] == "cluster" {
		return name, parts[3]
	}

	return "", ""
}

// values are those of this run; a variable a dump named after a database of a cluster
// (clusterVariable) that has none stands for that database.
func (p *PortableDump) values(text string) envsub.Lookup {
	run, named := p.keeper.e.lookup(), make(map[string]string)
	for _, r := range sqlfile.ClusterRefs(text) {
		if name, db := databaseOfCluster(r.Database); name != "" {
			named[name] = db
		}
	}

	return func(name string) (string, bool) {
		if v, ok := run(name); ok {
			return v, true
		}
		v, ok := named[name]

		return v, ok
	}
}

// sameName reports whether text, of a file, is the live name with the values of lookup.
func sameName(text, live string, lookup envsub.Lookup) bool {
	want, err := sqlfile.Expand(text, lookup)
	if err != nil {
		return false
	}
	got, err := sqlfile.Expand(live, lookup) // '$${' is the server's own ${

	return err == nil && want == got
}

// clusterRefs returns the cluster references of dumped, the DDL of object, with what the
// dump writes for each: what its previous file has for the same database of the same
// cluster, else the clusterVariable. A variable of the author for another one is a
// conflict.
func (p *PortableDump) clusterRefs(object, previous, dumped string) []sqlfile.ClusterRef {
	refs, old := sqlfile.ClusterRefs(dumped), sqlfile.ClusterRefs(previous)
	lookup := p.values(previous)
	for _, was := range old {
		automatic, _ := databaseOfCluster(was.Database)
		if len(envsub.Scan(was.Cluster)) == 0 && (automatic != "" || len(envsub.Scan(was.Database)) == 0) ||
			slices.ContainsFunc(refs, func(r sqlfile.ClusterRef) bool { return sameRef(was, r, lookup) }) {
			continue
		}
		p.keeper.conflict(object, "with the values of this run the object does not read "+was.Database+" of "+
			was.Cluster+", which its file has: write the SQL the server shows into the file, with the variable it "+
			"needs",
			"cluster."+was.Cluster+"."+was.Database)
	}
	for n, r := range refs {
		refs[n].Cluster, refs[n].Database = p.clusterBinding(object, old, r, lookup)
	}

	return refs
}

// sameRef reports whether was, of a file, is the database and the cluster of r.
func sameRef(was, r sqlfile.ClusterRef, lookup envsub.Lookup) bool {
	return sameName(was.Cluster, r.Cluster, lookup) && sameName(was.Database, r.Database, lookup)
}

// clusterBinding returns what the dump writes for the cluster and the database of r.
func (p *PortableDump) clusterBinding(object string, old []sqlfile.ClusterRef, r sqlfile.ClusterRef,
	lookup envsub.Lookup,
) (string, string) {
	var texts []string
	cluster, database := r.Cluster, ""
	for _, was := range old {
		text := was.Database + " of " + was.Cluster
		if len(envsub.Scan(text)) == 0 || slices.Contains(texts, text) || !sameRef(was, r, lookup) {
			continue
		}
		texts = append(texts, text)
		cluster = was.Cluster
		if len(envsub.Scan(was.Database)) > 0 {
			database = was.Database
		}
	}
	place := "cluster." + r.Cluster + "." + r.Database
	if len(texts) > 1 {
		p.keeper.conflict(object, "the file has more than one variable for this database: "+strings.Join(texts, ", ")+
			"; write the SQL the server shows into the file, with the one meant", place)
	}
	if database != "" {
		return cluster, database
	}
	name := clusterVariable(p.module, r)
	database = "${" + name + "}"
	if _, ok := lookup(name); ok && !sameName(database, r.Database, lookup) {
		p.keeper.conflict(object, database+", the variable of this database, has another value in this run", place)
	}

	return cluster, database
}

// reportClusters records what content, the file of object, names of dumped, the same DDL as
// the server shows it.
func (p *PortableDump) reportClusters(object, dumped, content string) {
	live := sqlfile.ClusterRefs(dumped)
	for n, r := range sqlfile.ClusterRefs(content) {
		if len(envsub.Scan(r.Cluster)) == 0 {
			p.dependsOn("cluster", r.Cluster, object)
		}
		if n >= len(live) {
			continue
		}
		place := "cluster." + live[n].Cluster + "." + live[n].Database
		p.variables(object, place, sqlfile.QuoteString(r.Cluster), sqlfile.QuoteString(live[n].Cluster), false)
		p.variables(object, place, sqlfile.QuoteString(r.Database), sqlfile.QuoteString(live[n].Database), false)
	}
}
