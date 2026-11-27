package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// proveGraph reads the object graph of the scratch database and proves it against the
// server (docs/DESIGN.md, "Order"): the server's own dependency columns, the tables a
// DESCRIBE of every view logs, the views an insert into every local table fires, the
// load of every dictionary with a local source, the first refresh of every refreshable
// view; plus the cycles order cannot fix. Warnings are logged. The graph is returned
// with what the server confirmed of its references (schema.lock, "unconfirmed"). scripts
// are those the install ran and trace what they did: the file of an object a migration
// dropped or renamed is no problem (schema refresh removes it), a file the install did
// not run creates nothing. installed are the modules of the install: the files of
// another one (a module depending on those refreshed) are not expected in it.
func (e *Engine) proveGraph(ctx context.Context, scripts []sqlfile.Script, trace *sqlfile.Trace,
	installed map[string]bool,
) (*ddl.Graph, error) {
	g, err := ddl.ReadGraph(ctx, e.db)
	if err != nil {
		return nil, err
	}
	p, err := e.Load()
	if err != nil {
		return nil, err
	}
	files := schemaFilesOf(p, installed)
	markEmpty(g, files, scripts, trace)
	cc := e.opts.classes
	cc.Opaque = opaqueOf(p, g, scripts, trace)
	problems := g.Check(cc.Opaque)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		_, gone := trace.Gone[name]
		ran := slices.ContainsFunc(scripts, func(s sqlfile.Script) bool {
			return s.Schema && s.Path == files[name].Path
		})
		switch {
		case g.Objects[name] != nil, gone:
		case !ran:
			problems = append(problems, ddl.Problem{
				Object: name,
				Text:   "no object: the schema of the base ref does not create it and no migration does",
				Advice: "a new object of an installed module needs a migration that creates it; schema refresh " +
					"then writes its file (schema/ is not edited by hand)",
			})
		default:
			problems = append(problems, ddl.Problem{
				Object: name,
				Text:   "created, but system.tables does not list it: not an object of the database",
				Advice: "modhouse manages tables, views, dictionaries and other objects of system.tables; " +
					"functions come in v0.2, global objects (users, roles, policies, workloads) are another tool's job",
			})
		}
	}
	cycles, warnings := g.Cycles(cc)
	problems = append(problems, cycles...)
	for _, w := range warnings {
		errcode.Warning(ctx, e.opts.logger, "graph_workaround",
			"object graph", "object", w.Object, "warning", w.Text, "advice", w.Advice)
	}

	conn, err := e.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("probe connection: %w", err)
	}
	defer conn.Close()
	probes := &ddl.Probes{DB: conn, Graph: g, Opaque: cc.Opaque, Insertable: insertable, Logger: e.opts.logger}
	for _, step := range []struct {
		name string
		run  func(context.Context) ([]ddl.Problem, error)
	}{
		// Refreshes and dictionaries before the data flow probe: they see the database as
		// installed, not the rows of its inserts (a refresh, or its retry, after them may
		// succeed where the first one fails).
		{"describe", probes.Reads},
		{"refreshes", func(ctx context.Context) ([]ddl.Problem, error) { return probes.Refreshes(ctx), nil }},
		{"dictionaries", func(ctx context.Context) ([]ddl.Problem, error) { return probes.Dictionaries(ctx), nil }},
		{"data flow", probes.Flow},
	} {
		start := time.Now()
		ps, err := step.run(ctx)
		if err != nil {
			return nil, fmt.Errorf("graph probe %s: %w", step.name, err)
		}
		e.opts.logger.InfoContext(ctx, "graph probe", "probe", step.name, "problems", len(ps),
			"duration", time.Since(start).Round(time.Millisecond))
		problems = append(problems, ps...)
	}
	e.warnUnconfirmed(ctx, g)
	if len(problems) == 0 {
		return g, nil
	}
	ge := &GraphError{}
	for _, p := range problems {
		gp := GraphProblem{Object: p.Object, Text: p.Text, Advice: p.Advice}
		if f, ok := files[p.Object]; ok {
			gp.File = f.Path
			refusals := sqlfile.ScanRefs(string(f.Content)).Refusals
			if i := slices.IndexFunc(refusals, func(r sqlfile.Refusal) bool { return r.What == p.Text }); i >= 0 {
				gp.Line = refusals[i].Line
			}
		}
		ge.Problems = append(ge.Problems, gp)
	}

	return nil, ge
}

// warnUnconfirmed logs the references the scan finds in the query of a view that the
// server's DESCRIBE of it does not read (a name the scan takes for a table): they stay
// in schema.lock, unconfirmed, so the rules that need the server's word skip them.
func (e *Engine) warnUnconfirmed(ctx context.Context, g *ddl.Graph) {
	for _, name := range g.Names() {
		o := g.Objects[name]
		if !o.Described {
			continue
		}
		for _, r := range o.Refs {
			if r.Kind == sqlfile.RefSelect && !o.Confirmed[r.To] {
				errcode.Warning(ctx, e.opts.logger, "reference_unconfirmed",
					"object graph: a reference the server does not confirm",
					"object", name, "reference", r.To, "line", r.Line,
					"advice", "the DESCRIBE of its query does not read it; schema.lock marks it unconfirmed")
			}
		}
	}
}

// opaqueOf returns the objects of g an entry of objects of their module declares opaque:
// the module of the script that defined an object last, else of its schema file. An
// object refresh refuses has no schema file yet when a migration created it.
func opaqueOf(p *Project, g *ddl.Graph, scripts []sqlfile.Script, trace *sqlfile.Trace) map[string]bool {
	owner := make(map[string]string)
	for _, m := range p.Modules {
		for name := range schemaObjects(m) {
			owner[name] = m.Name
		}
	}
	for name, o := range trace.Origins {
		if i := o.Definition.Script; i >= 0 && i < len(scripts) {
			owner[name] = scripts[i].Module
		}
	}
	out := make(map[string]bool)
	for name := range g.Objects {
		if m := p.Module(owner[name]); m != nil && m.IsOpaque(name) {
			out[name] = true
		}
	}

	return out
}

// schemaFilesOf returns the schema file of every object created by a schema file of the
// modules of p given.
func schemaFilesOf(p *Project, modules map[string]bool) map[string]*File {
	out := make(map[string]*File)
	for _, m := range p.Modules {
		if modules[m.Name] {
			maps.Copy(out, schemaObjects(m))
		}
	}

	return out
}

// markEmpty sets Empty of the refreshable views of g: the server does not keep EMPTY in
// their DDL, the statement that defined a view last tells, else its file.
func markEmpty(g *ddl.Graph, files map[string]*File, scripts []sqlfile.Script, trace *sqlfile.Trace) {
	for name, o := range g.Objects {
		if !o.IsRMV() {
			continue
		}
		if def := trace.Origins[name]; def != nil {
			o.Empty = sqlfile.ScanRefs(def.Definition.Source(scripts)).Empty
		} else if f := files[name]; f != nil {
			o.Empty = sqlfile.ScanRefs(string(f.Content)).Empty
		}
	}
}

// insertable reports whether the data-flow probe may insert into a table of the engine:
// it stores rows in this ClickHouse (or forwards them to such a table), so the probe
// reaches no external system and starts no stream.
func insertable(engine string) bool {
	switch engine {
	case "Log", "TinyLog", "StripeLog", "Memory", "Null", "Set", "Join", "Buffer", "Distributed", "KeeperMap",
		"EmbeddedRocksDB":
		return true
	default:
		return strings.HasSuffix(engine, "MergeTree")
	}
}

// edgePriority orders the kinds of references to one object; schema.lock keeps the
// first (docs/spec/MODULE_FORMAT.md, "schema.lock").
var edgePriority = []sqlfile.RefKind{
	ddl.RefFiresOn, sqlfile.RefTo, sqlfile.RefEngine, sqlfile.RefSource, sqlfile.RefDependsOn, sqlfile.RefDict,
	sqlfile.RefJoinGet, sqlfile.RefSelect,
}

// lockAfter returns the after map of schema.lock: every referenced object, of the
// database by name and of another database as db.name, with the kind of reference.
// What the server did not confirm is listed by o.Unconfirmed.
func lockAfter(o *ddl.Object) map[string]string {
	if o == nil || len(o.Refs)+len(o.External) == 0 {
		return nil
	}
	out := make(map[string]string)
	rank := func(k sqlfile.RefKind) int {
		for i, p := range edgePriority {
			if p == k {
				return i
			}
		}

		return len(edgePriority)
	}
	for _, e := range append(o.Refs, o.External...) {
		if old, ok := out[e.To]; !ok || rank(e.Kind) < rank(sqlfile.RefKind(old)) {
			out[e.To] = string(e.Kind)
		}
	}

	return out
}

// explain returns the objects of a bootstrapped module with their class, their place
// in the plan and why, and their references, in the order of the plan.
func (r *run) explain(plan *Plan, mp *ModulePlan) []*ObjectPlan {
	set := r.objects()
	m := r.p.Module(mp.Name)
	var out []*ObjectPlan
	add := func(f *FilePlan, position, reason string) {
		o := set.byName[f.Object]
		op := &ObjectPlan{
			Name: o.name, Class: string(o.class.Class), Why: o.class.Why, Position: position, Reason: reason,
		}
		if m.Lock != nil {
			if lo, ok := m.Lock.Objects[o.name]; ok {
				op.After = lo.After
				if lo.Class != "" && lo.Class != op.Class {
					op.Why += fmt.Sprintf(" (schema.lock records %s: run schema refresh)", lo.Class)
				}
			}
		}
		if o.skipped != "" {
			op.Position, op.Reason = "skipped", o.skipped
		}
		out = append(out, op)
	}
	for i, f := range mp.Schema {
		reason := "passive: before the triggers of the module"
		if f.Class == string(ddl.Trigger) {
			reason = "trigger: after the passive objects it references, before anything writes"
		}
		add(f, strconv.Itoa(i+1), reason)
	}
	if plan.Tail != nil {
		for i, f := range plan.Tail.Objects {
			if f.Module == mp.Name {
				add(f, "tail "+strconv.Itoa(i+1), tailReason(set, plan.Tail, f))
			}
		}
	}

	return out
}

// tailReason says why an object is in the tail: it is an initiator, or it references
// objects of the tail.
func tailReason(set *objectSet, tail *TailPlan, f *FilePlan) string {
	if f.Class == string(ddl.Initiator) {
		return "initiator: flows start after every module is built"
	}
	var refs []string
	for _, to := range set.byName[f.Object].after {
		if slices.ContainsFunc(tail.Objects, func(t *FilePlan) bool { return t.Object == to }) {
			refs = append(refs, to)
		}
	}

	return "references " + strings.Join(refs, ", ") + " of the tail"
}
