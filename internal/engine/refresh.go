package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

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
	trace := sqlfile.History(scripts, head.isVar)
	proven, err := head.proveGraph(ctx, scripts, trace, graph.Modules(p).Closure(modules...))
	if err != nil {
		return nil, err
	}
	pv := &provenance{
		e: head, scripts: scripts, origins: trace.Origins,
	}
	facts, err := head.dumpFacts(ctx, proven)
	if err != nil {
		return nil, err
	}
	if err := facts.captureHistory(ctx, head); err != nil {
		return nil, err
	}
	dumpOpts := runOptions{owners: owners}
	out := make([]*Dump, 0, len(modules))
	for _, name := range modules {
		d, err := head.dump(ctx, p, facts, name, dumpOpts, pv)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
		// The version that wrote the entries: kept when every entry is kept.
		if m := p.Module(d.Module); m.Lock != nil && !slices.ContainsFunc(d.Files, func(f DumpFile) bool { return !f.Verbatim }) {
			d.Lock.ServerVersion = m.Lock.ServerVersion
		}
	}
	if len(pv.problems) > 0 {
		return nil, &ProvenanceError{Problems: pv.problems}
	}
	if err := head.proveWritten(ctx, p, out, facts); err != nil {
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

// checkModeled refuses what refresh cannot write into schema/ (UnmodeledError): a
// placeholder of the refreshed modules where refresh cannot write it back, in the schema
// files and the new migrations the install runs; and in the new migrations of the
// modules it installs (not at the base; without a base, those of the modules without
// schema files, which a fresh install runs), CREATE FUNCTION, a new migration of a
// module that is installed and not refreshed, and a statement that changes an object
// declared by the schema files of a module not refreshed.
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
		if refreshed[name] {
			rep.Problems = append(rep.Problems, e.misplaced(installedSchema(head, bp, name))...)
		}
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
		out = append(out, e.misplacedIn(mig.Path, st)...)
		if sqlfile.IsCreateFunction(st) {
			out = append(out, fmt.Sprintf("%s:%d: CREATE FUNCTION: a function is global, not an object of the "+
				"database: it stays on the test server and a fresh install of schema/ does not create it; until "+
				"functions are supported (v0.2) create it outside the migrations of modhouse", mig.Path, st.Line))
		}
		for _, n := range sqlfile.Changes(st) {
			local := n.Database == "" || n.Database == "${"+e.opts.dump.DatabaseVar+"}"
			if !local {
				// The history follows the names of the project's database: it would take
				// the change for one of an object of that name.
				out = append(out, fmt.Sprintf("%s:%d: %s changes %s.%s, of another database: schema refresh "+
					"follows the objects of the project's database only; change it outside the migrations of "+
					"modhouse", mig.Path, st.Line, st.Keyword(0), n.Database, n.Name))

				continue
			}
			if owner := declared[n.Name]; owner != "" && !refreshed[owner] {
				out = append(out, fmt.Sprintf("%s:%d: %s changes %s of module %s, which is not refreshed: refresh "+
					"it too (--module %s)", mig.Path, st.Line, st.Keyword(0), n.Name, owner, owner))
			}
		}
	}

	return out
}

// installedSchema returns the schema files of module name that the scratch install runs:
// those of the base bp, of HEAD without a base.
func installedSchema(head, bp *Project, name string) []*File {
	if bp == nil {
		return head.Module(name).Schema
	}
	if bm := bp.Module(name); bm != nil {
		return bm.Schema
	}

	return nil
}

// misplaced lists the placeholders of schema files that stand where refresh cannot write
// them back (sqlfile.Misplaced; rule placeholder_place finds them before).
func (e *Engine) misplaced(files []*File) []string {
	var out []string
	for _, f := range files {
		for _, st := range sqlfile.Statements(string(f.Content)) {
			out = append(out, e.misplacedIn(f.Path, st)...)
		}
	}

	return out
}

// misplacedIn lists the placeholders of a statement of the file at path that stand where
// refresh cannot write them back.
func (e *Engine) misplacedIn(path string, st sqlfile.Statement) []string {
	ps := sqlfile.Misplaced(st, e.isVar)
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, fmt.Sprintf("%s:%d: ${%s} stands where schema refresh cannot write it back: %s", path,
			p.Line, p.Name, sqlfile.MisplacedHelp))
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
}

// report records a refusal, preferring the responsible statement to the definition.
func (pv *provenance) report(module, name string, at *sqlfile.Located, reason string) {
	p := ProvenanceProblem{Module: module, Object: name, Reason: reason}
	if at == nil {
		if o := pv.origins[name]; o != nil {
			at = &o.Definition
		}
	}
	if at != nil {
		p.Path, p.Line = pv.scripts[at.Script].Path, at.Line
	}
	pv.problems = append(pv.problems, p)
}

// writer locates the last statement that wrote a parameterized place.
func (pv *provenance) writer(name, address string) *sqlfile.Located {
	if o := pv.origins[name]; o != nil {
		if w, ok := o.Places[address]; ok {
			return &w.At
		}
	}
	return nil
}

// fromSchemaFile reports whether the object is as a schema file created it: no
// migration created it again, altered, renamed or exchanged it.
func (pv *provenance) fromSchemaFile(name string) bool {
	o := pv.origins[name]

	return o != nil && o.Full && !o.Touched && pv.scripts[o.Definition.Script].Schema
}

// touched reports whether a migration of the history touched the object: it is not as a
// schema file of the base created it (provenance.fromSchemaFile). Such an object is
// written from its history, whatever its DDL is: equal DDL does not tell that nothing
// changed (equal values hide ${M} written where ${N} was, a hidden password, a copy). An
// object without an origin is not.
func (pv *provenance) touched(name string) bool {
	return pv.origins[name] != nil && !pv.fromSchemaFile(name)
}

// ran reports whether the history ran the schema file sf as it is: a file of the base
// that the scratch install created its object with, not edited since.
func (pv *provenance) ran(sf *File) bool {
	return slices.ContainsFunc(pv.scripts, func(sc sqlfile.Script) bool {
		return sc.Schema && sc.Path == sf.Path && sc.Raw == string(sf.Content)
	})
}

// lost records the places where the file sf of an object in schema/ holds a placeholder
// that the file refresh writes (content) does not hold there, when the history did not
// run sf as it is: the base has no schema.lock of the module (the migrations replay a
// history from before schema/), or sf was edited after the base. Whatever path wrote the
// file (a statement, the server, a copy), the placeholder of the author is not lost
// silently. A file the history ran is accounted for by it: a statement after it wrote
// the place.
func (pv *provenance) lost(module, name string, sf *File, content string) {
	if sf == nil {
		return
	}
	source := string(sf.Content)
	// An identical file cannot lose a binding. A file without placeholder syntax
	// cannot have one. Neither needs a scan of the install history or SQL.
	if source == content || !strings.Contains(source, "${") || pv.ran(sf) {
		return
	}
	sts := sqlfile.Statements(source)
	if len(sts) == 0 {
		return
	}
	var written map[string]string
	for _, p := range sqlfile.Places(sts[0]) {
		text := source[p.Off:p.End]
		if !slices.ContainsFunc(envsub.Scan(text), pv.e.isVar) {
			continue
		}
		// Read the output only if the original has a binding to check.
		if written == nil {
			written = make(map[string]string)
			if cs := sqlfile.Statements(content); len(cs) > 0 {
				for _, place := range sqlfile.Places(cs[0]) {
					written[place.Address] = content[place.Off:place.End]
				}
			}
		}
		if written[p.Address] == text {
			continue
		}
		pv.report(module, name, pv.writer(name, p.Address),
			"schema/ holds "+text+" at "+p.Address+", which the file refresh writes does not hold "+
				"(the migrations, replayed from a base without schema.lock, write otherwise, or the object copies "+
				"another): refresh from the commit whose schema/ holds it (--base-ref), or write the object with a "+
				"full CREATE with the placeholder in a migration (if you changed it, remove the file of the object)")
	}
}

// historyFile restores one changed object and its lock entry from history and server DDL.
// The caller checks the retained bindings of the resulting file before publication.
func (e *Engine) historyFile(pv *provenance, facts *dumpFacts, module, name, raw, canonical, cluster string) (string, string, error) {
	k := facts.k
	o := pv.origins[name]
	entry := ddl.LockDDL(canonical)
	var bound map[string]string
	switch {
	case o == nil:
	case !o.Full:
		pv.checkIncomplete(module, name, o)
	default:
		bound = o.Placeholders(pv.e.isVar)
		if o.StaleTTL != nil && bound["ttl"] != "" {
			pv.report(module, name, o.StaleTTL,
				"RENAME COLUMN of a column the TTL with a placeholder names: the server rewrites the TTL, "+
					"refresh cannot; write ALTER TABLE … MODIFY TTL with the new name after it, in the same migration")
			bound = nil
		} else {
			lock, err := ddl.Bind(entry, bound, true)
			var be *ddl.BindError
			switch {
			case errors.As(err, &be):
				pv.report(module, name, pv.writer(name, be.Address),
					err.Error()+" ("+bound[be.Address]+"): write the object with a full CREATE in a migration")
				bound = nil
			case err != nil:
				return "", "", fmt.Errorf("%s: %w", name, err)
			default:
				entry = lock
				if o.Verbatim() {
					if sc := pv.scripts[o.Definition.Script]; sc.Schema && !o.Renamed {
						return sc.Raw, entry, nil
					}
					def := o.Definition.Source(pv.scripts)
					return ddl.OnCluster(sqlfile.NameEdit(def, name), name, cluster) + ";\n", entry, nil
				}
			}
		}
	}

	opts := e.transformOptions(name, k.DB, k.Objects, cluster)
	opts.DefaultReplicaPath, opts.DefaultReplicaName = facts.defaults.Path, facts.defaults.Name
	opts.Defined = defined(o)
	dumped := pv.kept(o, ddl.Transform(raw, opts))
	content, err := ddl.Bind(dumped, bound, false)
	if err != nil {
		var be *ddl.BindError
		var at *sqlfile.Located
		if errors.As(err, &be) {
			at = pv.writer(name, be.Address)
		}
		pv.report(module, name, at, err.Error()+" in the DDL refresh dumps: write the object with a full CREATE in a migration")
		content = dumped
	}
	switch {
	case k.HidesViewArgs(raw):
		pv.hiddenViewArg(module, name)
	case hiddenLiteral(content):
		pv.report(module, name, nil, "the server hides a value (a password, a key) "+
			"that no statement of the history writes as a placeholder at its place, and the file would hold "+
			"'[HIDDEN]': write the object with a full CREATE in a migration, the value as a placeholder")
	}
	return content, entry, nil
}

// checkIncomplete refuses an object whose definition cannot be recovered from history.
func (pv *provenance) checkIncomplete(module, name string, o *sqlfile.Origin) {
	switch {
	case o.FirstPlaceholder != nil:
		pv.report(module, name, o.FirstPlaceholder, "a placeholder in an object defined by "+o.Definition.Keyword(0)+" without a full definition: "+
			"refresh takes it from the server, which shows the values; write the object with a full CREATE")
	case len(o.CopiedPlaceholders) > 0:
		pv.report(module, name, nil, "the object copies (… AS other, also through another copy) an object with "+
			"placeholders, which refresh cannot write into the file of the copy: write it with a full CREATE")
	case o.CopiesUnknown:
		pv.report(module, name, nil, "the object copies (… AS other) an object the history does not define, whose "+
			"placeholders refresh cannot know: write it with a full CREATE")
	}
}

// hiddenViewArg refuses server-dumped DDL with a hidden view argument, even
// when the object has no recorded origin.
func (pv *provenance) hiddenViewArg(module, name string) {
	var at *sqlfile.Located
	if o := pv.origins[name]; o != nil {
		at = o.LastAlter
	}
	pv.report(module, name, at, "the server hides an argument of a parameterised view (26.11+) and the object is dumped from it: "+
		"define it with a full CREATE in a migration, not an ALTER of its query")
}

// hiddenLiteral reports whether a string literal of ddl holds [HIDDEN].
func hiddenLiteral(ddl string) bool {
	return slices.ContainsFunc(sqlfile.LexCode(ddl), func(t sqlfile.Token) bool {
		return t.IsQuoted() && strings.Contains(t.Text, "[HIDDEN]")
	})
}

// kept returns the DDL dumped from the server for an object with what its definition
// says and the server does not keep (docs/DESIGN.md, "Schema refresh"): EMPTY of a
// materialized view, and the settings in the SETTINGS of a CREATE TABLE that the dump
// does not show: the server shows the settings of the table, not those of the query,
// such as allow_suspicious_low_cardinality_types, without which the table cannot be
// created again; not a setting a RESET SETTING of the history removed.
func (pv *provenance) kept(o *sqlfile.Origin, dumped string) string {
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
		if !shown[s.Name] && !o.Reset[s.Name] {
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
func defined(o *sqlfile.Origin) *string {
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
