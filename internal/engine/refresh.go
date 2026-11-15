package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// RefreshSchemas regenerates schema/ and schema.lock of several modules with one
// scratch install (docs/spec/CLI.md, "schema refresh"): InstallScratch of the modules
// (Modules, with their dependencies) from BaseFS with the real values of the variables,
// recording
// which module created each object (Owners) and every script it ran, the proof of the
// object graph against the server (GraphError), then the dump of each module in the
// order given. An object whose canonical DDL equals its schema.lock entry keeps its file
// and entry verbatim; the file of another one is the statement that defined it last,
// with its placeholders (sqlfile.History; *ProvenanceError when that cannot be), and the
// written files are proven by an install into a second scratch database (WithScratch)
// compared with the first (*ProofError; docs/DESIGN.md, "Schema refresh"). Without
// Modules: every module with schema files. The caller creates and drops the scratch
// database.
func (e *Engine) RefreshSchemas(ctx context.Context, opts ...RunOption) ([]*Dump, error) {
	ro := newRunOptions(opts)
	modules := ro.modules
	if len(modules) == 0 {
		p, err := e.Load()
		if err != nil {
			return nil, err
		}
		for _, m := range p.Modules {
			if len(m.SchemaFiles()) > 0 {
				modules = append(modules, m.Name)
			}
		}
		if len(modules) == 0 {
			return nil, ErrNoSchema
		}
	}
	owners := make(map[string]string)
	var scripts []sqlfile.Script
	if err := e.InstallScratch(ctx, BaseFS(ro.base), Modules(modules...), Owners(owners),
		recordHistory(&scripts), oneByOne()); err != nil {
		return nil, err
	}
	head, err := e.ForScratch(ctx)
	if err != nil {
		return nil, err
	}
	proven, err := head.proveGraph(ctx)
	if err != nil {
		return nil, err
	}
	pv := &provenance{e: head, scripts: scripts, origins: sqlfile.History(scripts)}
	p, err := head.Load()
	if err != nil {
		return nil, err
	}
	facts, err := head.dumpFacts(ctx)
	if err != nil {
		return nil, err
	}
	facts.graph.Confirm(proven)
	dumpOpts := runOptions{owners: owners}
	out := make([]*Dump, 0, len(modules))
	changed := false
	for _, name := range modules {
		d, err := head.dump(ctx, p, facts, name, dumpOpts, pv)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
		changed = changed || len(d.changed) > 0
		// The version that wrote the entries: kept when every entry is kept.
		if m := p.Module(d.Module); len(d.changed) == 0 && m.Lock != nil {
			d.Lock.ServerVersion = m.Lock.ServerVersion
		}
	}
	if len(pv.problems) > 0 {
		return nil, &ProvenanceError{Problems: pv.problems}
	}
	if changed {
		if err := head.proveWritten(ctx, p, out); err != nil {
			return nil, err
		}
	}
	if err := head.proveOrder(ctx, out); err != nil {
		return nil, err
	}

	return out, nil
}

// provenance is what schema refresh knows of the objects of its scratch install: the
// scripts the install ran and the origin of every object (sqlfile.History).
type provenance struct {
	e        *Engine // with the values of the install
	scripts  []sqlfile.Script
	origins  map[string]*sqlfile.Origin
	problems []ProvenanceProblem
}

// fromHistory returns the file and the schema.lock entry of a changed object from its
// history (docs/DESIGN.md, "Schema refresh"); entry is its canonical DDL (LockDDL):
//
//   - a full CREATE changed by nothing but its name: the schema file that ran it
//     verbatim, or the statement (a migration, a renamed object) with the final name,
//     IF NOT EXISTS where idempotent_ddl needs it and ON CLUSTER where cluster is set;
//     the placeholders of the statement are written into the entry by position
//     (ddl.Template); ran reports the schema file the install ran, byte for byte;
//   - otherwise (ALTERed after its definition, CREATE … AS, no definition seen): ""
//     (dumped from the server) when no statement of its history has a placeholder, a
//     problem when one has.
func (pv *provenance) fromHistory(ctx context.Context, k *ddl.Canonicalizer, module, name, entry, cluster string,
) (string, string, bool, error) {
	o := pv.origins[name]
	problem := func(l sqlfile.Located, reason string) {
		pv.problems = append(pv.problems, ProvenanceProblem{
			Module: module, Object: name, Path: pv.scripts[l.Script].Path, Line: l.Line, Reason: reason,
		})
	}
	switch {
	case o == nil:
		return "", entry, false, nil
	case o.Verbatim():
		def := o.Definition.Source(pv.scripts)
		t, err := ddl.Template(ctx, k, entry, def, pv.e.lookup(), pv.e.isVar)
		if te := (*ddl.TemplateError)(nil); errors.As(err, &te) {
			problem(o.Definition, err.Error())
		} else if err != nil {
			return "", "", false, fmt.Errorf("%s: %w", name, err)
		}
		if sc := pv.scripts[o.Definition.Script]; sc.Schema && !o.Renamed {
			return sc.Raw, t, true, nil
		}

		return ddl.OnCluster(sqlfile.NameEdit(def, name), name, cluster) + ";\n", t, false, nil
	}
	if l, ok := o.Templated(pv.scripts, pv.e.isVar); ok {
		why := "it is defined by CREATE … AS"
		if len(o.Altered) > 0 {
			a := o.Altered[0]
			why = fmt.Sprintf("it is changed by ALTER (%s:%d) after its definition", pv.scripts[a.Script].Path, a.Line)
		}
		problem(l, "a placeholder in the history of the object and "+why+
			": redefine the object with a full CREATE in a migration")
	}

	return "", entry, false, nil
}

// defined returns the Keeper arguments of the replicated engine as the definition of
// the object wrote them, "" when it left them out (sqlfile.ReplicatedArgs); nil without
// a definition or such an engine.
func (pv *provenance) defined(name string) *string {
	o := pv.origins[name]
	if o == nil {
		return nil
	}
	args, ok := sqlfile.ReplicatedArgs(o.Definition.Statement)
	if !ok {
		return nil
	}

	return &args
}

// isVar reports whether a placeholder is a variable of the sources (not the database).
func (e *Engine) isVar(ph envsub.Placeholder) bool { return ph.Name != e.opts.dump.DatabaseVar }
