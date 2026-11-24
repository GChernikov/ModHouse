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

// oneViewPerStream: a lazy streaming source (Kafka, FileLog, …: Context.Streaming) is
// read by at most one materialized view (docs/DESIGN.md, "Order"). The source starts
// reading when its views are ready, and it is ready with the first one: on an install
// with messages waiting, the views created after it miss what it has read, and a view
// dropped and re-created by a migration misses what the others consume meanwhile. The
// views of a source are those whose schema.lock entry has it as fires_on.
type oneViewPerStream struct{}

func (oneViewPerStream) Name() string { return "one_view_per_stream" }

// refFiresOn is the kind of reference of a view to the table it fires on in schema.lock.
const refFiresOn = "fires_on"

func (oneViewPerStream) Check(c *Context) []Violation {
	if c.Streaming == nil {
		return nil
	}
	type source struct {
		sf     SchemaFile
		line   int
		engine string
	}
	sources := make(map[string]source)
	for _, sf := range c.SchemaFiles() {
		k, engine := c.Kind(sf)
		if k != kind.Table || !c.Streaming(engine) {
			continue
		}
		for _, obj := range objectNames(c, sf.File) {
			sources[obj.name] = source{sf: sf, line: obj.line, engine: engine}
		}
	}
	views := firedViews(c.Project)
	var out []Violation
	for _, name := range slices.Sorted(maps.Keys(views)) {
		vs := views[name]
		s, ok := sources[name]
		if !ok || len(vs) < 2 {
			continue
		}
		out = append(out, Violation{
			Module: s.sf.Module.Name, Path: s.sf.File.Path, Line: s.line,
			Message: fmt.Sprintf("%s (engine %s) is read by %d materialized views (%s): a streaming source "+
				"starts reading as soon as one of its views is ready, so on an install with messages waiting "+
				"the views created after the first one miss them, and a view dropped and re-created by a "+
				"migration misses what the others consume meanwhile; read %s with one materialized view "+
				"into a table and attach the others to that table", name, s.engine, len(vs),
				strings.Join(vs, ", "), name),
		})
	}

	return out
}

// firedViews maps every table that materialized views fire on to those views, sorted, by
// the fires_on edges of the schema.lock files of the projects.
func firedViews(ps ...*project.Project) map[string][]string {
	out := make(map[string][]string)
	for _, p := range ps {
		for _, m := range p.Modules {
			if m.Lock == nil {
				continue
			}
			for name, o := range m.Lock.Objects {
				for to, ref := range o.After {
					if ref == refFiresOn && !slices.Contains(out[to], name) {
						out[to] = append(out[to], name)
					}
				}
			}
		}
	}
	for to := range out {
		slices.Sort(out[to])
	}

	return out
}

// renameOfViewSource: the migrations added since the base ref do not
// RENAME a table that materialized views fire on (by schema.lock at the base ref or
// now). Up to ClickHouse 26.3 the views stay with the name and fire on the next table
// that takes it; on 26.10 their edge moves to the renamed table while their query still
// names the old one, and neither table fires them (docs/research/SERVER_FACTS.md,
// addendum 2026-11-10). EXCHANGE TABLES and CREATE OR REPLACE TABLE keep the views at
// the name on every release. Up sections only: a Down that renames back undoes its Up.
type renameOfViewSource struct{}

func (renameOfViewSource) Name() string { return "rename_of_view_source" }

func (renameOfViewSource) Check(c *Context) []Violation {
	if c.Base == nil {
		return nil
	}
	views := firedViews(c.Base, c.Project)
	var out []Violation
	for _, m := range c.Project.Modules {
		base := c.Base.Module(m.Name)
		if base == nil {
			base = &project.Module{Name: m.Name}
		}
		scripts, before := refreshScripts(base, m)
		for _, sc := range scripts[before:] {
			for _, st := range sqlfile.Statements(sc.Raw) {
				if st.Section != sqlfile.Up {
					continue // Down undoes Up: its RENAME puts a table back
				}
				for _, p := range sqlfile.RenamedTables(st) {
					vs := views[p[0]]
					if len(vs) == 0 {
						continue
					}
					out = append(out, Violation{
						Module: m.Name, Path: sc.Path, Line: st.Line,
						Message: fmt.Sprintf("RENAME of %s, which materialized views fire on (%s): up to ClickHouse "+
							"26.3 they stay with the name %s and fire on the next table that takes it, on 26.10 they "+
							"fire on neither table, and the inserts are lost with no error; swap the tables with "+
							"EXCHANGE TABLES, or redefine %s with CREATE OR REPLACE TABLE, which keep the views at "+
							"the name", p[0], strings.Join(vs, ", "), p[0], p[0]),
					})
				}
			}
		}
	}

	return out
}
