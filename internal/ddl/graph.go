package ddl

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/kind"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Graph is the object graph of the current database (docs/DESIGN.md, "Order"): the
// references of every object found by a lexical scan of its DDL as the server prints
// it, next to what the server itself records about the object.
type Graph struct {
	Database string
	Objects  map[string]*Object
}

// Object is a node of the graph.
type Object struct {
	Name   string
	Engine string
	// Create is create_table_query (read settings pinned, implicit indexes removed); Select its as_select.
	Create, Select string
	// Params are the parameters of a parameterised view, name to type
	// (system.tables.parameterized_view_parameters).
	Params map[string]string
	// Refs are the references to objects of the database (self-references dropped),
	// one per target and kind, in the order of the DDL. The table an MV fires on is
	// RefFiresOn instead of RefSelect.
	Refs []Edge
	// External are the references to objects of other databases, To = "db.name".
	External []Edge
	// Missing are references to names of the database that do not exist. An unqualified
	// table position naming no object may be a table function or a CTE and is not
	// missing; one the server qualified with the database is (it qualifies every table
	// of a view's query, also a dropped one, and never a CTE).
	Missing []Edge
	// FiresOn are the tables whose inserts fire this materialized view
	// (system.tables.dependencies_* of the tables, reversed).
	FiresOn []string
	// Loading is system.tables.loading_dependencies_* (objects of the database).
	Loading []string
	// Target is system.tables.target_table where the server has the column (26.8+).
	Target   string
	Refusals []sqlfile.Refusal
	// Refresh: a refreshable materialized view; Empty: created with EMPTY.
	Refresh, Empty bool
	// Confirmed are the targets of Refs and External the server confirmed: recorded in
	// its dependency columns (FiresOn, Loading, Target) or logged by a probe (the tables
	// a DESCRIBE of the view reads, the target a fired view writes into).
	Confirmed map[string]bool
	// Described: the server logged a DESCRIBE of the query of the view (Probes.Reads);
	// TableFunctions are the table functions it logged.
	Described      bool
	TableFunctions []string
	// Aggregates: a materialized view whose outer query aggregates (MarkAggregates);
	// PicksRows: each of its aggregate functions, if any, picks the value of a row
	// (sqlfile.PicksRows).
	Aggregates, PicksRows bool
}

// confirm records that the server confirmed the references to names.
func (o *Object) confirm(names ...string) {
	if o.Confirmed == nil {
		o.Confirmed = make(map[string]bool)
	}
	for _, n := range names {
		o.Confirmed[n] = true
	}
}

// Unconfirmed returns the targets of Refs and External the server did not confirm,
// sorted.
func (o *Object) Unconfirmed() []string {
	var out []string
	for _, e := range append(slices.Clone(o.Refs), o.External...) {
		if !o.Confirmed[e.To] {
			out = append(out, e.To)
		}
	}
	slices.Sort(out)

	return slices.Compact(out)
}

// RefFiresOn is the reference of a materialized view to the table it fires on.
const RefFiresOn sqlfile.RefKind = "fires_on"

// Edge is a reference of an object.
type Edge struct {
	To   string
	Kind sqlfile.RefKind
	Line int
}

// IsMV reports whether the object is a materialized view that fires on inserts (not
// refreshable).
func (o *Object) IsMV() bool { return o.Engine == engineMV && !o.Refresh }

// IsRMV reports whether the object is a refreshable materialized view.
func (o *Object) IsRMV() bool { return o.Engine == engineMV && o.Refresh }

// WritesInto returns the objects of the database the object writes into: the TO
// target of a (refreshable) materialized view, the destination of Buffer /
// Distributed.
func (o *Object) WritesInto() []string {
	var out []string
	for _, e := range o.Refs {
		if e.Kind == sqlfile.RefTo || e.Kind == sqlfile.RefEngine && o.forwards() {
			out = append(out, e.To)
		}
	}

	return out
}

// forwards reports whether the object forwards inserts to another table.
func (o *Object) forwards() bool { return o.Engine == engineBuffer || o.Engine == engineDistributed }

// RefNames returns the distinct targets of Refs, sorted.
func (o *Object) RefNames() []string {
	out := make([]string, 0, len(o.Refs))
	for _, e := range o.Refs {
		out = append(out, e.To)
	}
	slices.Sort(out)

	return slices.Compact(out)
}

func (o *Object) has(name string, kind sqlfile.RefKind) bool {
	return slices.ContainsFunc(o.Refs, func(e Edge) bool { return e.To == name && e.Kind == kind })
}

func (o *Object) refers(name string) bool {
	return slices.ContainsFunc(o.Refs, func(e Edge) bool { return e.To == name })
}

// Names returns the names of the objects, sorted.
func (g *Graph) Names() []string { return slices.Sorted(maps.Keys(g.Objects)) }

// Tables projects the same catalog as Tables(ctx, conn) from a graph already read
// from that database: names in order, engines, and parameterized view flags.
func (g *Graph) Tables() []Table {
	out := make([]Table, 0, len(g.Objects))
	for _, name := range g.Names() {
		o := g.Objects[name]
		out = append(out, Table{Name: name, Engine: o.Engine, Parameterized: len(o.Params) > 0})
	}
	return out
}

// ReadGraph reads the objects of the current database and scans their DDL. Temporary
// tables and .inner tables are skipped; a replacement in progress is waited for (settled).
func ReadGraph(ctx context.Context, c Conn) (*Graph, error) {
	return settled(ctx, func() (*Graph, error) { return readGraph(ctx, c) }, (*Graph).Names)
}

func readGraph(ctx context.Context, c Conn) (*Graph, error) {
	db, err := CurrentDatabase(ctx, c)
	if err != nil {
		return nil, err
	}
	target := "''"
	var has uint64
	if err := c.QueryRowContext(ctx, `SELECT count() FROM system.columns
WHERE database = 'system' AND table = 'tables' AND name = 'target_table'`).Scan(&has); err != nil {
		return nil, fmt.Errorf("read graph: %w", err)
	}
	if has > 0 {
		// The target of an MV without TO is its .inner table, skipped like all of them.
		target = "if(target_database = database AND NOT startsWith(target_table, '.'), target_table, '')"
	}
	rows, err := c.QueryContext(readContext(ctx), `SELECT name, engine, create_table_query, as_select,
    arrayFilter((n, d) -> d = database, dependencies_table, dependencies_database),
    arrayFilter((n, d) -> d = database, loading_dependencies_table, loading_dependencies_database), `+target+`,
    arrayMap(p -> tupleElement(p, 1), parameterized_view_parameters),
    arrayMap(p -> tupleElement(p, 2), parameterized_view_parameters)
FROM system.tables
WHERE database = currentDatabase() AND NOT is_temporary AND NOT startsWith(name, '.')
ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("read graph: %w", err)
	}
	defer rows.Close()
	g := &Graph{Database: db, Objects: make(map[string]*Object)}
	dependents := make(map[string][]string)
	for rows.Next() {
		o := &Object{}
		var deps, params, types []string
		if err := rows.Scan(&o.Name, &o.Engine, &o.Create, &o.Select, &deps, &o.Loading, &o.Target,
			&params, &types); err != nil {
			return nil, fmt.Errorf("read graph: %w", err)
		}
		for i, p := range params {
			if o.Params == nil {
				o.Params = make(map[string]string, len(params))
			}
			o.Params[p] = types[i]
		}
		o.Create = dropImplicitIndexes(o.Create)
		g.Objects[o.Name] = o
		dependents[o.Name] = deps
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read graph: %w", err)
	}
	engines := make(map[string]string, len(g.Objects))
	for name, o := range g.Objects {
		engines[name] = o.Engine
	}
	for mv, tables := range firesOn(dependents, engines) {
		g.Objects[mv].FiresOn = tables
	}
	for _, o := range g.Objects {
		g.scan(o)
		// What the server's columns record: the tables an MV fires on are fires_on by
		// construction, a loading dependency and the target are named by the server.
		o.confirm(o.FiresOn...)
		o.confirm(o.Loading...)
		if o.Target != "" {
			o.confirm(o.Target)
		}
	}

	return g, nil
}

// MarkAggregates sets Aggregates (and PicksRows) of every materialized view (not
// refreshable) whose outer query aggregates, by the aggregate functions and combinators
// of the server (sqlfile.Aggregates over as_select as the server prints it).
func MarkAggregates(ctx context.Context, c Conn, g *Graph) error {
	functions := make(map[string]bool)
	var combinators []string
	for q, add := range map[string]func(string, bool){
		"SELECT name, case_insensitive FROM system.functions WHERE is_aggregate": func(n string, ci bool) {
			if ci {
				n = strings.ToLower(n)
			}
			functions[n] = true
		},
		"SELECT name, false FROM system.aggregate_function_combinators": func(n string, _ bool) {
			combinators = append(combinators, n)
		},
	} {
		if err := scanNames(ctx, c, q, add); err != nil {
			return err
		}
	}
	is := sqlfile.AggregateFunctions(functions, combinators)
	for _, o := range g.Objects {
		a := sqlfile.NoAggregation
		if o.IsMV() {
			a = sqlfile.Aggregates(o.Select, is)
		}
		o.Aggregates, o.PicksRows = a != sqlfile.NoAggregation, a == sqlfile.PicksRows
	}

	return nil
}

func scanNames(ctx context.Context, c Conn, q string, add func(string, bool)) error {
	rows, err := c.QueryContext(ctx, q)
	if err != nil {
		return fmt.Errorf("aggregate functions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			name string
			ci   bool
		)
		if err := rows.Scan(&name, &ci); err != nil {
			return fmt.Errorf("aggregate functions: %w", err)
		}
		add(name, ci)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("aggregate functions: %w", err)
	}

	return nil
}

// elsewhere reports whether r, a reference of o, is an object of another server: one named
// with a HOST that the server does not record as a loading dependency of o.
func (g *Graph) elsewhere(o *Object, r sqlfile.Ref) bool {
	here := (r.Database == "" || r.Database == g.Database) && slices.Contains(o.Loading, r.Name)

	return r.Remote && !here
}

// scan fills the references of an object from its DDL.
func (g *Graph) scan(o *Object) {
	s := sqlfile.ScanRefs(o.Create)
	o.Refresh, o.Empty, o.Refusals = s.Refresh, s.Empty, s.Refusals
	seen := make(map[Edge]bool)
	refs := slices.DeleteFunc(s.Refs, func(r sqlfile.Ref) bool { return g.elsewhere(o, r) })
	for _, r := range refs {
		e := Edge{To: r.Name, Kind: r.Kind}
		if r.Database != "" && r.Database != g.Database {
			e.To = r.Database + "." + r.Name
			if !seen[e] {
				seen[e] = true
				e.Line = r.Line
				o.External = append(o.External, e)
			}

			continue
		}
		if e.To == o.Name {
			continue // an RMV reading its own target, a self-join
		}
		if _, ok := g.Objects[e.To]; !ok {
			if e.Kind != sqlfile.RefSelect || r.Database != "" {
				e.Line = r.Line
				o.Missing = append(o.Missing, e)
			}

			continue
		}
		if e.Kind == sqlfile.RefSelect && slices.Contains(o.FiresOn, e.To) {
			e.Kind = RefFiresOn
		}
		if !seen[e] {
			seen[e] = true
			e.Line = r.Line
			o.Refs = append(o.Refs, e)
		}
	}
}

// Problem is something about an object that makes the graph unusable as the order of
// a fresh install: a reference the scan cannot resolve, an edge the server sees and
// the scan does not, a failed probe.
type Problem struct {
	Object string
	Line   int // line of the object's DDL as the server prints it; 0: the object
	Text   string
	Advice string
}

func (p Problem) String() string {
	s := p.Object
	if p.Line > 0 {
		s += fmt.Sprintf(" (line %d)", p.Line)
	}
	s += ": " + p.Text
	if p.Advice != "" {
		s += "; " + p.Advice
	}

	return s
}

// Check compares the scan with what the server records about every object: its
// loading dependencies, the tables it fires on, its target. Refused references of
// objects not in opaque are problems too.
func (g *Graph) Check(opaque map[string]bool) []Problem {
	var out []Problem
	for _, name := range g.Names() {
		o := g.Objects[name]
		if !opaque[name] {
			for _, r := range o.Refusals {
				out = append(out, Problem{Object: name, Line: r.Line, Text: r.What, Advice: r.Advice})
			}
		}
		missing := make(map[string]bool)
		for _, e := range o.Missing {
			// One per missing object: its first reference.
			if missing[e.To] {
				continue
			}
			missing[e.To] = true
			what := fmt.Sprintf("%s (%s)", e.To, e.Kind)
			if e.Kind == sqlfile.RefSelect {
				what = e.To // a table or a view the query reads
			}
			out = append(out, Problem{
				Object: name, Line: e.Line, Text: "refers to " + what + ", which does not exist",
			})
		}
		for _, d := range o.Loading {
			if d != name && !o.refers(d) && !opaque[name] {
				out = append(out, unseen(name, d, "system.tables.loading_dependencies"))
			}
		}
		for _, d := range o.FiresOn {
			if !o.has(d, RefFiresOn) && !opaque[name] {
				out = append(out, unseen(name, d, "system.tables.dependencies"))
			}
		}
		if o.Target != "" && !slices.Contains(o.WritesInto(), o.Target) {
			out = append(out, unseen(name, o.Target, "system.tables.target_table"))
		}
		if p, ok := firesOnNothing(o); ok && !opaque[name] {
			out = append(out, p)
		}
	}

	return out
}

// firesOnNothing: a materialized view that reads objects of the database but that no
// table lists in dependencies_*, so no insert fires it. Seen on an upgrade path where
// an MV was dropped without SYNC and created again under its name (SERVER_FACTS); an MV
// over a table of another database or a table function is left alone (its source is
// not in the catalog of this database).
func firesOnNothing(o *Object) (Problem, bool) {
	if !o.IsMV() || len(o.FiresOn) > 0 ||
		slices.ContainsFunc(o.External, func(e Edge) bool { return e.Kind == sqlfile.RefSelect }) {
		return Problem{}, false
	}
	var reads []string
	for _, e := range o.Refs {
		if e.Kind == sqlfile.RefSelect {
			reads = append(reads, e.To)
		}
	}
	if len(reads) == 0 {
		return Problem{}, false
	}

	return Problem{
		Object: o.Name,
		Text: fmt.Sprintf("reads %s but fires on no table: no table lists it in system.tables.dependencies, "+
			"so an insert does not fire it", strings.Join(reads, ", ")),
		Advice: "if it was dropped without SYNC and created again, re-create it with DROP TABLE … SYNC first; " +
			"otherwise check that its FROM names the table it should fire on",
	}, true
}

func unseen(object, dep, source string) Problem {
	return Problem{
		Object: object,
		Text: fmt.Sprintf("the server records a dependency on %s (%s) that the scan of its DDL does not find",
			dep, source),
		Advice: "report it to modhouse with the DDL; declaring the object opaque (graph.opaque) makes it an initiator",
	}
}

// Closure returns the objects reachable from name along Refs (name excluded).
func (g *Graph) Closure(name string) map[string]bool {
	out := make(map[string]bool)
	var walk func(string)
	walk = func(n string) {
		o, ok := g.Objects[n]
		if !ok {
			return
		}
		for _, e := range o.Refs {
			if !out[e.To] {
				out[e.To] = true
				walk(e.To)
			}
		}
	}
	walk(name)
	delete(out, name)

	return out
}

// Locked is an object as schema.lock (or, before refresh, its schema file) records it.
type Locked struct {
	Name string
	// Kind is the kind (table, view, mv, rmv, dict, other); Engine the engine, "" to take
	// it from the DDL.
	Kind, Engine string
	DDL          string
	// FiresOn are the objects it references as fires_on.
	FiresOn []string
}

// GraphOf builds the graph of objects recorded by schema.lock: the engine from the kind
// or the DDL, the tables an MV fires on from the lock, the references from a scan of
// the DDL; names qualified with database db are its objects. Classes of this graph
// equal those of the database the lock was dumped from.
func GraphOf(db string, objects []Locked) *Graph {
	g := &Graph{Database: db, Objects: make(map[string]*Object, len(objects))}
	for _, l := range objects {
		o := &Object{Name: l.Name, Create: l.DDL, FiresOn: l.FiresOn, Engine: l.Engine}
		switch {
		case o.Engine != "":
		case l.Kind == kind.View:
			o.Engine = engineView
		case l.Kind == kind.MV, l.Kind == kind.RMV:
			o.Engine = engineMV
		default:
			o.Engine = sqlfile.ScanRefs(l.DDL).Engine
		}
		g.Objects[l.Name] = o
	}
	for _, o := range g.Objects {
		// A lock older than the files may name a table no file creates any more.
		o.FiresOn = slices.DeleteFunc(slices.Clone(o.FiresOn), func(s string) bool { return g.Objects[s] == nil })
		g.scan(o)
	}

	return g
}
