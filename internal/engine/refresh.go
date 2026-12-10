package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/graph"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// RefreshSchemas regenerates schema/ and schema.lock of several modules with one
// scratch install (docs/spec/CLI.md, "schema refresh"): InstallScratch of the modules
// (Modules, with their dependencies) from BaseFS with the real values of the variables,
// with server-observed ownership (Owners) and history from executed serial plans.
// Prove the object graph against the server (GraphError), then dump each module
// in the order given. An untouched object whose canonical DDL and visible lock
// bindings agree keeps its file and entry verbatim; other files come from history,
// with its placeholders (sqlfile.History; *ProvenanceError when that cannot be). Every
// written module, changed or not, is proven by an install into a second scratch
// database (WithScratch) compared with the first object by object, as check consistency
// compares (*ProofError; docs/DESIGN.md, "Schema refresh"). The reverse order
// proof uses the executed lock-based install plan. Without
// Modules: every module with schema files. The caller creates and drops the scratch
// database.
func (e *Engine) RefreshSchemas(ctx context.Context, opts ...RunOption) ([]*Dump, error) {
	ro := newRunOptions(opts)
	p, err := e.Load()
	if err != nil {
		return nil, err
	}
	modules, err := refreshModules(p, ro.modules)
	if err != nil {
		return nil, err
	}
	installed := graph.Modules(p).Closure(modules...)
	installedNames := slices.Sorted(maps.Keys(installed))
	base, err := e.refreshBase(ro.base)
	if err != nil {
		return nil, err
	}
	if err := checkBase(p, base, installedNames); err != nil {
		return nil, err
	}
	if err := e.checkModeled(p, base, modules, installedNames); err != nil {
		return nil, err
	}
	if err := e.checkHistorySettings(ctx); err != nil {
		return nil, err
	}
	owners := make(map[string]string)
	var scripts []sqlfile.Script
	head, err := e.installScratch(ctx, &scripts, BaseFS(ro.base), Modules(modules...), Owners(owners))
	if err != nil {
		return nil, err
	}
	trace := sqlfile.History(scripts, head.isVar)
	proven, err := head.proveGraph(ctx, p, scripts, trace, installed)
	if err != nil {
		return nil, err
	}
	pv := &provenance{
		e: head, scripts: scripts, origins: trace,
	}
	facts, err := head.dumpFacts(ctx, p, proven, owners)
	if err != nil {
		return nil, err
	}
	if err := pv.checkUntouchedEdits(ctx, p, installedNames, facts); err != nil {
		return nil, err
	}
	if len(pv.problems) > 0 {
		return nil, &ProvenanceError{Problems: pv.problems}
	}
	out := make([]*Dump, 0, len(modules))
	for _, name := range modules {
		d, err := head.dump(ctx, p, facts, name, runOptions{}, head.historyEmitter(ctx, pv, p.Module(name), facts))
		if err != nil {
			return nil, err
		}
		out = append(out, d)
		// The version that wrote the entries: kept when every entry is kept.
		if m := p.Module(d.Module); m.Lock != nil &&
			!slices.ContainsFunc(d.Files, func(f DumpFile) bool { return !f.Verbatim }) {
			d.Lock.ServerVersion = m.Lock.ServerVersion
		}
	}
	if len(pv.problems) > 0 {
		return nil, &ProvenanceError{Problems: pv.problems}
	}
	plan, err := head.proveWritten(ctx, p, out, facts)
	if err != nil {
		return nil, err
	}
	if err := head.proveOrder(ctx, plan, out); err != nil {
		return nil, err
	}

	return out, nil
}

// checkHistorySettings refuses settings that can turn successful DDL into a
// no-op not expressed by its SQL. Inspect the effective settings, including
// connection defaults and the per-query overrides used by the runner.
func (e *Engine) checkHistorySettings(ctx context.Context) error {
	if e.db == nil {
		return ErrNoDatabase
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(e.opts.ddlSettings))
	names, err := chsql.Set(ctx, e.db, `SELECT name FROM system.settings
WHERE name IN ('create_if_not_exists', 'ignore_drop_queries_probability')
AND coalesce(toFloat64OrNull(value), 1) != 0`)
	if err != nil {
		return fmt.Errorf("read schema refresh DDL settings: %w", err)
	}
	if len(names) == 0 {
		return nil
	}
	rep := &UnmodeledError{}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		rep.Problems = append(rep.Problems, name+" must be 0 for schema refresh: "+
			"it can change the outcome of DDL without changing its source")
	}
	return rep
}

// refreshModules returns the modules to refresh: those selected, else every module with
// schema files (ErrNoSchema when there is none).
func refreshModules(p *Project, selected []string) ([]string, error) {
	if len(selected) > 0 {
		return selected, nil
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

// refreshBase loads the optional base once for both pre-install checks.
func (e *Engine) refreshBase(base fs.FS) (*Project, error) {
	if base == nil {
		return nil, nil //nolint:nilnil // nil represents the absence of a base, not an error
	}
	p, err := (&Engine{fsys: base, opts: e.opts}).Load()
	if errors.Is(err, ErrNoModules) {
		return nil, nil //nolint:nilnil // empty base has the same semantics
	}
	if err != nil {
		return nil, fmt.Errorf("base: %w", err)
	}
	return p, nil
}

// checkBase refuses a base whose schema is not a base for the migrations of HEAD, for
// the modules with their dependencies: a module whose schema.lock at the base records
// an older migration than its newest one at the base (a deferred base refresh
// is not supported), and a migration at the base that HEAD does not have (its change would
// be written into schema/ of HEAD without it). A lock of the base that cannot be read
// is not checked.
func checkBase(head, bp *Project, installed []string) error {
	if bp == nil {
		return nil
	}
	rep := &BaseRefError{}
	for _, name := range installed {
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
func (e *Engine) checkModeled(head, bp *Project, modules, installed []string) error {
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
	for _, name := range installed {
		if refreshed[name] {
			rep.Problems = append(rep.Problems, e.schemaPlaces(head, bp, name)...)
			for _, mig := range replayedBaseMigrations(bp, name) {
				rep.Problems = append(rep.Problems, e.unmodeled(mig, declared, refreshed)...)
			}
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

// schemaPlaces validates both executed and authored schema files. Do not
// report the same unchanged file twice.
func (e *Engine) schemaPlaces(head, bp *Project, name string) []string {
	files := head.Module(name).Schema
	out := e.misplaced(files)
	if bp != nil {
		for _, f := range installedSchema(head, bp, name) {
			if !slices.ContainsFunc(files, func(h *File) bool {
				return h.Path == f.Path && bytes.Equal(h.Content, f.Content)
			}) {
				out = append(out, e.misplaced([]*File{f})...)
			}
		}
	}
	return out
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

// replayedBaseMigrations returns the migrations that a migration-only base
// executes during bootstrap, rather than records as already applied.
func replayedBaseMigrations(bp *Project, name string) []*project.Migration {
	if bp != nil {
		if bm := bp.Module(name); bm != nil && len(bm.Schema) == 0 {
			return bm.Migrations
		}
	}
	return nil
}

// newMigrations returns the migrations of m that a scratch install on top of the base
// bp runs: those the base does not have; without a base, those a fresh
// bootstrap executes rather than records.
func newMigrations(m *Module, bp *Project) []*project.Migration {
	if bp == nil {
		return slices.DeleteFunc(slices.Clone(m.Migrations), func(mig *Migration) bool {
			return bootstrapStep(m, mig) == StepRecord
		})
	}
	applied := make(map[int64]bool)
	if bm := bp.Module(m.Name); bm != nil {
		for _, mig := range bm.Migrations {
			applied[mig.Version] = true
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

// checkUntouchedEdits checks untouched source files, including dependency modules.
// When canonical DDL masks a value, the scratch comparison cannot establish that
// a changed file has the same semantics. Compare the original statements instead.
func (pv *provenance) checkUntouchedEdits(ctx context.Context, p *Project, modules []string, facts *dumpFacts) error {
	for _, module := range modules {
		files := schemaObjects(p.Module(module))
		for _, name := range slices.Sorted(maps.Keys(files)) {
			if !pv.fromSchemaFile(name) || facts.graph.Objects[name] == nil {
				continue
			}
			if err := pv.checkUntouchedEdit(ctx, module, name, string(files[name].Content), facts); err != nil {
				return err
			}
		}
	}
	return nil
}

func (pv *provenance) checkUntouchedEdit(ctx context.Context, module, name, source string, facts *dumpFacts) error {
	base := pv.scripts[pv.origins[name].Definition.Script].Raw
	if base == source {
		return nil
	}
	if !maps.EqualFunc(pv.bindings(base), pv.bindings(source), sqlfile.SameStatements) {
		pv.report(module, name, nil, "schema file changed its placeholder bindings without a migration: "+
			"write the change in a migration or revert the file")
		return nil
	}
	if sqlfile.SameStatements(base, source) {
		return nil
	}
	live, err := facts.canonicalDDL(ctx, name)
	if err != nil {
		return err
	}
	if hiddenLiteral(live) {
		pv.report(module, name, nil, "schema file with values hidden by canonical DDL "+
			"changed without a migration: "+
			"write the change in a migration or revert the file")
	}
	return nil
}

// touched reports whether a migration of the history touched the object: it is not as a
// schema file of the base created it (provenance.fromSchemaFile). Such an object is
// written from its history, whatever its DDL is: equal DDL does not tell that nothing
// changed (equal values hide ${M} written where ${N} was, a hidden password, a copy). An
// object without an origin is not.
func (pv *provenance) touched(name string) bool {
	return pv.origins[name] != nil && !pv.fromSchemaFile(name)
}

// bindings returns only environment-dependent places of a single definition.
func (pv *provenance) bindings(src string) map[string]string {
	if !strings.Contains(src, "${") {
		return nil
	}
	var out map[string]string
	if sts := sqlfile.Statements(src); len(sts) > 0 {
		for _, p := range sqlfile.DefinitionPlaces(sts[0]) {
			text := src[p.Off:p.End]
			if slices.ContainsFunc(envsub.Scan(text), pv.e.isVar) {
				if out == nil {
					out = make(map[string]string)
				}
				out[p.Address] = text
			}
		}
	}
	return out
}

// lockBindingsMatch checks the lexical contract, not equality of expanded
// values. Bind preserves fully masked places, exactly as for a newly written lock.
func (pv *provenance) lockBindingsMatch(name, live, old string) bool {
	o := pv.origins[name]
	if o == nil {
		return true
	}
	expected, err := bindLock(o, ddl.LockDDL(live))
	return err == nil && maps.EqualFunc(pv.bindings(expected), pv.bindings(old), sqlfile.SameStatements)
}

// checkOutputBindings validates the emitted object against its history, even
// when there was no HEAD schema file. Values in a single environment cannot
// distinguish a lost variable from a literal or another variable.
func (pv *provenance) checkOutputBindings(module, name, content, entry, live string) {
	o := pv.origins[name]
	if o == nil {
		return
	}
	actual := pv.bindings(content)
	delete(actual, "on_cluster") // deployment topology, not an object binding
	if !maps.EqualFunc(o.Placeholders(), actual, sqlfile.SameStatements) {
		pv.report(module, name, nil, "generated schema file bindings do not match the executed history")
	}
	if !pv.lockBindingsMatch(name, live, entry) {
		pv.report(module, name, nil, "generated schema.lock bindings do not match the executed history")
	}
}

// ran reports whether the history ran the schema file sf as it is: a file of the base
// that the scratch install created its object with, not edited since.
func (pv *provenance) ran(sf *File) bool {
	return slices.ContainsFunc(pv.scripts, func(sc sqlfile.Script) bool {
		return sc.Schema && sc.Path == sf.Path && sc.Raw == string(sf.Content)
	})
}

// checkFileBindings protects the bindings of a HEAD file not executed as-is
// against loss in the generated output. Untouched BASE/HEAD binding identity
// was already checked by checkUntouchedEdits, including dependencies.
func (pv *provenance) checkFileBindings(module, name string, sf *File, content string) {
	if sf == nil {
		return
	}
	source := string(sf.Content)
	if source == content || !strings.Contains(source, "${") || pv.ran(sf) {
		return
	}
	required := pv.bindings(source)
	if len(required) == 0 {
		return
	}
	written := pv.bindings(content)
	for _, address := range slices.Sorted(maps.Keys(required)) {
		text := required[address]
		if actual, ok := written[address]; ok && sqlfile.SameStatements(text, actual) {
			continue
		}
		pv.report(module, name, pv.writer(name, address),
			"schema/ holds "+text+" at "+address+", which the file refresh writes does not hold "+
				"(the migrations, replayed from a base without schema.lock, write otherwise, or the object copies "+
				"another): refresh from the commit whose schema/ holds it (--base-ref), or write the object with a "+
				"full CREATE with the placeholder in a migration (if you changed it, remove the file of the object)")
	}
}

// unchanged returns the schema.lock entry of an object when no migration of the history
// touched it (provenance.touched) and its canonical DDL, its placeholders expanded with
// the values of this run and formatted by this server, equals live: the object did not
// change and keeps its file (sf) verbatim. Equal DDL alone does not tell: equal values
// hide ${M} written where ${N} was, the server hides a password and the arguments of
// the calls of parameterised views.
func (e *Engine) unchanged(ctx context.Context, k *ddl.Canonicalizer, pv *provenance, m *Module, sf *File,
	name, live string,
) (project.LockObject, bool) {
	if sf == nil || m.Lock == nil || pv.touched(name) {
		return project.LockObject{}, false
	}
	old, ok := m.Lock.Objects[name]
	if !ok {
		return project.LockObject{}, false
	}
	// Values in one environment cannot distinguish stale lock bindings from
	// current ones. Derive the expected bindings, including canonical masking.
	if !pv.lockBindingsMatch(name, live, old.DDL) {
		return project.LockObject{}, false
	}
	// An entry this run cannot compare (a variable it does not define, a text this
	// server does not format) counts as changed: the object is then taken from the
	// history, which proves its own result.
	want, err := e.lockDDL(ctx, k, old.DDL) // its error hides the values of the variables
	if err != nil {
		e.opts.logger.DebugContext(ctx, "schema.lock entry not compared", "object", name, "error", err)

		return project.LockObject{}, false
	}
	same, err := k.Same(ctx, want, live)
	if err != nil {
		e.opts.logger.DebugContext(ctx, "schema.lock entry not compared", "object", name, "error",
			e.redact.Wrap(err))

		return project.LockObject{}, false
	}

	return old, same
}

// historyEmitter adapts native history metadata to the catalog generator.
func (e *Engine) historyEmitter(ctx context.Context, pv *provenance, m *Module, facts *dumpFacts) objectEmitter {
	files := schemaObjects(m)
	return func(t ddl.Table, canonical string, file *DumpFile, lock *project.LockObject) error {
		return e.historyObject(ctx, pv, m, facts, files, t, canonical, file, lock)
	}
}

// historyObject is the native refresh adapter. The catalog traversal supplies
// the object and canonical DDL; history is used only here to select the authored
// definition and preserve its metadata and diagnostics.
func (e *Engine) historyObject(ctx context.Context, pv *provenance, m *Module, facts *dumpFacts,
	files map[string]*File, t ddl.Table, canonical string, file *DumpFile, lock *project.LockObject,
) error {
	sf := files[t.Name]
	if sf == nil {
		if old := pv.renamedFrom(files, t.Name); old != nil {
			file.Path = path.Join(path.Dir(m.SchemaPath(old)), file.Path)
		}
	}
	if old, ok := e.unchanged(ctx, facts.k, pv, m, sf, t.Name, canonical); ok {
		file.Content, file.Verbatim, lock.DDL = sf.Content, true, old.DDL
		keepConfirmed(lock, old)
	} else {
		cluster := e.dumpCluster(m, t.Name, file.Kind, t.Engine)
		content, entry, err := e.historyFile(ctx, pv, facts, m.Name, t.Name, facts.graph.Objects[t.Name].Create, canonical, cluster)
		if err != nil || content == "" {
			return err
		}
		file.Content, lock.DDL = []byte(content), entry
	}
	pv.checkFileBindings(m.Name, t.Name, sf, string(file.Content))
	if !file.Verbatim {
		pv.checkOutputBindings(m.Name, t.Name, string(file.Content), lock.DDL, canonical)
	}

	return nil
}

// historyFile restores a changed object from history and server DDL. A refusal
// records its cause and returns empty content without an error; operational errors
// are returned immediately. A successful file always contains non-empty SQL.
func (e *Engine) historyFile(ctx context.Context, pv *provenance, facts *dumpFacts,
	module, name, raw, canonical, cluster string,
) (string, string, error) {
	o := pv.origins[name]
	entry := ddl.LockDDL(canonical)
	var bound map[string]string
	if o != nil && (o.FirstPlaceholder != nil || !o.Full) && !pv.checkIncomplete(module, name, o) {
		return "", "", nil
	}
	if o != nil {
		bound = o.Placeholders()
		if !pv.checkHistoryTTL(module, name, o) {
			return "", "", nil
		}
		if o.Verbatim() {
			entry = pv.bindHistoryLock(module, name, entry, o)
			if entry == "" {
				return "", "", nil
			}
			if sc := pv.scripts[o.Definition.Script]; sc.Schema && !o.Renamed {
				return sc.Raw, entry, nil
			}
			def := o.Definition.Source(pv.scripts)
			return ddl.OnCluster(sqlfile.NameEdit(def, name), name, cluster) + ";\n", entry, nil
		}
	}

	dumped, err := e.serverFile(ctx, facts, name, raw, cluster, defined(o))
	if err != nil {
		return "", "", err
	}
	file := DumpFile{Content: []byte(pv.kept(o, dumped))}
	lock := project.LockObject{DDL: entry}
	lockBindings := bound
	if o != nil {
		lockBindings = historyLockBindings(o, entry)
	}
	if bindErr, lockSide := materializeBindings(&file, &lock, bound, lockBindings); bindErr != nil {
		// Preserve native refresh's existing diagnostic precedence on
		// the error path, without repeating successful lock materialization.
		if !lockSide {
			if _, lockErr := ddl.Bind(entry, lockBindings, true); lockErr != nil {
				bindErr, lockSide = lockErr, true
			}
		}
		if lockSide {
			pv.reportHistoryLock(module, name, o, bindErr)
		} else {
			pv.report(module, name, pv.writer(name, bindErr.Address),
				bindErr.Error()+" in the DDL refresh dumps: write the object with a full CREATE in a migration")
		}
		return "", "", nil
	}
	content, entry := string(file.Content), lock.DDL
	switch {
	case facts.k.HidesViewArgs(raw):
		pv.hiddenViewArg(module, name)
		return "", "", nil
	case hiddenLiteral(content):
		pv.report(module, name, nil, "the server hides a value (a password, a key) "+
			"that no statement of the history writes as a placeholder at its place, and the file would hold "+
			"'[HIDDEN]': write the object with a full CREATE in a migration, the value as a placeholder")
		return "", "", nil
	}
	return content, entry, nil
}

// checkHistoryTTL rejects a history binding whose column was renamed.
func (pv *provenance) checkHistoryTTL(module, name string, o *sqlfile.Origin) bool {
	if o.StaleTTL != nil && o.Places["ttl"].Text != "" {
		pv.report(module, name, o.StaleTTL,
			"RENAME COLUMN of a column the TTL with a placeholder names: the server rewrites the TTL, "+
				"refresh cannot; write ALTER TABLE … MODIFY TTL with the new name after it, in the same migration")
		return false
	}
	return true
}

// bindHistoryLock restores the visible bindings of a verbatim definition.
// An empty entry means the history cannot be safely reconstructed.
func (pv *provenance) bindHistoryLock(module, name, entry string, o *sqlfile.Origin) string {
	lock, err := bindLock(o, entry)
	if err != nil {
		pv.reportHistoryLock(module, name, o, err)
		return ""
	}
	return lock
}

func (pv *provenance) reportHistoryLock(module, name string, o *sqlfile.Origin, err *ddl.BindError) {
	pv.report(module, name, pv.writer(name, err.Address),
		err.Error()+" ("+o.Places[err.Address].Text+"): write the object with a full CREATE in a migration")
}

// bindLock restores visible bindings for both generation and retention. Only
// experimentally confirmed CREATE-only settings absent from the server DDL
// may be omitted; they remain mandatory in the schema file.
func bindLock(o *sqlfile.Origin, entry string) (string, *ddl.BindError) {
	return ddl.Bind(entry, historyLockBindings(o, entry), true)
}

func historyLockBindings(o *sqlfile.Origin, entry string) map[string]string {
	bound := o.Placeholders()
	if o.Full && strings.HasSuffix(sqlfile.EngineOf(o.Definition.Statement), "MergeTree") {
		if sts := sqlfile.Statements(entry); len(sts) > 0 {
			places := sqlfile.DefinitionPlaces(sts[0])
			for _, address := range []string{"setting.allow_suspicious_low_cardinality_types", "setting.max_threads"} {
				if _, shown := places[address]; !shown && bound[address] != "" &&
					o.Places[address].At.Keyword(0) == "CREATE" {
					delete(bound, address)
				}
			}
		}
	}
	return bound
}

// checkIncomplete accepts an incomplete definition only if its history contains
// no evidence of an unresolved placeholder.
func (pv *provenance) checkIncomplete(module, name string, o *sqlfile.Origin) bool {
	switch {
	case o.FirstPlaceholder != nil:
		pv.report(module, name, o.FirstPlaceholder, "an unresolved placeholder in the definition or its source: "+
			"refresh cannot restore it by address; write the object with a full CREATE using supported places")
	case len(o.Placeholders()) != 0 && !supportedCopyBindings(o):
		pv.report(module, name, nil, "the object copies a parameterized definition outside the supported CREATE AS "+
			"settings and TTL: write it with a full CREATE")
	default:
		return true
	}
	return false
}

// supportedCopyBindings limits reconstruction to storage places whose inheritance
// CREATE TABLE AS has been measured across the server matrix.
func supportedCopyBindings(o *sqlfile.Origin) bool {
	if o.Create.Kind != sqlfile.Table {
		return false
	}
	for address := range o.Placeholders() {
		if address != "ttl" && !strings.HasPrefix(address, "setting.") {
			return false
		}
	}
	return true
}

// hiddenViewArg refuses server-dumped DDL with a hidden view argument, even
// when the object has no recorded origin.
func (pv *provenance) hiddenViewArg(module, name string) {
	var at *sqlfile.Located
	if o := pv.origins[name]; o != nil {
		at = o.LastAlter
	}
	pv.report(module, name, at,
		"the server hides an argument of a parameterised view (26.11+) and the object is dumped from it: "+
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
	empty := o.Create.Kind == sqlfile.MaterializedView && sqlfile.ScanRefs(o.Definition.Source(pv.scripts)).Empty

	return restoreCreationFacts(dumped, empty, o.CreationSettings)
}

// restoreCreationFacts applies only facts supplied by the caller that the
// server may omit from its catalog.
func restoreCreationFacts(content string, empty bool, settings []sqlfile.Setting) string {
	if empty {
		content = sqlfile.WithEmpty(content)
	}
	if len(settings) == 0 {
		return content
	}

	return restoreCreationSettings(content, settings)
}

// restoreCreationSettings retains explicitly known creation-only settings
// absent from the catalog. The caller decides which facts are authoritative.
func restoreCreationSettings(dumped string, settings []sqlfile.Setting) string {
	shown := make(map[string]bool)
	if sts := sqlfile.Statements(dumped); len(sts) > 0 {
		for _, s := range sqlfile.TableSettings(sts[0]) {
			shown[s.Name] = true
		}
	}
	var add []sqlfile.Setting
	for _, s := range settings {
		if !shown[s.Name] {
			add = append(add, s)
		}
	}

	return sqlfile.WithSettings(dumped, add)
}

// renamedFrom returns the schema file of the name a renamed object had at its
// definition; nil without a history, a rename or such a file.
func (pv *provenance) renamedFrom(files map[string]*File, name string) *File {
	if pv == nil {
		return nil
	}
	o := pv.origins[name]
	if o == nil || !o.Renamed || o.Create.Name == "" || o.Create.Name == name {
		return nil
	}

	return files[o.Create.Name]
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
