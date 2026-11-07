package modhouse

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// GraphProblem is a reason why the object graph of a scratch install cannot be the
// order of a fresh install (docs/DESIGN.md, "Order"): a reference schema refresh cannot
// resolve, an edge the server sees and the scan does not, a failed probe, a cycle.
type GraphProblem struct {
	Object string `json:"object"`
	// File and Line locate a refused reference in the schema file of the object
	// (relative to the modules directory; Line 0: the object as a whole).
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
	Text   string `json:"text"`
	Advice string `json:"advice,omitempty"`
}

func (p GraphProblem) String() string {
	s := ddl.Problem{Object: p.Object, Text: p.Text, Advice: p.Advice}.String()
	switch {
	case p.File != "" && p.Line > 0:
		return fmt.Sprintf("%s:%d: %s", p.File, p.Line, s)
	case p.File != "":
		return p.File + ": " + s
	default:
		return s
	}
}

// GraphError is returned by RefreshSchemas when the object graph has problems.
type GraphError struct {
	Problems []GraphProblem
}

func (e *GraphError) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = "  " + p.String()
	}

	return "the object graph cannot order a fresh install:\n" + strings.Join(parts, "\n")
}

func (*GraphError) finding() {}

// proveGraph reads the object graph of the scratch database and proves it against the
// server (docs/DESIGN.md, "Order"): the server's own dependency columns, the tables a
// DESCRIBE of every view logs, the views an insert into every local table fires, the
// load of every dictionary with a local source, the first refresh of every refreshable
// view; plus the cycles order cannot fix. Warnings are logged.
func (e *Engine) proveGraph(ctx context.Context) error {
	g, err := ddl.ReadGraph(ctx, e.db)
	if err != nil {
		return err
	}
	files, err := e.schemaFiles()
	if err != nil {
		return err
	}
	// The server does not keep EMPTY in the DDL of a refreshable view: the file tells.
	for name, f := range files {
		if o := g.Objects[name]; o != nil && o.IsRMV() {
			o.Empty = sqlfile.ScanRefs(string(f.Content)).Empty
		}
	}
	cc := e.opts.classConfig()
	problems := g.Check(cc.Opaque)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if g.Objects[name] == nil {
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
		e.opts.logger.WarnContext(ctx, "object graph", "object", w.Object, "warning", w.Text, "advice", w.Advice)
	}

	conn, err := e.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("probe connection: %w", err)
	}
	defer conn.Close()
	probes := &ddl.Probes{DB: conn, Graph: g, Opaque: cc.Opaque, Insertable: insertable, Logger: e.opts.logger}
	for _, step := range []struct {
		name string
		run  func(context.Context) ([]ddl.Problem, error)
	}{
		{"describe", probes.Reads},
		{"data flow", probes.Flow},
		{"dictionaries", func(ctx context.Context) ([]ddl.Problem, error) { return probes.Dictionaries(ctx), nil }},
		{"refreshes", func(ctx context.Context) ([]ddl.Problem, error) { return probes.Refreshes(ctx), nil }},
	} {
		start := time.Now()
		ps, err := step.run(ctx)
		if err != nil {
			return fmt.Errorf("graph probe %s: %w", step.name, err)
		}
		e.opts.logger.InfoContext(ctx, "graph probe", "probe", step.name, "problems", len(ps),
			"duration", time.Since(start).Round(time.Millisecond))
		problems = append(problems, ps...)
	}
	if len(problems) == 0 {
		return nil
	}
	ge := &GraphError{}
	for _, p := range problems {
		gp := GraphProblem{Object: p.Object, Text: p.Text, Advice: p.Advice}
		if f, ok := files[p.Object]; ok {
			gp.File = f.Path
			for _, r := range sqlfile.ScanRefs(string(f.Content)).Refusals {
				if r.What == p.Text {
					gp.Line = r.Line

					break
				}
			}
		}
		ge.Problems = append(ge.Problems, gp)
	}

	return ge
}

// schemaFiles returns the schema file of every object created by a schema file.
func (e *Engine) schemaFiles() (map[string]*File, error) {
	p, err := e.Load()
	if err != nil {
		return nil, err
	}
	out := make(map[string]*File)
	for _, m := range p.Modules {
		for _, f := range m.Schema {
			for _, st := range sqlfile.Statements(string(f.Content)) {
				if c, ok := sqlfile.ParseCreateOf(st, f.Stem()); ok {
					out[c.Name] = f
				}
			}
		}
	}

	return out, nil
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
