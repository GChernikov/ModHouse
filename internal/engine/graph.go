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

// proveGraph validates the prepared catalog. CREATE-only metadata is supplied
// by the model before this call; no executed migration trace is needed.
func (e *Engine) proveGraph(ctx context.Context, p *Project, g *ddl.Graph, installed map[string]bool) error {
	files := schemaFilesOf(p, installed)
	cc := e.classesWith(p, g)
	problems := g.Check(cc.Opaque)
	cycles, warnings := g.Cycles(cc)
	problems = append(problems, cycles...)
	for _, w := range warnings {
		errcode.Warning(ctx, e.opts.logger, "graph_workaround",
			"object graph", "object", w.Object, "warning", w.Text, "advice", w.Advice)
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
			return fmt.Errorf("graph probe %s: %w", step.name, err)
		}
		e.opts.logger.InfoContext(ctx, "graph probe", "probe", step.name, "problems", len(ps),
			"duration", time.Since(start).Round(time.Millisecond))
		problems = append(problems, ps...)
	}
	e.warnUnconfirmed(ctx, g)
	if len(problems) == 0 {
		return nil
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

	return ge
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
