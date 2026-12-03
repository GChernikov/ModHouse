package rules

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/kind"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// moduleVisibility: the exposes list of a module (module.yaml exposes) names objects of
// the module, and no module depends on a module whose list is empty (a closed module: its
// objects are its own). Every entry of objects of a module matches one of its objects,
// and an opaque one no object of another module (opaque objects are looked up in the
// whole project). module_dependencies checks the references to the objects of
// other modules against the lists.
type moduleVisibility struct{}

func (moduleVisibility) Name() string { return "module_visibility" }

func (moduleVisibility) Check(c *Context) []Violation {
	owners := c.owners()
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, name := range m.Exposes {
			if owners[name] != m.Name {
				out = append(out, Violation{
					Module: m.Name, Path: modulePath(m),
					Message: fmt.Sprintf("exposes lists %s, which is not an object of module %s", name, m.Name),
				})
			}
		}
		out = append(out, objectEntries(m, owners)...)
		for _, d := range m.DependsOn {
			if dep := c.Project.Module(d); dep != nil && dep.HasExposes && len(dep.Exposes) == 0 {
				out = append(out, Violation{
					Module: m.Name, Path: modulePath(m),
					Message: fmt.Sprintf("%s depends on %s, which exposes nothing (exposes: []): list in %s "+
						"what %s depends on, or move it out of %s", m.Name, d, d, m.Name, d),
				})
			}
		}
	}

	return out
}

// objectEntries are the entries of objects of m that match no object of m, or as opaque
// an object of another module (owners: the module of every object).
func objectEntries(m *project.Module, owners map[string]string) []Violation {
	var out []Violation
	v := func(format string, args ...any) {
		out = append(out, Violation{Module: m.Name, Path: modulePath(m), Message: fmt.Sprintf(format, args...)})
	}
	names := slices.Sorted(maps.Keys(owners))
	for _, o := range m.Objects {
		own := slices.ContainsFunc(names, func(n string) bool { return owners[n] == m.Name && o.Matches(n) })
		other := slices.IndexFunc(names, func(n string) bool { return owners[n] != m.Name && o.Matches(n) })
		switch {
		case !own:
			v("objects: %s matches no object of module %s", o.Pattern, m.Name)
		case o.Opaque && other >= 0:
			v("objects: %s declares opaque %s of module %s too", o.Pattern, names[other], owners[names[other]])
		}
	}

	return out
}

// noForeignWrites: the statements of a module change only its own objects: those its
// schema files declare and those its migrations create, of no other module's schema
// files. A CREATE, its TO target, ALTER, DROP, TRUNCATE, INSERT, DELETE, UPDATE, RENAME,
// EXCHANGE, ATTACH and DETACH of an object of another module take it over silently.
// Objects of other databases and objects no module owns are not checked. A pause of a
// stream of another module is no change of it (pauses): a module pauses the stream that
// fills its source while it re-creates a materialized view of its own.
type noForeignWrites struct{}

func (noForeignWrites) Name() string { return "no_foreign_writes" }

func (noForeignWrites) Check(c *Context) []Violation {
	owners := c.owners()
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			stmts := c.Statements(f)
			paused := pauses(c, stmts)
			for i, s := range stmts {
				for _, n := range sqlfile.Changes(s) {
					owner := owners[n.Name]
					if !c.local(n) || owner == "" || owner == m.Name || paused[i] {
						continue
					}
					out = append(out, Violation{
						Module: m.Name, Path: f.Path, Line: s.Line,
						Message: fmt.Sprintf("%s changes %s of module %s: a module changes only its own objects; "+
							"do it in module %s%s", s.Keyword(0), n.Name, owner, owner, pauseHint(c, s, n.Name)),
					})
				}
			}
		}
	}

	return out
}

// Keywords of a pause.
const (
	kwDetach = "DETACH"
	kwAttach = "ATTACH"
)

// pauseHint is the advice for a DETACH or an ATTACH of a view over a stream that is no
// pause: how to pause it.
func pauseHint(c *Context, s sqlfile.Statement, name string) string {
	if k := s.Keyword(0); (k != kwDetach && k != kwAttach) || !c.Model().overStream(c, name) {
		return ""
	}

	return "; to pause its stream around a change of your own, detach it and attach it back in the same section"
}

// pauses returns the indexes of the statements of stmts that pause a stream: a DETACH of
// a materialized view over a stream followed, in the same section, by an ATTACH of it
// (docs/guides/MIGRATION_PLAYBOOK.md, "Pause a stream"). The messages wait in the
// broker meanwhile, so the statements between them miss no insert.
func pauses(c *Context, stmts []sqlfile.Statement) map[int]bool {
	out := make(map[int]bool)
	for i, s := range stmts {
		if s.Keyword(0) != kwDetach {
			continue
		}
		ns := sqlfile.Changes(s)
		if len(ns) != 1 || !c.Model().overStream(c, ns[0].Name) {
			continue
		}
		for j := i + 1; j < len(stmts) && stmts[j].Section == s.Section; j++ {
			if stmts[j].Keyword(0) == kwAttach && slices.Contains(sqlfile.Changes(stmts[j]), ns[0]) {
				out[i], out[j] = true, true

				break
			}
		}
	}

	return out
}

// owners maps an object to its module: the module whose schema files declare it, else
// the first module (in directory order) whose migrations create it. An object declared
// by two modules has none (unique_object_names reports it).
func (c *Context) owners() map[string]string {
	out := make(map[string]string)
	shared := make(map[string]bool)
	for _, sf := range c.SchemaFiles() {
		for _, obj := range objectNames(c, sf.File) {
			if o, ok := out[obj.name]; ok && o != sf.Module.Name {
				shared[obj.name] = true
			}
			out[obj.name] = sf.Module.Name
		}
	}
	for name := range shared {
		out[name] = ""
	}
	for _, m := range c.Project.Modules {
		for _, mig := range m.Migrations {
			for _, s := range c.Statements(&mig.File) {
				cr, ok := sqlfile.ParseCreate(s)
				if ok && out[cr.Name] == "" && !shared[cr.Name] &&
					c.local(sqlfile.Name{Database: cr.Database, Name: cr.Name}) {
					out[cr.Name] = m.Name
				}
			}
		}
	}

	return out
}

// local reports whether a name is of the project's database: unqualified, or qualified
// with its database variable (dump.database_var).
func (c *Context) local(n sqlfile.Name) bool {
	return n.Database == "" || c.DatabaseVar != "" && n.Database == "${"+c.DatabaseVar+"}"
}

// destructiveChange: the migrations added since the base ref do not destroy data
// without saying so (Up sections): a DROP TABLE, a DROP COLUMN, a TRUNCATE or a table
// created again (CREATE OR REPLACE TABLE, REPLACE TABLE) needs
// -- +modhouse allow destructive_change: <reason>. A DROP of a view or a dictionary
// holds no data. install does not refuse: plan shows what is destructive.
type destructiveChange struct{}

func (destructiveChange) Name() string { return "destructive_change" }

func (r destructiveChange) Check(c *Context) []Violation {
	if c.Base == nil {
		return nil
	}
	var out []Violation
	for _, m := range c.Project.Modules {
		base := c.Base.Module(m.Name)
		if base == nil {
			base = &project.Module{Name: m.Name}
		}
		applied := make(map[int64]bool)
		for _, mig := range base.Migrations {
			applied[mig.Version] = true
		}
		for _, mig := range m.Migrations {
			if applied[mig.Version] {
				continue
			}
			for _, d := range Destructive(c.Project, &mig.File) {
				out = append(out, Violation{
					Module: m.Name, Path: mig.Path, Line: d.Line,
					Message: d.What + ": if it is meant, say why on the line before it with " +
						"-- +modhouse allow destructive_change: <reason>",
				})
			}
		}
	}

	return out
}

// Destruction is a statement of a migration that destroys data (rule
// destructive_change; plan shows it).
type Destruction struct {
	Line int    `json:"line"`
	What string `json:"what"`
}

// Destructive returns the statements of the Up section of a migration that destroy
// data, by the kinds of the objects of p (a DROP TABLE of a view drops no data).
func Destructive(p *project.Project, f *project.File) []Destruction {
	views := viewNames(p)
	var out []Destruction
	for _, s := range sqlfile.Statements(string(f.Content)) {
		if s.Section != sqlfile.Up {
			continue
		}
		if what := destroys(s, views); what != "" {
			out = append(out, Destruction{Line: s.Line, What: what})
		}
	}

	return out
}

// destroys says how a statement destroys data ("" when it does not).
func destroys(s sqlfile.Statement, views map[string]bool) string {
	switch s.Keyword(0) {
	case "DROP":
		return dropDestroys(s, views)
	case "TRUNCATE":
		if n := sqlfile.Changes(s); len(n) == 1 {
			return "TRUNCATE " + n[0].Name + " deletes its rows"
		}
	case "REPLACE":
		if n := sqlfile.Changes(s); len(n) == 1 {
			return "REPLACE TABLE " + n[0].Name + " creates the table again without its rows"
		}
	case keywordCreate:
		if cr, ok := sqlfile.ParseCreate(s); ok && cr.OrReplace && cr.Kind == sqlfile.Table {
			return "CREATE OR REPLACE TABLE " + cr.Name + " creates the table again without its rows"
		}
	case "ALTER":
		a, ok := sqlfile.ParseAlter(s)
		if !ok {
			return ""
		}
		var cols []string
		for _, act := range a.Actions {
			if act.Verb == "DROP" && act.Target == "COLUMN" {
				cols = append(cols, act.Name)
			}
		}
		if len(cols) > 0 {
			return fmt.Sprintf("DROP COLUMN %s of %s drops its values", strings.Join(cols, ", "), a.Name)
		}
	}

	return ""
}

// dropDestroys says which tables a DROP TABLE drops with their data (a view written
// DROP TABLE holds none).
func dropDestroys(s sqlfile.Statement, views map[string]bool) string {
	d, ok := sqlfile.ParseDrop(s)
	if !ok || d.Kind != "TABLE" {
		return ""
	}
	var tables []string
	for _, n := range d.Names {
		if !views[n.Name] {
			tables = append(tables, n.Name)
		}
	}
	if len(tables) == 0 {
		return ""
	}

	return "DROP TABLE " + strings.Join(tables, ", ") + " drops its data"
}

// keywordCreate is the first word of a CREATE statement.
const keywordCreate = "CREATE"

// noData are the kinds of objects that hold no data of their own.
var noData = []string{kind.View, kind.MV, kind.RMV, kind.Dict}

// viewNames are the objects of p that hold no data of their own: views, materialized
// views and dictionaries, of schema files and created by migrations.
func viewNames(p *project.Project) map[string]bool {
	out := make(map[string]bool)
	add := func(s sqlfile.Statement) {
		if cr, ok := sqlfile.ParseCreate(s); ok {
			if k, _ := sqlfile.Source(cr, s.Text()); slices.Contains(noData, k) {
				out[cr.Name] = true
			}
		}
	}
	for _, m := range p.Modules {
		for _, f := range m.SQLFiles() {
			for _, s := range sqlfile.Statements(string(f.Content)) {
				add(s)
			}
		}
	}

	return out
}
