package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/graph"
	"github.com/gchernikov/modhouse/internal/project"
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
// with its placeholders (sqlfile.History; *ProvenanceError when that cannot be). Every
// written module, changed or not, is proven by an install into a second scratch
// database (WithScratch) compared with the first object by object, as check consistency
// compares (*ProofError; docs/DESIGN.md, "Schema refresh"): a file kept verbatim that
// was edited without a migration fails it. Without
// Modules: every module with schema files. The caller creates and drops the scratch
// database.
func (e *Engine) RefreshSchemas(ctx context.Context, opts ...RunOption) ([]*Dump, error) {
	ro := newRunOptions(opts)
	modules, err := e.refreshModules(ro.modules)
	if err != nil {
		return nil, err
	}
	if err := e.checkBase(ro.base, modules); err != nil {
		return nil, err
	}
	if err := e.checkModeled(ro.base, modules); err != nil {
		return nil, err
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
	p, err := head.Load()
	if err != nil {
		return nil, err
	}
	trace := sqlfile.History(scripts)
	proven, err := head.proveGraph(ctx, scripts, trace, graph.Modules(p).Closure(modules...))
	if err != nil {
		return nil, err
	}
	pv := &provenance{e: head, scripts: scripts, origins: trace.Origins, placed: map[string][]string{}}
	facts, err := head.dumpFacts(ctx)
	if err != nil {
		return nil, err
	}
	facts.graph.Confirm(proven)
	dumpOpts := runOptions{owners: owners}
	out := make([]*Dump, 0, len(modules))
	for _, name := range modules {
		d, err := head.dump(ctx, p, facts, name, dumpOpts, pv)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
		// The version that wrote the entries: kept when every entry is kept.
		if m := p.Module(d.Module); len(d.changed) == 0 && m.Lock != nil {
			d.Lock.ServerVersion = m.Lock.ServerVersion
		}
	}
	if len(pv.problems) > 0 {
		return nil, &ProvenanceError{Problems: pv.problems}
	}
	if err := head.proveWritten(ctx, p, out); err != nil {
		return nil, err
	}
	if err := head.proveOrder(ctx, out); err != nil {
		return nil, err
	}

	return out, nil
}

// refreshModules returns the modules to refresh: those selected, else every module with
// schema files (ErrNoSchema when there is none).
func (e *Engine) refreshModules(selected []string) ([]string, error) {
	if len(selected) > 0 {
		return selected, nil
	}
	p, err := e.Load()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range p.Modules {
		if len(m.SchemaFiles()) > 0 {
			out = append(out, m.Name)
		}
	}
	if len(out) == 0 {
		return nil, ErrNoSchema
	}

	return out, nil
}

// checkBase refuses a base whose schema is not a base for the migrations of HEAD, for
// the modules with their dependencies: a module whose schema.lock at the base records
// an older migration than its newest one at the base (the schema leaves it out, so it
// would not run), and a migration at the base that HEAD does not have (its change would
// be written into schema/ of HEAD without it). A lock of the base that cannot be read
// is not checked.
func (e *Engine) checkBase(base fs.FS, modules []string) error {
	if base == nil {
		return nil
	}
	head, err := e.Load()
	if err != nil {
		return err
	}
	bp, err := (&Engine{fsys: base, opts: e.opts}).Load()
	if errors.Is(err, ErrNoModules) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("base: %w", err)
	}
	rep := &BaseRefError{}
	closure := graph.Modules(head).Closure(modules...)
	for _, name := range slices.Sorted(maps.Keys(closure)) {
		bm, hm := bp.Module(name), head.Module(name)
		if bm == nil || hm == nil {
			continue
		}
		if l := bm.Lock; l != nil && bm.LockErr == nil && l.Migration < bm.LastMigration() {
			rep.Problems = append(rep.Problems, fmt.Sprintf("module %s: schema.lock at the base ref includes "+
				"migrations up to %d, not %d: its schema leaves that migration out; pick an earlier base ref",
				name, l.Migration, bm.LastMigration()))
		}
		have := make(map[int64]bool, len(hm.Migrations))
		for _, mig := range hm.Migrations {
			have[mig.Version] = true
		}
		for _, mig := range bm.Migrations {
			if !have[mig.Version] {
				rep.Problems = append(rep.Problems, fmt.Sprintf("module %s: migration %s is at the base ref but "+
					"not in HEAD: rebase the branch onto the base ref first", name, path.Base(mig.Path)))
			}
		}
	}
	if len(rep.Problems) > 0 {
		return rep
	}

	return nil
}

// checkModeled refuses what refresh cannot write into schema/ (UnmodeledError), in the
// new migrations of the modules it installs (not at the base; without a base, those of
// the modules without schema files, which a fresh install runs): CREATE FUNCTION, a new
// migration of a module that is installed and not refreshed, and a statement that
// changes an object declared by the schema files of a module not refreshed.
func (e *Engine) checkModeled(base fs.FS, modules []string) error {
	head, err := e.Load()
	if err != nil {
		return err
	}
	var bp *Project
	if base != nil {
		if bp, err = (&Engine{fsys: base, opts: e.opts}).Load(); errors.Is(err, ErrNoModules) {
			bp = nil
		} else if err != nil {
			return fmt.Errorf("base: %w", err)
		}
	}
	refreshed := make(map[string]bool, len(modules))
	for _, m := range modules {
		refreshed[m] = true
	}
	declared := make(map[string]string)
	for _, m := range head.Modules {
		for name := range schemaObjects(m) {
			declared[name] = m.Name
		}
	}
	rep := &UnmodeledError{}
	for _, name := range slices.Sorted(maps.Keys(graph.Modules(head).Closure(modules...))) {
		for _, mig := range newMigrations(head.Module(name), bp) {
			if !refreshed[name] {
				rep.Problems = append(rep.Problems, fmt.Sprintf("%s: a new migration of module %s, which is "+
					"installed but not refreshed: its change would be in no schema file; refresh it too (--module %s)",
					mig.Path, name, name))

				continue
			}
			rep.Problems = append(rep.Problems, e.unmodeled(mig, declared, refreshed)...)
		}
	}
	if len(rep.Problems) > 0 {
		return rep
	}

	return nil
}

// unmodeled lists the statements of the Up section of a migration that refresh cannot
// write into schema/ (checkModeled).
func (e *Engine) unmodeled(mig *project.Migration, declared map[string]string, refreshed map[string]bool) []string {
	var out []string
	for _, st := range sqlfile.Statements(string(mig.Content)) {
		if st.Section != sqlfile.Up {
			continue
		}
		if sqlfile.IsCreateFunction(st) {
			out = append(out, fmt.Sprintf("%s:%d: CREATE FUNCTION: a function is global, not an object of the "+
				"database: it stays on the test server and a fresh install of schema/ does not create it; until "+
				"functions are supported (v0.2) create it outside the migrations of modhouse", mig.Path, st.Line))
		}
		for _, n := range sqlfile.Changes(st) {
			local := n.Database == "" || n.Database == "${"+e.opts.dump.DatabaseVar+"}"
			if owner := declared[n.Name]; local && owner != "" && !refreshed[owner] {
				out = append(out, fmt.Sprintf("%s:%d: %s changes %s of module %s, which is not refreshed: refresh "+
					"it too (--module %s)", mig.Path, st.Line, st.Keyword(0), n.Name, owner, owner))
			}
		}
	}

	return out
}

// newMigrations returns the migrations of m that a scratch install on top of the base
// bp runs: those the base does not have; without a base, all of them when m has no
// schema files (a fresh install bootstraps the others from schema/).
func newMigrations(m *Module, bp *Project) []*project.Migration {
	applied := make(map[int64]bool)
	if bp == nil && len(m.Schema) > 0 {
		return nil
	}
	if bp != nil {
		if bm := bp.Module(m.Name); bm != nil {
			for _, mig := range bm.Migrations {
				applied[mig.Version] = true
			}
		}
	}
	var out []*project.Migration
	for _, mig := range m.Migrations {
		if !applied[mig.Version] {
			out = append(out, mig)
		}
	}

	return out
}

// schemaObjects returns the objects the schema files of m create, with their file.
func schemaObjects(m *Module) map[string]*File {
	out := make(map[string]*File)
	for _, f := range m.Schema {
		for _, st := range sqlfile.Statements(string(f.Content)) {
			if c, ok := sqlfile.ParseCreateOf(st, f.Stem()); ok {
				out[c.Name] = f
			}
		}
	}

	return out
}

// provenance is what schema refresh knows of the objects of its scratch install: the
// scripts the install ran and the origin of every object (sqlfile.History).
type provenance struct {
	e        *Engine // with the values of the install
	scripts  []sqlfile.Script
	origins  map[string]*sqlfile.Origin
	problems []ProvenanceProblem
	// placed are the statements whose placeholders an object dumped from the server gets
	// back (sqlfile.Origin.Placed), by object.
	placed map[string][]string
}

// fromSchemaFile reports whether the object is as a schema file created it: no
// migration created it again, altered, renamed or exchanged it.
func (pv *provenance) fromSchemaFile(name string) bool {
	o := pv.origins[name]

	return o != nil && o.Full && !o.Renamed && len(o.Changes) == 0 && pv.scripts[o.Definition.Script].Schema
}

// hiddenViewArg records an object dumped from the server whose DDL shows an argument of
// a parameterised view hidden (26.11+): its file would pass '[HIDDEN]' to the view, which
// a String parameter takes as a value, so no proof fails on it. The problem is at the
// statement that changed its definition last, without a place when no statement of the
// history defined it.
func (pv *provenance) hiddenViewArg(module, name string) {
	p := ProvenanceProblem{
		Module: module, Object: name,
		Reason: "the server hides an argument of a parameterised view (26.11+) and the object is dumped from it: " +
			"define it with a full CREATE in a migration, not an ALTER of its query",
	}
	if o := pv.origins[name]; o != nil {
		l := o.Definition
		if n := len(o.Altered); n > 0 {
			l = o.Altered[n-1]
		}
		p.Path, p.Line = pv.scripts[l.Script].Path, l.Line
	}
	pv.problems = append(pv.problems, p)
}

// fromHistory returns the file and the schema.lock entry of a changed object from its
// history (docs/DESIGN.md, "Schema refresh"); entry is its canonical DDL (LockDDL):
//
//   - a full CREATE changed by nothing but its name: the schema file that ran it
//     verbatim, or the statement (a migration, a renamed object) with the final name,
//     IF NOT EXISTS where idempotent_ddl needs it and ON CLUSTER where cluster is set;
//     the placeholders of the statement are written into the entry by position
//     (ddl.Template);
//   - otherwise (ALTERed after its definition, CREATE … AS, no definition seen): ""
//     (dumped from the server) when no statement of its history has a placeholder, a
//     problem when one has.
func (pv *provenance) fromHistory(ctx context.Context, k *ddl.Canonicalizer, module, name, entry, cluster string,
) (string, string, error) {
	o := pv.origins[name]
	if o == nil {
		return "", entry, nil
	}
	h, err := pv.entry(ctx, k, o, entry)
	if err != nil {
		return "", "", fmt.Errorf("%s: %w", name, err)
	}
	if h.problem != "" {
		pv.problems = append(pv.problems, ProvenanceProblem{
			Module: module, Object: name, Path: pv.scripts[h.at.Script].Path, Line: h.at.Line, Reason: h.problem,
		})
	}
	if !o.Verbatim() {
		if h.problem == "" && h.placed != nil {
			pv.placed[name] = h.placed
		}

		return "", h.entry, nil
	}
	if sc := pv.scripts[o.Definition.Script]; sc.Schema && !o.Renamed {
		return sc.Raw, h.entry, nil
	}

	return ddl.OnCluster(sqlfile.NameEdit(o.Definition.Source(pv.scripts), name), name, cluster) + ";\n", h.entry, nil
}

// samePlaceholders reports whether the placeholders of the lock entry was of an object
// whose values give its canonical DDL live are those its history gives (entry): the
// same values tell nothing of where the placeholders are. Both are put into live by the
// server by position (ddl.Template), was as the statement it once was, so the same
// placeholders compare equal whatever server formatted was. An entry the history cannot
// give counts as changed: fromHistory then reports why.
//
// Only an object a full CREATE defines, changed by nothing but its name (Origin.Verbatim),
// is compared: its statement is its whole definition. The placeholders of an ALTERed
// object, or of one a short ATTACH defines, are those of statements that may not change
// what they name (ADD COLUMN IF NOT EXISTS of a column there, a view detached and
// attached again): the canonical DDL decides. A full CREATE of a migration with a
// placeholder the entry cannot hold (a hidden password, a number outside a literal) that
// the file of the object (file) does not have counts as changed: its file is that
// statement, which holds it.
func (pv *provenance) samePlaceholders(ctx context.Context, k *ddl.Canonicalizer, name, was, file, live string,
) bool {
	o := pv.origins[name]
	if o == nil || !o.Verbatim() {
		return true
	}
	entry := ddl.LockDDL(live)
	h, err := pv.entry(ctx, k, o, entry)
	if err != nil || h.problem != "" {
		return false
	}
	if def := o.Definition.Source(pv.scripts); !pv.scripts[o.Definition.Script].Schema &&
		!holds(file, unheld(h.entry, def, pv.e.isVar)) {
		return false
	}
	before, err := ddl.Template(ctx, k, entry, was, pv.e.lookup(), pv.e.isVar)

	return err == nil && before == h.entry
}

// unheld counts the placeholders of stmt that isVar accepts and entry does not hold, by
// name: those stmt has more times than entry.
func unheld(entry, stmt string, isVar func(envsub.Placeholder) bool) map[string]int {
	count := make(map[string]int)
	for _, p := range envsub.Scan(stmt) {
		if isVar(p) {
			count[p.Name]++
		}
	}
	for _, p := range envsub.Scan(entry) {
		count[p.Name]--
	}

	return count
}

// holds reports whether text has every placeholder of count as many times.
func holds(text string, count map[string]int) bool {
	has := make(map[string]int)
	for _, p := range envsub.Scan(text) {
		has[p.Name]++
	}
	for name, n := range count {
		if n > has[name] {
			return false
		}
	}

	return true
}

// historyEntry is the schema.lock entry the history of an object gives (provenance.entry).
type historyEntry struct {
	entry string
	// placed are the statements whose placeholders the entry got when the definition is
	// not the object alone (sqlfile.Origin.Placed), for the file dumped from the server
	// (placeFile); nil otherwise.
	placed []string
	// problem is why the history cannot give the entry, at the statement at; entry is then
	// the canonical DDL given.
	problem string
	at      sqlfile.Located
}

// entry returns the lock entry of the object of origin o from its history: entry, its
// canonical DDL with the values (LockDDL), with the placeholders of the statement that
// defined it (a full CREATE changed by nothing but its name) or of the definition and
// ALTERs that change it (sqlfile.Origin.Placed), by position (ddl.TemplateAll).
func (pv *provenance) entry(ctx context.Context, k *ddl.Canonicalizer, o *sqlfile.Origin, entry string,
) (historyEntry, error) {
	if o.Verbatim() {
		t, err := ddl.Template(ctx, k, entry, o.Definition.Source(pv.scripts), pv.e.lookup(), pv.e.isVar)
		if te := (*ddl.TemplateError)(nil); errors.As(err, &te) {
			return historyEntry{entry: entry, problem: err.Error(), at: o.Definition}, nil
		}

		return historyEntry{entry: t}, err //nolint:wrapcheck // the caller names the object
	}
	stmts, l, why := o.Placed(pv.scripts, pv.e.isVar)
	switch {
	case why != "":
		return historyEntry{entry: entry, at: l, problem: "a placeholder schema refresh cannot put back: " + why +
			"; redefine the object with a full CREATE in a migration"}, nil
	case stmts == nil:
		return historyEntry{entry: entry}, nil
	}
	t, err := ddl.TemplateAll(ctx, k, entry, stmts, pv.e.lookup(), pv.e.isVar)
	if te := (*ddl.TemplateError)(nil); errors.As(err, &te) {
		l, _ := o.Templated(pv.scripts, pv.e.isVar)

		return historyEntry{entry: entry, at: l, problem: err.Error()}, nil
	}

	return historyEntry{entry: t, placed: stmts}, err //nolint:wrapcheck // the caller names the object
}

// serverFile is the file of an object refresh dumps from the server (raw, its DDL there,
// transformed by o): the Keeper arguments as its definition wrote them, what the server
// does not keep (kept) and the placeholders of its history put back (placeFile).
func (pv *provenance) serverFile(ctx context.Context, k *ddl.Canonicalizer, module, name, raw string,
	o ddl.TransformOptions,
) (string, error) {
	o.Defined = pv.defined(name)

	return pv.placeFile(ctx, k, module, name, pv.kept(name, ddl.Transform(raw, o)))
}

// placeFile puts the placeholders of the history of an object back into its file dumped
// from the server, as into its lock entry (fromHistory); a problem when it cannot.
func (pv *provenance) placeFile(ctx context.Context, k *ddl.Canonicalizer, module, name, dumped string,
) (string, error) {
	stmts := pv.placed[name]
	if stmts == nil {
		return dumped, nil
	}
	out, err := ddl.TemplateAll(ctx, k, dumped, stmts, pv.e.lookup(), pv.e.isVar)
	if te := (*ddl.TemplateError)(nil); errors.As(err, &te) {
		o := pv.origins[name]
		l, _ := o.Templated(pv.scripts, pv.e.isVar)
		pv.problems = append(pv.problems, ProvenanceProblem{
			Module: module, Object: name, Path: pv.scripts[l.Script].Path, Line: l.Line, Reason: err.Error(),
		})

		return dumped, nil
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}

	return out, nil
}

// kept returns the DDL dumped from the server for an object with what its definition
// says and the server does not keep (docs/DESIGN.md, "Schema refresh"): EMPTY of a
// materialized view, and the settings in the SETTINGS of a CREATE TABLE that the dump
// does not show: the server shows the settings of the table, not those of the query,
// such as allow_suspicious_low_cardinality_types, without which the table cannot be
// created again.
func (pv *provenance) kept(name, dumped string) string {
	o := pv.origins[name]
	if o == nil {
		return dumped
	}
	def := o.Definition.Statement
	if o.Create.Kind == sqlfile.MaterializedView && sqlfile.ScanRefs(o.Definition.Source(pv.scripts)).Empty {
		dumped = sqlfile.WithEmpty(dumped)
	}
	shown := make(map[string]bool)
	if sts := sqlfile.Statements(dumped); len(sts) > 0 {
		for _, s := range sqlfile.TableSettings(sts[0]) {
			shown[s.Name] = true
		}
	}
	var add []sqlfile.Setting
	for _, s := range sqlfile.TableSettings(def) {
		if !shown[s.Name] {
			add = append(add, s)
		}
	}

	return sqlfile.WithSettings(dumped, add)
}

// renamedFrom returns the schema file of m of the name a renamed object had at its
// definition; nil without a history, a rename or such a file.
func (pv *provenance) renamedFrom(m *Module, name string) *File {
	if pv == nil {
		return nil
	}
	o := pv.origins[name]
	if o == nil || !o.Renamed || o.Create.Name == "" || o.Create.Name == name {
		return nil
	}

	return schemaFile(m, o.Create.Name)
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
