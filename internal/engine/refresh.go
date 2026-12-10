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

// RefreshSchemas prepares the migration result, then generates its schema from
// the catalog and the current model, not the history of executed statements.
// This research cutover deliberately refuses unsupported source topologies
// and migration-only bindings rather than falling back to lexical reconstruction.
func (e *Engine) RefreshSchemas(ctx context.Context, opts ...RunOption) ([]*Dump, error) {
	// Replicated databases use server-default Keeper arguments. Preserve
	// the existing native configuration contract when dump args are unset.
	if e.opts.topology.Replicated && e.opts.dump.ReplicatedArgs == "" {
		cfg := e.opts
		cfg.dump.ReplicatedArgs = ddl.OmitReplicatedArgs
		e = &Engine{db: e.db, fsys: e.fsys, opts: cfg}
	}
	if err := e.validateCatalogTopology(); err != nil {
		return nil, err
	}
	if e.opts.topology.IsCluster() && e.opts.topology.StateEngine != "" {
		return nil, fmt.Errorf("%w: default cluster state engine required", errCatalogRefresh)
	}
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
	if err := e.refreshPreflight(ctx); err != nil {
		return nil, err
	}
	owners := make(map[string]string)
	head, err := e.installScratch(ctx, BaseFS(ro.base), Modules(modules...), Owners(owners), oneByOne(), checkSource())
	if err != nil {
		return nil, err
	}
	values := head.modelValues(p, installed)
	prior, _, err := readPriorModel(p, head.opts.dump.DatabaseVar, values, head.opts.topology.OnCluster(), installed)
	if err != nil {
		return nil, err
	}
	g, err := ddl.ReadGraph(ctx, head.db)
	if err != nil {
		return nil, err
	}
	if err := checkRefreshModel(g, prior, base, installed); err != nil {
		return nil, err
	}
	if err := head.validateCatalogObjects(ctx, g, g.Tables(), prior, true); err != nil {
		return nil, err
	}
	// The shared reconciler validates selected objects' masked values
	// against explicitly declared model bindings. Do not reject supported
	// dictionary credentials here, before that validation can run.
	if err := head.proveGraph(ctx, p, g, installed); err != nil {
		return nil, err
	}
	facts, err := head.dumpFacts(ctx, p, g, owners)
	if err != nil {
		return nil, err
	}
	if err := checkRefreshViewArguments(facts); err != nil {
		return nil, err
	}
	proof, err := head.generateCatalog(ctx, p, facts, prior, values,
		refreshProofModules(p, modules, installedNames)...)
	if err != nil {
		return nil, err
	}
	head.opts.vars = refreshValues{generated: values, original: head.opts.vars}
	if err := head.proveCatalog(ctx, p, proof, facts, nil); err != nil {
		return nil, err
	}
	// Only the native adapter attaches migration boundaries, after proof.
	return nativeRefreshDumps(p, modules, proof), nil
}

// checkRefreshModel distinguishes removed plain objects from missing authored
// declarations. Index the base once and report the first problem deterministically.
func checkRefreshModel(g *ddl.Graph, prior map[string]independentDefinition, base *Project,
	installed map[string]bool,
) error {
	var previous map[string]*File
	if base != nil {
		previous = schemaFilesOf(base, installed)
	}
	for _, name := range slices.Sorted(maps.Keys(prior)) {
		if g.Objects[name] != nil {
			continue
		}
		if prior[name].authored() || previous[name] == nil {
			return fmt.Errorf("%w: %s: missing model object; remove or move its authored definition explicitly",
				errCatalogRefresh, name)
		}
	}

	return nil
}

func checkRefreshViewArguments(facts *dumpFacts) error {
	for _, name := range facts.graph.Names() {
		if facts.k.HidesViewArgs(facts.graph.Objects[name].Create) {
			return fmt.Errorf("%w: %s: masked view arguments not supported", errCatalogRefresh, name)
		}
	}

	return nil
}

// modelValues resolves the explicit bindings of the installed model.
func (e *Engine) modelValues(p *Project, installed map[string]bool) Vars {
	values := make(Vars)
	if e.opts.vars == nil {
		return values
	}
	for _, f := range schemaFilesOf(p, installed) {
		for _, ph := range envsub.Scan(string(f.Content)) {
			if value, ok := e.opts.vars.LookupVar(ph.Name); ok {
				values[ph.Name] = value
			}
		}
	}
	if name := e.opts.dump.DatabaseVar; name != "" {
		values[name], _ = e.opts.vars.LookupVar(name)
	}

	return values
}

// refreshProofModules includes migration-only dependencies in the same
// generation pass. A single allocator sees the complete generated scope.
// Existing dependency schemas are checked as written, not regenerated.
func refreshProofModules(p *Project, selected, installed []string) []string {
	modules := slices.Clone(selected)
	for _, name := range installed {
		if !slices.Contains(selected, name) && len(p.Module(name).SchemaFiles()) == 0 {
			modules = append(modules, name)
		}
	}

	return modules
}

// nativeRefreshDumps publishes only the selected modules and their native
// migration boundaries. Temporary proof dependencies are never published.
func nativeRefreshDumps(p *Project, selected []string, proof []*Dump) []*Dump {
	out := make([]*Dump, 0, len(selected))
	for _, d := range proof {
		if slices.Contains(selected, d.Module) {
			d.Lock.Migration = p.Module(d.Module).LastMigration()
			out = append(out, d)
		}
	}

	return out
}

// refreshPreflight checks the native source before any scratch DDL.
func (e *Engine) refreshPreflight(ctx context.Context) error {
	if err := e.checkHistorySettings(ctx); err != nil {
		return err
	}
	if !e.opts.topology.IsCluster() {
		return nil
	}
	hosts, err := e.independentClusterCatalog(ctx, nil, false)
	if err != nil {
		return fmt.Errorf("catalog refresh: source preflight: %w", err)
	}
	// Native installation creates replicated state tables even when
	// the model has none. Check the macro layout before writing them.
	if _, _, err := e.independentReplicationEnv(ctx, hosts); err != nil {
		return err
	}
	if e.opts.topology.Replicated {
		if _, err := e.independentDatabaseIdentity(ctx, hosts); err != nil {
			return err
		}
	}

	return nil
}

// refreshValues retains the caller's variable source for unchanged dependency
// schemas and overlays the catalog generator's values for the restore proof.
type refreshValues struct {
	generated Vars
	original  VarSource
}

func (v refreshValues) LookupVar(name string) (string, bool) {
	if value, ok := v.generated[name]; ok {
		return value, true
	}
	if v.original != nil {
		return v.original.LookupVar(name)
	}
	return "", false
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
	model := make(map[string]*File)
	for _, m := range head.Modules {
		for name, f := range schemaObjects(m) {
			declared[name] = m.Name
			model[name] = f
		}
	}
	rep := &UnmodeledError{}
	for _, name := range installed {
		if refreshed[name] {
			rep.Problems = append(rep.Problems, e.schemaPlaces(head, bp, name)...)
			for _, mig := range replayedBaseMigrations(bp, name) {
				rep.Problems = append(rep.Problems, e.unmodeled(mig, declared, refreshed, model)...)
			}
		}
		for _, mig := range newMigrations(head.Module(name), bp) {
			if !refreshed[name] {
				rep.Problems = append(rep.Problems, fmt.Sprintf("%s: a new migration of module %s, which is "+
					"installed but not refreshed: its change would be in no schema file; refresh it too (--module %s)",
					mig.Path, name, name))

				continue
			}
			rep.Problems = append(rep.Problems, e.unmodeled(mig, declared, refreshed, model)...)
		}
	}
	if len(rep.Problems) > 0 {
		return rep
	}

	return nil
}

// unmodeled lists the statements of the Up section of a migration that refresh cannot
// write into schema/ (checkModeled).
func (e *Engine) unmodeled(mig *project.Migration, declared map[string]string, refreshed map[string]bool,
	model map[string]*File,
) []string {
	var out []string
	raw := string(mig.Content)
	for _, st := range sqlfile.Statements(raw) {
		if st.Section != sqlfile.Up {
			continue
		}
		out = append(out, e.migrationBindingProblems(mig.Path, raw, st, model)...)
		if sqlfile.IsCreateFunction(st) {
			out = append(out, fmt.Sprintf("%s:%d: CREATE FUNCTION: a function is global, not an object of the "+
				"database: it stays on the test server and a fresh install of schema/ does not create it; until "+
				"functions are supported (v0.2) create it outside the migrations of modhouse", mig.Path, st.Line))
		}
		for _, n := range sqlfile.Changes(st) {
			local := n.Database == "" || n.Database == "${"+e.opts.dump.DatabaseVar+"}"
			if !local {
				// The catalog proof covers the project database only.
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

// migrationBindingProblems belongs to the native source adapter, not the
// catalog emitter. A catalog cannot recover an original migration expression.
func (e *Engine) migrationBindingProblems(file, raw string, st sqlfile.Statement, model map[string]*File) []string {
	var out []string
	// Use the original SQL span: Statement.Text can break placeholder syntax.
	start := st.Tokens[0].Off
	matched := matchingModelPlaces(raw, st, model, e.opts.dump.DatabaseVar)
	for _, ph := range envsub.ScanAt(raw[start:st.Tokens[len(st.Tokens)-1].End]) {
		if e.isVar(ph.Placeholder) && !slices.ContainsFunc(matched, func(p sqlfile.Place) bool {
			return ph.Valid && start+ph.Off >= p.Off && start+ph.Off+len(ph.Text()) <= p.End
		}) {
			out = append(out, fmt.Sprintf("%s:%d: migration variable ${%s} is not supported by catalog refresh; "+
				"declare model bindings explicitly", file, st.Line, ph.Name))
		}
	}
	for _, setting := range sqlfile.TableSettings(st) {
		if setting.Name == "allow_suspicious_low_cardinality_types" || setting.Name == "max_threads" {
			out = append(out, fmt.Sprintf("%s:%d: CREATE-only setting %s requires explicit model metadata",
				file, st.Line, setting.Name))
		}
	}

	return out
}

// matchingModelPlaces verifies explicit intent in the current model, never
// extracts a binding from migration history or compares concrete values.
// Only a direct CREATE or ALTER of a single local object can match.
func matchingModelPlaces(raw string, st sqlfile.Statement, model map[string]*File, dbVar string) []sqlfile.Place {
	if st.Keyword(0) != "CREATE" && st.Keyword(0) != "ALTER" {
		return nil
	}
	names := sqlfile.Changes(st)
	if len(names) != 1 || (names[0].Database != "" && names[0].Database != "${"+dbVar+"}") {
		return nil
	}
	f := model[names[0].Name]
	if f == nil {
		return nil
	}
	src := string(f.Content)
	defs := sqlfile.Statements(src)
	if len(defs) != 1 {
		return nil
	}
	cr, ok := sqlfile.ParseCreate(defs[0])
	if !ok || cr.Name != names[0].Name || cr.Database != "" {
		return nil
	}
	authored := sqlfile.DefinitionPlaces(defs[0])
	var matched []sqlfile.Place
	for _, p := range sqlfile.Places(st) {
		if p.Address == "on_cluster" {
			continue
		}
		if prior, ok := authored[p.Address]; ok && raw[p.Off:p.End] == src[prior.Off:prior.End] {
			matched = append(matched, p)
		}
	}

	return matched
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

// hiddenLiteral reports whether a string literal of ddl holds [HIDDEN].
func hiddenLiteral(ddl string) bool {
	return slices.ContainsFunc(sqlfile.LexCode(ddl), func(t sqlfile.Token) bool {
		return t.IsQuoted() && strings.Contains(t.Text, "[HIDDEN]")
	})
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

// isVar reports whether a placeholder is a variable of the sources (not the database).
func (e *Engine) isVar(ph envsub.Placeholder) bool { return ph.Name != e.opts.dump.DatabaseVar }
