package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

const (
	engineDistributed      = "Distributed"
	engineMaterializedView = "MaterializedView"
	engineDictionary       = "Dictionary"
	resourceCluster        = "cluster"
	sourcePassword         = "source.password"
)

// Stable error families preserve the diagnostic text while allowing callers
// to distinguish catalog generation, configuration and proof failures.
var (
	errIndependentSchema           = errcode.New("refresh_refused", "independent schema")
	errCatalogSchema               = errcode.New("refresh_refused", "catalog schema")
	errCatalogProof                = errcode.New("inconsistent", "catalog proof")
	errReplicationProof            = errcode.New("inconsistent", "independent replication")
	errDatabaseProof               = errcode.New("inconsistent", "independent replicated database")
	errClusterProof                = errcode.New("inconsistent", "independent cluster")
	errCatalogRefresh              = errcode.New("refresh_refused", "catalog refresh")
	errSingleCreate                = errcode.New("refresh_refused", "expected one CREATE definition")
	errUnsupportedDefinition       = errcode.New("refresh_refused", "unsupported definition")
	errUnsupportedClusterClause    = errcode.New("refresh_refused", "unsupported ON CLUSTER clause")
	errMalformedPlaceholder        = errcode.New("refresh_refused", "malformed placeholder")
	errMaskedDefinition            = errcode.New("refresh_refused", "masked definition is outside this slice")
	errSingleReplicatedCreate      = errcode.New("refresh_refused", "expected one replicated definition")
	errReplicatedTopology          = errcode.New("refresh_refused",
		"expected unqualified replicated CREATE matching database topology")
	errReplicatedEngine            = errcode.New("refresh_refused",
		"expected replicated MergeTree family definition")
	errReplicatedUUID              = errcode.New("refresh_refused",
		"explicit UUID not supported in replicated definition")
	errReplicatedKeeperArgs        = errcode.New("refresh_refused",
		"explicit Keeper arguments not supported in Replicated database")
	errKeeperTemplate              = errcode.New("refresh_refused", "explicit safe Keeper template required")
	errCreationOnlySetting         = errcode.New("refresh_refused", "creation-only setting")
	errUndefinedModelVariable      = errcode.New("refresh_refused", "undefined variable")
	errUnsupportedModelPlaceholder = errcode.New("refresh_refused", "unsupported placeholder")
	errUnverifiedCatalog           = errcode.New("inconsistent",
		"scratch catalog is not fully equivalent: unverified objects")
)

// independentScope is internal until the caller and isolation contracts are
// settled. isolated asserts an exclusively owned, disposable standalone
// environment for both source and scratch: no production network, credentials,
// shared storage or Keeper. This assertion is not a sandbox implementation.
type independentScope struct {
	owners   map[string]string
	exclude  []string
	isolated bool
}

// independentSchemas reconstructs a parameterized catalog and proves its
// structural equivalence and reverse installation order. Behavioral graph
// probes belong to model validation, not this generator. Standalone callers
// must supply an isolated environment; cluster callers retain the restricted
// topology proof, including physical replication identity. The source must
// remain quiescent. Hidden credentials require explicit model-owned bindings.
// No artifacts are published here.
func (e *Engine) independentSchemas(ctx context.Context, vars Vars, scope independentScope) ([]*Dump, Vars, error) {
	if err := e.validateIndependentSource(ctx, scope); err != nil {
		return nil, nil, err
	}
	p, err := e.Load()
	if err != nil {
		return nil, nil, err
	}
	if err := validateIndependentModules(p); err != nil {
		return nil, nil, err
	}
	cluster := e.opts.topology.OnCluster()
	values := make(Vars, len(vars))
	maps.Copy(values, vars)
	dbVar := e.opts.dump.DatabaseVar
	if dbVar != "" {
		db, err := ddl.CurrentDatabase(ctx, e.db)
		if err != nil {
			return nil, nil, err
		}
		values[dbVar] = db
	}
	opts := e.opts
	opts.vars = values
	src := &Engine{db: e.db, fsys: e.fsys, opts: opts}

	prior, declared, err := readPriorModel(p, dbVar, values, cluster)
	if err != nil {
		return nil, nil, err
	}

	facts, err := src.dumpFacts(ctx, p, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	excluded, err := catalogExclusions(p, facts.graph, declared, scope)
	if err != nil {
		return nil, nil, err
	}
	// Keep the complete graph and canonicalizer for reference validation;
	// only the enumerated source tables are removed from the managed scope.
	facts.tables = slices.DeleteFunc(facts.tables, func(t ddl.Table) bool {
		return excluded[t.Name]
	})
	facts.owners, err = independentOwners(p, facts, declared, scope.owners)
	if err != nil {
		return nil, nil, err
	}
	for _, table := range facts.tables {
		if DefaultStateTables().Has(table.Name) {
			return nil, nil, fmt.Errorf("%w: unsupported source object %s", errIndependentSchema, table.Name)
		}
	}
	if err := src.validateCatalogObjects(ctx, facts.graph, facts.tables, prior, false); err != nil {
		return nil, nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(prior)) {
		if _, exists := facts.graph.Objects[name]; !exists && prior[name].authored() {
			return nil, nil, fmt.Errorf("%w: %s: authored object missing; explicitly remove or move its bindings",
				errIndependentSchema, name)
		}
	}
	dumps, err := src.generateCatalog(ctx, p, facts, prior, values)
	if err != nil {
		return nil, nil, err
	}

	if err := src.proveCatalog(ctx, p, dumps, facts, excluded); err != nil {
		return nil, nil, err
	}
	return dumps, values, nil
}

// validateIndependentSource checks the external caller's isolation and topology
// contract before any catalog reconstruction.
func (e *Engine) validateIndependentSource(ctx context.Context, scope independentScope) error {
	if e.db == nil {
		return ErrNoDatabase
	}
	if e.opts.scratch == nil {
		return ErrNoScratch
	}
	if !e.opts.topology.IsCluster() && !scope.isolated {
		return fmt.Errorf("%w: requires isolated standalone environment", errIndependentSchema)
	}
	if err := e.validateCatalogTopology(); err != nil {
		return err
	}
	if e.opts.topology.IsCluster() && len(scope.exclude) != 0 {
		return fmt.Errorf("%w: cluster exclusions and streams not supported yet", errIndependentSchema)
	}
	var databaseEngine string
	if err := e.db.QueryRowContext(ctx, "SELECT engine FROM system.databases WHERE name = currentDatabase()").
		Scan(&databaseEngine); err != nil {
		return fmt.Errorf("independent schema: read database engine: %w", err)
	}
	wantEngine := "Atomic"
	if e.opts.topology.Replicated {
		wantEngine = "Replicated"
	}
	if databaseEngine != wantEngine {
		return fmt.Errorf("%w: %s database required", errIndependentSchema, wantEngine)
	}

	return nil
}

func validateIndependentModules(p *Project) error {
	if len(p.Modules) == 0 {
		return fmt.Errorf("%w: at least one module required", errIndependentSchema)
	}
	selected := make(map[string]bool, len(p.Modules))
	for _, m := range p.Modules {
		if selected[m.Name] || len(m.Migrations) != 0 || len(m.Objects) != 0 {
			return fmt.Errorf("%w: %s: duplicate module, native migrations or object policies unsupported",
				errIndependentSchema, m.Name)
		}
		selected[m.Name] = true
	}

	return nil
}

// catalogExclusions prevents excluding model-owned objects or cutting a dependency.
func catalogExclusions(p *Project, g *ddl.Graph, declared map[string]string, scope independentScope,
) (map[string]bool, error) {
	excluded := make(map[string]bool, len(scope.exclude))
	for _, name := range scope.exclude {
		if excluded[name] || declared[name] != "" || scope.owners[name] != "" {
			return nil, fmt.Errorf("%w: %s: duplicate or managed exclusion", errIndependentSchema, name)
		}
		for _, m := range p.Modules {
			if m.Lock != nil {
				if _, exists := m.Lock.Objects[name]; exists {
					return nil, fmt.Errorf("%w: %s: cannot exclude an object in an existing lock",
						errIndependentSchema, name)
				}
			}
		}
		excluded[name] = true
	}
	if err := independentExclusions(g, excluded); err != nil {
		return nil, err
	}

	return excluded, nil
}

// validateCatalogTopology checks the shared configuration contract before
// either source preparation or a restore can execute DDL.
func (e *Engine) validateCatalogTopology() error {
	if e.opts.topology.Replicated &&
		(!e.opts.topology.IsCluster() || e.opts.topology.StateEngine != "" ||
			e.opts.dump.ReplicatedArgs != ddl.OmitReplicatedArgs) {
		return fmt.Errorf("%w: Replicated database requires configured cluster, default state engine "+
			"and omitted Keeper arguments",
			errCatalogSchema)
	}
	return nil
}

// validateCatalogObjects enforces the same supported object and creation-fact
// contract regardless of whether the catalog comes from migrations or a live database.
func (e *Engine) validateCatalogObjects(ctx context.Context, g *ddl.Graph, tables []ddl.Table,
	prior map[string]independentDefinition, native bool,
) error {
	var resolvedCluster string
	for _, table := range tables {
		if DefaultStateTables().Has(table.Name) {
			continue
		}
		o := g.Objects[table.Name]
		if err := e.validateCatalogStorage(table, o); err != nil {
			return err
		}
		if table.Engine == engineDistributed {
			var err error
			resolvedCluster, err = e.validateDistributed(ctx, g, o, resolvedCluster)
			if err != nil {
				return err
			}
		}
		if err := validateRefreshDefinition(o, prior[table.Name], native); err != nil {
			return err
		}
	}

	return nil
}

// Storage eligibility and physical isolation are independent of migration execution.
func (e *Engine) validateCatalogStorage(table ddl.Table, o *ddl.Object) error {
	if !e.opts.topology.IsCluster() {
		for _, engine := range []string{table.Engine, sqlfile.ScanRefs(o.Create).Engine} {
			if strings.HasPrefix(engine, "Replicated") || strings.HasPrefix(engine, "Shared") || engine == "KeeperMap" {
				return fmt.Errorf("%w: %s: standalone proof cannot establish shared storage identity",
					errIndependentSchema, table.Name)
			}
		}
	}
	if replicatedMergeTree(table.Engine) && !e.opts.topology.Replicated &&
		(e.opts.topology.OnCluster() == "" || e.opts.dump.ReplicatedArgs != independentKeeperArgs) {
		return fmt.Errorf("%w: %s: explicit safe Keeper template and cluster required",
			errIndependentSchema, table.Name)
	}
	if e.opts.topology.IsCluster() &&
		(!clusterCatalogEngine(table.Engine) || len(o.External)+len(o.Missing)+len(o.Refusals) != 0 ||
			(table.Engine == engineMaterializedView && len(o.WritesInto()) != 1)) {
		return fmt.Errorf("%w: %s: cluster requires supported storage and local dependencies",
			errIndependentSchema, table.Name)
	}

	return nil
}

// Only the configured homogeneous cluster and a local storage target are
// covered by the cluster proof; never infer a remote database from a table name.
func (e *Engine) validateDistributed(ctx context.Context, g *ddl.Graph, o *ddl.Object, cluster string) (string, error) {
	if !e.opts.topology.IsCluster() {
		return "", fmt.Errorf("%w: %s: Distributed requires a configured cluster", errIndependentSchema, o.Name)
	}
	if cluster == "" {
		info, err := server.Read(ctx, e.db, e.opts.topology.Cluster)
		if err != nil {
			return "", err
		}
		cluster = info.Cluster
	}
	deps := ddl.PortableOf(o.Name, o.Engine, o.Create, "").Dependencies
	targets := o.WritesInto()
	if len(deps) != 1 || deps[0].Kind != resourceCluster || deps[0].Name != cluster ||
		len(targets) != 1 || g.Objects[targets[0]] == nil ||
		!strings.HasSuffix(g.Objects[targets[0]].Engine, "MergeTree") ||
		!clusterCatalogEngine(g.Objects[targets[0]].Engine) {
		return "", fmt.Errorf("%w: %s: Distributed requires the configured literal cluster "+
			"and a local MergeTree target",
			errIndependentSchema, o.Name)
	}

	return cluster, nil
}

func validateRefreshDefinition(o *ddl.Object, old independentDefinition, native bool) error {
	if !o.IsRMV() {
		return nil
	}
	// The catalog loses EMPTY. Do not invent initial refresh semantics.
	if len(o.WritesInto()) != 1 || !old.refreshEmpty && (!native || !old.refreshDefined) {
		return fmt.Errorf("%w: %s: refreshable views require explicit authored EMPTY and local TO target "+
			"(native refresh may retain declared initial refresh)", errIndependentSchema, o.Name)
	}
	o.Empty = old.refreshEmpty

	return nil
}

// readPriorModel reads authored facts independently of how the source was prepared.
func readPriorModel(p *Project, dbVar string, values Vars, cluster string, scope ...map[string]bool,
) (map[string]independentDefinition, map[string]string, error) {
	prior := make(map[string]independentDefinition)
	declared := make(map[string]string)
	for _, m := range p.Modules {
		if len(scope) != 0 && !scope[0][m.Name] {
			continue
		}
		for _, f := range m.Schema {
			def, err := readIndependentDefinition(string(f.Content), dbVar, values, true, cluster)
			if err != nil {
				return nil, nil, fmt.Errorf("independent schema: %s: %w", f.Path, err)
			}
			if _, exists := prior[def.name]; exists || def.name != f.Stem() {
				return nil, nil, fmt.Errorf("%w: duplicate or mismatched object definition in %s",
					errIndependentSchema, f.Path)
			}
			prior[def.name] = def
			declared[def.name] = m.Name
		}
	}

	return prior, declared, nil
}

// generateCatalog builds a candidate from prepared catalog facts and model
// bindings. It performs no source installation, history analysis or restore.
func (e *Engine) generateCatalog(ctx context.Context,
	p *Project, facts *dumpFacts, prior map[string]independentDefinition, values Vars, modules ...string,
) ([]*Dump, error) {
	dbVar := e.opts.dump.DatabaseVar
	replicatedDB := e.opts.topology.Replicated
	// Reserve all supplied names before allocation. Parsing the prior model
	// requires every authored variable to be present in these values.
	allocator := groupedAllocator{names: &PortableDump{used: make(map[string]bool), occupied: e.opts.vars}}
	for name := range values {
		allocator.names.used[name] = true
	}
	modules, keep, err := catalogGenerationScope(p, facts, modules)
	if err != nil {
		return nil, err
	}
	allocator.planCatalog(facts, keep, prior, values, dbVar)
	ordered := orderCatalogFiles(p, facts, modules)
	seen := make(map[string]bool)
	dumps := make([]*Dump, 0, len(modules))
	for _, name := range modules {
		portable := &PortableDump{}
		transform := func(t ddl.Table, f *DumpFile, entry *project.LockObject) error {
			if seen[t.Name] || facts.owners[t.Name] != name {
				return fmt.Errorf("%w: %s: inconsistent object ownership", errIndependentSchema, t.Name)
			}
			if err := independentReconcileObject(f, entry, facts, prior, &allocator, portable, values,
				dbVar, replicatedDB); err != nil {
				return err
			}
			seen[t.Name] = true
			return nil
		}
		d, err := e.dump(ctx, p, ordered, name, runOptions{}, transform)
		if err != nil {
			return nil, err
		}
		if len(portable.Variables) != 0 {
			d.Portable = portable
		}
		dumps = append(dumps, d)
	}
	if len(seen) != len(keep) {
		return nil, fmt.Errorf("%w: source contains objects outside module scope", errIndependentSchema)
	}

	return dumps, nil
}

// catalogGenerationScope resolves selected modules and the exact set of objects
// the generator must emit. In all-module mode no managed object may be omitted.
func catalogGenerationScope(p *Project, facts *dumpFacts, modules []string) ([]string, map[string]bool, error) {
	all := len(modules) == 0
	if all {
		for _, m := range p.Modules {
			modules = append(modules, m.Name)
		}
	}
	selected := make(map[string]bool, len(modules))
	for _, name := range modules {
		if p.Module(name) == nil || selected[name] {
			return nil, nil, fmt.Errorf("%w: unknown or duplicate module %s", errIndependentSchema, name)
		}
		selected[name] = true
	}
	keep := make(map[string]bool)
	for _, table := range facts.tables {
		if DefaultStateTables().Has(table.Name) {
			continue
		}
		owner := facts.owners[table.Name]
		if selected[owner] {
			keep[table.Name] = true
		} else if all {
			return nil, nil, fmt.Errorf("%w: source contains objects outside module scope", errIndependentSchema)
		}
	}
	return modules, keep, nil
}

// orderCatalogFiles retains stable allocation order using authored paths.
func orderCatalogFiles(p *Project, facts *dumpFacts, modules []string) *dumpFacts {
	ordered := *facts
	ordered.tables = slices.Clone(facts.tables)
	paths := make(map[string]string)
	for _, name := range modules {
		m := p.Module(name)
		for object, f := range schemaObjects(m) {
			paths[object] = m.SchemaPath(f)
		}
	}
	pathOf := func(t ddl.Table) string {
		if path := paths[t.Name]; path != "" {
			return path
		}
		return t.Name + ".sql"
	}
	slices.SortStableFunc(ordered.tables, func(a, b ddl.Table) int {
		return strings.Compare(pathOf(a), pathOf(b))
	})
	return &ordered
}

// proveCatalog installs the actual candidate once, compares the catalog
// and proves reverse order. Cluster-specific physical identity checks surround
// the shared structural proof.
func (e *Engine) proveCatalog(ctx context.Context, p *Project, dumps []*Dump, facts *dumpFacts,
	excluded map[string]bool,
) error {
	snapshot, err := facts.canonicalSchema(ctx)
	if err != nil {
		return err
	}
	topology, err := e.catalogProofTopology(ctx, facts, snapshot)
	if err != nil {
		return err
	}
	staged, err := writtenFS(e.fsys, p, dumps)
	if err != nil {
		return err
	}
	modules := make([]string, 0, len(dumps))
	for _, d := range dumps {
		modules = append(modules, d.Module)
	}
	source := &Engine{db: e.db, fsys: staged, opts: e.opts}
	if err := source.CheckCatalogLock(ctx, Modules(modules...)); err != nil {
		return fmt.Errorf("schema proof: source lock: %w", err)
	}
	before := func(target *Engine) error {
		return topology.beforeInstall(ctx, target)
	}
	check := func(target *Engine, plan *Plan, report *DiffReport) error {
		if err := proofDifference(p, dumps, report); err != nil {
			return err
		}
		if err := target.CheckCatalogLock(ctx, Modules(modules...)); err != nil {
			return fmt.Errorf("target lock: %w", err)
		}
		if err := e.proveVisibleViewArguments(ctx, target, facts); err != nil {
			return err
		}
		if err := e.proveSourceUnchanged(ctx, target, excluded); err != nil {
			return err
		}
		if err := topology.afterInstall(ctx, e, target); err != nil {
			return err
		}
		// Reverse-order drop is confined to the restored scratch database.
		if err := target.proveOrder(ctx, plan, dumps); err != nil {
			return err
		}

		return topology.afterDrop(ctx, e, target, dumps)
	}
	if err := e.installStaged(ctx, staged, dumps, snapshot, before, check); err != nil {
		return fmt.Errorf("schema proof: restore proof: %w", err)
	}

	return nil
}

// Detect visible drift after restore. Quiescence remains a caller contract,
// not a transactional snapshot guarantee.
func (e *Engine) proveSourceUnchanged(ctx context.Context, target *Engine, excluded map[string]bool) error {
	report, err := independentDiff(ctx, e, target, excluded)
	if err != nil {
		return err
	}
	if !report.OK() || len(report.Unverified) != 0 {
		return fmt.Errorf("%w: source changed during proof", errIndependentSchema)
	}

	return nil
}

// catalogTopologyProof holds physical source identity for the lifetime of a
// restore proof. An empty hosts map denotes standalone mode.
type catalogTopologyProof struct {
	hosts        map[string]bool
	snapshot     map[string]string
	sourceState  bool
	replicated   map[string]bool
	replicatedDB bool
	sourceDB     string
	sourceMacros map[string]independentReplicaMacro
	sourceGroups map[independentKeeperGroup]independentKeeperIdentity
	sourceLog    independentDatabaseLog
	scratchLog   independentDatabaseLog
}

func (e *Engine) catalogProofTopology(ctx context.Context, facts *dumpFacts, snapshot map[string]string,
) (*catalogTopologyProof, error) {
	p := &catalogTopologyProof{
		snapshot: snapshot, replicated: make(map[string]bool), replicatedDB: e.opts.topology.Replicated,
	}
	for _, table := range facts.tables {
		if DefaultStateTables().Has(table.Name) {
			p.sourceState = true
			continue
		}
		if replicatedMergeTree(table.Engine) {
			p.replicated[table.Name] = true
		}
	}
	if !e.opts.topology.IsCluster() {
		return p, nil
	}
	var err error
	p.hosts, err = e.independentClusterCatalog(ctx, snapshot, p.sourceState)
	if err != nil {
		return nil, fmt.Errorf("independent schema: source cluster: %w", err)
	}
	if p.replicatedDB {
		p.sourceLog, err = e.independentDatabaseIdentity(ctx, p.hosts)
		if err != nil {
			return nil, err
		}
	}
	if len(p.replicated) != 0 {
		p.sourceDB, p.sourceMacros, err = e.independentReplicationEnv(ctx, p.hosts)
		if err != nil {
			return nil, err
		}
		p.sourceGroups, err = e.independentReplicationIdentity(ctx, p.replicated, p.hosts)
		if err != nil {
			return nil, err
		}
	}

	return p, nil
}

func (p *catalogTopologyProof) beforeInstall(ctx context.Context, target *Engine) error {
	if p.hosts == nil {
		return nil
	}
	got, err := target.independentClusterCatalog(ctx, nil, false)
	if err != nil {
		return fmt.Errorf("independent schema: scratch preflight: %w", err)
	}
	if err := sameIndependentHosts(p.hosts, got); err != nil {
		return err
	}
	if p.replicatedDB {
		p.scratchLog, err = target.independentDatabaseIdentity(ctx, got)
		if err != nil {
			return err
		}
		if err := independentDisjointDatabaseLogs(p.sourceLog, p.scratchLog); err != nil {
			return err
		}
	}
	if len(p.replicated) != 0 {
		db, macros, err := target.independentReplicationEnv(ctx, got)
		if err != nil {
			return err
		}
		if db == p.sourceDB || !maps.Equal(p.sourceMacros, macros) {
			return fmt.Errorf("%w: distinct scratch database and identical macros required", errReplicationProof)
		}
	}

	return nil
}

func (p *catalogTopologyProof) afterInstall(ctx context.Context, source, target *Engine) error {
	if p.hosts != nil {
		for _, checked := range []*Engine{source, target} {
			got, err := checked.independentClusterCatalog(ctx, p.snapshot, p.sourceState && checked == source)
			if err != nil {
				return err
			}
			if err := sameIndependentHosts(p.hosts, got); err != nil {
				return err
			}
		}
	}
	if err := p.proveGroups(ctx, source, target); err != nil {
		return err
	}
	if !p.replicatedDB {
		return nil
	}
	current, err := target.independentDatabaseIdentity(ctx, p.hosts)
	if err != nil {
		return err
	}
	if current.path != p.scratchLog.path {
		return fmt.Errorf("%w: scratch DDL identity changed", errDatabaseProof)
	}

	return independentDisjointDatabaseLogs(p.sourceLog, current)
}

func (p *catalogTopologyProof) proveGroups(ctx context.Context, source, target *Engine) error {
	if len(p.replicated) == 0 {
		return nil
	}
	currentGroups, err := source.independentReplicationIdentity(ctx, p.replicated, p.hosts)
	if err != nil {
		return err
	}
	if !maps.Equal(p.sourceGroups, currentGroups) {
		return fmt.Errorf("%w: source group changed during proof", errReplicationProof)
	}
	targetGroups, err := target.independentReplicationIdentity(ctx, p.replicated, p.hosts)
	if err != nil {
		return err
	}

	return independentDisjointGroups(p.sourceGroups, targetGroups)
}

func (p *catalogTopologyProof) afterDrop(ctx context.Context, source, target *Engine, dumps []*Dump) error {
	if p.hosts == nil {
		return nil
	}
	remaining := maps.Clone(p.snapshot)
	for _, d := range dumps {
		for name := range d.Lock.Objects {
			delete(remaining, name)
		}
	}
	got, err := target.independentClusterCatalog(ctx, remaining, false)
	if err != nil {
		return err
	}
	if err := sameIndependentHosts(p.hosts, got); err != nil {
		return err
	}
	if !p.replicatedDB {
		return nil
	}
	current, err := source.independentDatabaseIdentity(ctx, p.hosts)
	if err != nil {
		return err
	}
	if current != p.sourceLog {
		return fmt.Errorf("%w: source DDL log changed during proof", errDatabaseProof)
	}
	final, err := target.independentDatabaseIdentity(ctx, p.hosts)
	if err != nil {
		return err
	}
	if final.path != p.scratchLog.path {
		return fmt.Errorf("%w: scratch DDL identity changed", errDatabaseProof)
	}

	return nil
}

// proveVisibleViewArguments complements canonical lock comparison on
// releases where ClickHouse exposes the arguments. Never equate two masks.
func (e *Engine) proveVisibleViewArguments(ctx context.Context, target *Engine, facts *dumpFacts) error {
	if len(facts.k.Parameterized) == 0 {
		return nil
	}
	targetDB, err := ddl.CurrentDatabase(ctx, target.db)
	if err != nil {
		return err
	}
	for _, table := range facts.tables {
		name := table.Name
		want, visible := ddl.VisibleViewArguments(facts.graph.Objects[name].Create,
			facts.k.DB, facts.k.Objects, facts.k.Parameterized)
		if !visible {
			return fmt.Errorf("%w: %s: hidden view arguments cannot be verified", errCatalogProof, name)
		}
		if len(want) == 0 {
			continue
		}
		if e.opts.topology.IsCluster() {
			return fmt.Errorf("%w: %s: clustered view argument proof not supported", errCatalogProof, name)
		}
		for _, check := range []struct {
			engine *Engine
			db     string
		}{{e, facts.k.DB}, {target, targetDB}} {
			raw, err := ddl.ShowCreate(ctx, check.engine.db, name)
			if err != nil {
				return err
			}
			got, visible := ddl.VisibleViewArguments(raw, check.db, facts.k.Objects, facts.k.Parameterized)
			if !visible || !slices.Equal(want, got) {
				return fmt.Errorf("%w: %s: view arguments differ or are hidden", errCatalogProof, name)
			}
		}
	}
	return nil
}

// independentExclusions validates exact names against the complete catalog.
// Exclusion is not a way to omit dependencies or hide an unsupported engine.
func independentExclusions(g *ddl.Graph, excluded map[string]bool) error {
	if len(excluded) == 0 {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(excluded)) {
		o := g.Objects[name]
		if o == nil || DefaultStateTables().Has(name) || o.Engine != "MergeTree" {
			return fmt.Errorf("%w: %s: exclusion requires an existing ordinary MergeTree table",
				errIndependentSchema, name)
		}
		if len(o.Refs)+len(o.External)+len(o.Missing)+len(o.Refusals)+len(o.FiresOn)+len(o.Loading) != 0 ||
			o.Target != "" {
			return fmt.Errorf("%w: %s: excluded table has dependencies", errIndependentSchema, name)
		}
	}
	for _, name := range g.Names() {
		o := g.Objects[name]
		for _, ref := range o.Refs {
			if excluded[ref.To] {
				return fmt.Errorf("%w: %s: depends on excluded object %s", errIndependentSchema, name, ref.To)
			}
		}
		for _, ref := range append(slices.Clone(o.Loading), o.FiresOn...) {
			if excluded[ref] {
				return fmt.Errorf("%w: %s: depends on excluded object %s", errIndependentSchema, name, ref)
			}
		}
		if excluded[o.Target] {
			return fmt.Errorf("%w: %s: depends on excluded object %s", errIndependentSchema, name, o.Target)
		}
	}
	return nil
}

// independentDiff rechecks the source scope after scratch installation.
// The target is deliberately never filtered by external exclusions.
func independentDiff(ctx context.Context, source, target *Engine, excluded map[string]bool) (*DiffReport, error) {
	if len(excluded) == 0 {
		return Diff(ctx, source.db, target.db)
	}
	g, err := ddl.ReadGraph(ctx, source.db)
	if err != nil {
		return nil, err
	}
	if err := independentExclusions(g, excluded); err != nil {
		return nil, err
	}
	current, err := canonicalDDL(ctx, source.db, source.db, DefaultStateTables())
	if err != nil {
		return nil, err
	}
	for name := range excluded {
		if _, exists := current[name]; !exists {
			return nil, fmt.Errorf("%w: %s: excluded object disappeared during proof", errIndependentSchema, name)
		}
		delete(current, name)
	}
	return diffFrom(ctx, source.db, target.db, current)
}

// independentReconcileObject applies model-owned bindings and creation facts
// before the catalog traversal publishes an object into the candidate.
func independentReconcileObject(f *DumpFile, entry *project.LockObject, facts *dumpFacts,
	prior map[string]independentDefinition, allocator *groupedAllocator, portable *PortableDump,
	values Vars, dbVar string, replicatedDB bool,
) error {
	content := string(f.Content)
	engine := facts.graph.Objects[f.Object].Engine
	old, exists := prior[f.Object]
	if exists && old.engine != engine && old.authored() {
		return fmt.Errorf("%w: %s: incompatible engine", errIndependentSchema, f.Object)
	}
	if old.refreshEmpty && !facts.graph.Objects[f.Object].IsRMV() {
		return fmt.Errorf("%w: %s: authored EMPTY no longer applies", errIndependentSchema, f.Object)
	}
	// Only known CREATE-only facts are accepted; never carry arbitrary
	// disappeared settings forward from stale schema files.
	if len(old.creationSettings) != 0 && len(sqlfile.Statements(content)) != 1 {
		return fmt.Errorf("%w: %s: invalid generated definition", errIndependentSchema, f.Object)
	}
	content = restoreCreationFacts(content, old.refreshEmpty, old.creationSettings)
	if old.query != "" && old.query != independentDictionaryQuery(content) {
		return fmt.Errorf("%w: %s: database-qualified dictionary query changed; explicitly update the model",
			errIndependentSchema, f.Object)
	}
	found := ddl.PortableOf(f.Object, engine, content, dbVar)
	// A Distributed cluster reference was checked against the configured
	// topology and the actual local target before catalog generation.
	localDistributed := engine == engineDistributed && len(found.Dependencies) == 1 &&
		found.Dependencies[0].Kind == resourceCluster
	if found.Unclassified || (len(found.Dependencies) != 0 && !localDistributed) {
		return fmt.Errorf("%w: %s: unsupported resource", errIndependentSchema, f.Object)
	}
	bindings := maps.Clone(old.bindings)
	if bindings == nil {
		bindings = make(map[string]string)
	}
	pruneRemovedStorageBindings(engine, content, entry.DDL, bindings)
	if err := validateCatalogBindings(f.Object, engine, content, dbVar, bindings, found.Places, values, portable); err != nil {
		return err
	}
	if !exists {
		places := slices.DeleteFunc(found.Places, func(place ddl.PortablePlace) bool { return place.Required })
		maps.Copy(bindings, allocator.bindPlaces(engine, f.Object, places, func(v Variable) {
			values[v.Name] = v.Value
			portable.Variables = append(portable.Variables, v)
		}))
	}
	f.Content = []byte(content)
	lockBindings := creationLockBindings(entry.DDL, bindings, old.creationSettings)
	if bindErr, lock := materializeBindings(f, entry, bindings, lockBindings); bindErr != nil {
		if lock {
			return fmt.Errorf("%w: %s: missing lock address %s", errIndependentSchema, f.Object, bindErr.Address)
		}
		return fmt.Errorf("%w: %s: missing address %s", errIndependentSchema, f.Object, bindErr.Address)
	}
	if old.generatedDBDDL != "" && !generatedDatabaseBindings(old.generatedDBDDL, dbVar, f.Object, facts.k.Objects) {
		return fmt.Errorf("%w: %s: generated database binding not reproduced; explicitly update the model",
			errIndependentSchema, f.Object)
	}

	return validateCatalogOutput(f, entry, facts, bindings, replicatedDB)
}

// pruneRemovedStorageBindings drops a binding only for a MergeTree storage
// clause that no longer exists in either generated definition. A present
// clause with an unsupported or changed expression must still fail binding
// or the structural proof. Resource and credential addresses are never pruned.
func pruneRemovedStorageBindings(engine, content, lock string, bindings map[string]string) {
	if len(bindings) == 0 || !strings.HasSuffix(engine, "MergeTree") {
		return
	}
	files, locks := sqlfile.Statements(content), sqlfile.Statements(lock)
	if len(files) != 1 || len(locks) != 1 {
		return
	}
	fileAddresses := sqlfile.StorageAddresses(files[0])
	lockAddresses := sqlfile.StorageAddresses(locks[0])
	for address := range bindings {
		if (address == "ttl" || strings.HasPrefix(address, "setting.")) &&
			!fileAddresses[address] && !lockAddresses[address] {
			delete(bindings, address)
		}
	}
}

// validateCatalogBindings accepts only secrets whose explicit bindings are
// supported by the restore proof. Hidden values are never recovered by guessing.
func validateCatalogBindings(object, engine, content, dbVar string, bindings map[string]string,
	places []ddl.PortablePlace, values Vars, portable *PortableDump,
) error {
	if engine == engineDictionary {
		if err := recordDictionaryCredential(object, content, dbVar, bindings, values, portable); err != nil {
			return err
		}
	}
	for _, place := range places {
		if place.Required && (engine != engineDictionary || place.Address != sourcePassword ||
			bindings[place.Address] == "") {
			return fmt.Errorf("%w: %s: unsupported hidden value or URL", errIndependentSchema, object)
		}
	}

	return nil
}

func recordDictionaryCredential(object, content, dbVar string, bindings map[string]string,
	values Vars, portable *PortableDump,
) error {
	sts := sqlfile.Statements(content)
	if len(sts) != 1 || sqlfile.SourceType(sts[0]) != "CLICKHOUSE" || dbVar == "" {
		return fmt.Errorf("%w: %s: only ClickHouse dictionaries with database_var are supported",
			errIndependentSchema, object)
	}
	password, ok := sqlfile.DefinitionPlaces(sts[0])[sourcePassword]
	if !ok {
		return nil
	}
	// Never export a visible password, even when the server reveals it.
	if content[password.Off:password.End] != "'[HIDDEN]'" {
		return fmt.Errorf("%w: %s: visible dictionary password refused", errIndependentSchema, object)
	}
	expression := bindings[sourcePassword]
	ph := envsub.Scan(expression)
	if len(ph) != 1 || expression != "'"+ph[0].Text()+"'" || values[ph[0].Name] == "" {
		return fmt.Errorf("%w: %s: declare source.password as a single variable and supply its value",
			errIndependentSchema, object)
	}
	portable.Variables = append(portable.Variables, Variable{
		Name: ph[0].Name, Object: object, Place: sourcePassword, Required: true,
	})

	return nil
}

func validateCatalogOutput(f *DumpFile, entry *project.LockObject, facts *dumpFacts,
	bindings map[string]string, replicatedDB bool,
) error {
	content := string(f.Content)
	engine := facts.graph.Objects[f.Object].Engine
	if hiddenLiteral(content) {
		return fmt.Errorf("%w: %s: unresolved hidden value", errIndependentSchema, f.Object)
	}
	// A declared dictionary password and canonical masks of visible view
	// arguments are allowed. Actual view arguments are compared at restore.
	lockForCheck := entry.DDL
	if engine == engineDictionary && bindings[sourcePassword] != "" {
		var bindErr *ddl.BindError
		lockForCheck, bindErr = ddl.Bind(lockForCheck, map[string]string{sourcePassword: "'redacted'"}, false)
		if bindErr != nil {
			return fmt.Errorf("%w: %s: missing password lock address", errIndependentSchema, f.Object)
		}
	}
	args, visible := ddl.VisibleViewArguments(facts.graph.Objects[f.Object].Create,
		facts.k.DB, facts.k.Objects, facts.k.Parameterized)
	if visible && len(args) != 0 {
		lockForCheck = ddl.IgnoreViewArgumentMasks(lockForCheck, facts.k.Parameterized)
	}
	if hiddenLiteral(lockForCheck) {
		return fmt.Errorf("%w: %s: unsupported masked lock field", errIndependentSchema, f.Object)
	}
	if replicatedMergeTree(engine) {
		if err := independentKeeperFile(content, replicatedDB); err != nil {
			return fmt.Errorf("independent schema: %s: %w", f.Object, err)
		}
	}
	return nil
}

// independentOwners resolves the entire source universe before any module
// dump. Prior declarations and explicit assignments must agree. For a new
// object with no explicit assignment, a unique prefix may determine ownership.
// With exactly one module, an unprefixed object can belong to that module.
func independentOwners(p *Project, facts *dumpFacts, declared, explicit map[string]string) (map[string]string, error) {
	for _, name := range slices.Sorted(maps.Keys(explicit)) {
		module := explicit[name]
		if p.Module(module) == nil || facts.graph.Objects[name] == nil {
			return nil, fmt.Errorf("%w: %s: unknown owner or source object", errIndependentSchema, name)
		}
		if old := declared[name]; old != "" && old != module {
			return nil, fmt.Errorf("%w: %s: conflicting ownership", errIndependentSchema, name)
		}
	}
	owners := make(map[string]string, len(facts.tables))
	for _, table := range facts.tables {
		name := table.Name
		owner := declared[name]
		if owner == "" {
			owner = explicit[name]
		}
		if owner == "" {
			for _, m := range p.Modules {
				if m.Prefix == "" || !strings.HasPrefix(name, m.Prefix) {
					continue
				}
				if owner != "" {
					return nil, fmt.Errorf("%w: %s: ambiguous module prefix", errIndependentSchema, name)
				}
				owner = m.Name
			}
			if owner == "" && len(p.Modules) == 1 {
				owner = p.Modules[0].Name
			}
		}
		m := p.Module(owner)
		if m == nil {
			return nil, fmt.Errorf("%w: %s: unassigned source object", errIndependentSchema, name)
		}
		if m.Prefix != "" && !strings.HasPrefix(name, m.Prefix) {
			return nil, fmt.Errorf("%w: %s: owner prefix mismatch", errIndependentSchema, name)
		}
		owners[name] = owner
	}
	return owners, nil
}

type independentDefinition struct {
	name, engine     string
	query            string // prior database-qualified QUERY, if any
	generatedDBDDL   string // prior definition with database references outside explicit binding addresses
	bindings         map[string]string
	refreshDefined   bool
	refreshEmpty     bool
	creationSettings []sqlfile.Setting
}

func (d independentDefinition) authored() bool {
	return len(d.bindings) != 0 || len(d.creationSettings) != 0 || d.refreshEmpty ||
		d.query != "" || d.generatedDBDDL != ""
}

// independentBindingDefinition extracts model-owned expressions, not their
// current concrete values. The only exception to address-based binding is the
// generated database qualifier in a dictionary QUERY, checked separately.
func independentBindingDefinition(src, dbVar string, values Vars, cluster ...string) (independentDefinition, error) {
	return readIndependentDefinition(src, dbVar, values, false, cluster...)
}

func readIndependentDefinition(src, dbVar string, values Vars, allowGeneratedDB bool, cluster ...string,
) (independentDefinition, error) {
	sts := sqlfile.Statements(src)
	if len(sts) != 1 {
		return independentDefinition{}, errSingleCreate
	}
	c, ok := sqlfile.ParseCreate(sts[0])
	scan := sqlfile.ScanRefs(src)
	engine := scan.Engine
	if ok && c.Kind == sqlfile.Dictionary && sqlfile.SourceType(sts[0]) == "CLICKHOUSE" {
		engine = engineDictionary
	}
	if ok && c.Kind == sqlfile.View {
		engine = "View"
	}
	if ok && c.Kind == sqlfile.MaterializedView {
		engine = engineMaterializedView
	}
	if !ok || (c.Kind != sqlfile.Table && c.Kind != sqlfile.Dictionary &&
		c.Kind != sqlfile.View && c.Kind != sqlfile.MaterializedView) {
		return independentDefinition{}, errUnsupportedDefinition
	}
	if c.OnCluster && !matchesModelCluster(sts[0], c, cluster) {
		return independentDefinition{}, errUnsupportedClusterClause
	}
	if replicatedMergeTree(engine) {
		if err := independentKeeperFile(src, !c.OnCluster); err != nil {
			return independentDefinition{}, err
		}
	}
	d := independentDefinition{name: c.Name, engine: engine, bindings: make(map[string]string)}
	places := sqlfile.DefinitionPlaces(sts[0])
	d.refreshDefined = c.Kind == sqlfile.MaterializedView && scan.Refresh
	d.refreshEmpty = d.refreshDefined && scan.Empty
	if c.Kind == sqlfile.Table {
		if err := d.readCreationSettings(src, sts[0], places, values); err != nil {
			return independentDefinition{}, err
		}
	}
	if err := d.readBindings(src, dbVar, values, sts[0], places, allowGeneratedDB); err != nil {
		return independentDefinition{}, err
	}
	if strings.Contains(src, "[HIDDEN]") {
		return independentDefinition{}, errMaskedDefinition
	}
	return d, nil
}

// Accept only the configured ON CLUSTER clause, never silently move a
// previously authored object to another cluster.
func matchesModelCluster(st sqlfile.Statement, c sqlfile.Create, cluster []string) bool {
	if len(cluster) != 1 || cluster[0] == "" {
		return false
	}
	for i, token := range st.Tokens {
		if i+2 < len(st.Tokens) && token.Off >= c.End &&
			token.Is("ON") && st.Tokens[i+1].Is("CLUSTER") {
			return st.Tokens[i+2].Text == sqlfile.QuoteString(cluster[0])
		}
	}

	return false
}

func (d *independentDefinition) readCreationSettings(src string, st sqlfile.Statement,
	places map[string]sqlfile.Place, values Vars,
) error {
	// These creation-only settings are not reliably retained by SHOW CREATE.
	// Their explicitly authored expressions belong in the file, not an invented
	// catalog entry. Never infer them from the live database.
	for _, setting := range sqlfile.TableSettings(st) {
		switch setting.Name {
		case "allow_suspicious_low_cardinality_types", "max_threads":
		default:
			continue
		}
		place, ok := places["setting."+setting.Name]
		if !ok {
			return fmt.Errorf("%w %s requires a scalar value", errCreationOnlySetting, setting.Name)
		}
		expression := src[place.Off:place.End]
		value, err := sqlfile.Expand(expression, values.LookupVar)
		if err != nil {
			return fmt.Errorf("%w %s requires a defined value", errCreationOnlySetting, setting.Name)
		}
		if err := validateCreationValue(setting.Name, value); err != nil {
			return err
		}
		setting.Text = setting.Name + " = " + expression
		d.creationSettings = append(d.creationSettings, setting)
	}

	return nil
}

func validateCreationValue(name, value string) error {
	if name == "allow_suspicious_low_cardinality_types" && value != "1" {
		return fmt.Errorf("%w %s must expand to 1", errCreationOnlySetting, name)
	}
	if _, err := strconv.ParseUint(value, 10, 64); err != nil {
		return fmt.Errorf("%w %s requires an unsigned integer", errCreationOnlySetting, name)
	}

	return nil
}

// creationLockBindings excludes only explicitly retained CREATE-only facts
// absent from the server lock. Every other address still has to bind on both sides.
func creationLockBindings(lock string, bindings map[string]string, settings []sqlfile.Setting) map[string]string {
	if len(settings) == 0 {
		return bindings
	}
	sts := sqlfile.Statements(lock)
	if len(sts) != 1 {
		return bindings
	}
	addresses := sqlfile.StorageAddresses(sts[0])
	out := maps.Clone(bindings)
	for _, setting := range settings {
		address := "setting." + setting.Name
		if !addresses[address] {
			delete(out, address)
		}
	}

	return out
}

func (d *independentDefinition) readBindings(src, dbVar string, values Vars, st sqlfile.Statement,
	places map[string]sqlfile.Place, allowGeneratedDB bool,
) error {
	for _, ph := range envsub.ScanAt(src) {
		if !ph.Valid {
			return errMalformedPlaceholder
		}
		if _, ok := values[ph.Name]; !ok {
			return fmt.Errorf("%w %s", errUndefinedModelVariable, ph.Name)
		}
		if d.bindAt(src, ph.Off, places) {
			continue
		}
		if dbVar == "" || ph.Name != dbVar {
			return fmt.Errorf("%w %s", errUnsupportedModelPlaceholder, ph.Name)
		}
		if d.engine == engineDictionary && d.bindQueryAt(st, ph.Off) {
			continue
		}
		if !allowGeneratedDB {
			return fmt.Errorf("%w %s", errUnsupportedModelPlaceholder, ph.Name)
		}
		// Generated database references have no authored binding address.
		// The export transform validates their original locations.
		d.generatedDBDDL = src
	}

	return nil
}

func (d *independentDefinition) bindAt(src string, offset int, places map[string]sqlfile.Place) bool {
	for address, place := range places {
		if offset >= place.Off && offset < place.End {
			d.bindings[address] = src[place.Off:place.End]
			return true
		}
	}

	return false
}

func (d *independentDefinition) bindQueryAt(st sqlfile.Statement, offset int) bool {
	for i, token := range st.Tokens {
		if i > 0 && token.IsQuoted() && st.Tokens[i-1].Is("QUERY") &&
			offset >= token.Off && offset < token.End {
			d.query = token.Text
			return true
		}
	}

	return false
}

// generatedDatabaseBindings validates the location of every generated database
// placeholder using the export transform itself, not by comparing the old and
// new definition. The sentinel cannot collide with an existing literal. Only
// placeholders outside explicit binding addresses participate: those addresses
// have their own reconciliation and restore proof.
func generatedDatabaseBindings(src, dbVar, name string, objects map[string]bool) bool {
	if dbVar == "" {
		return false
	}
	sts := sqlfile.Statements(src)
	if len(sts) != 1 {
		return false
	}
	places := sqlfile.DefinitionPlaces(sts[0])
	marker := "modhouse_database_binding_probe"
	for strings.Contains(src, marker) || objects[marker] {
		marker += "_"
	}
	count := 0
	for _, ph := range slices.Backward(envsub.ScanAt(src)) {
		if ph.Name != dbVar {
			continue
		}
		inPlace := false
		for _, place := range places {
			if ph.Off >= place.Off && ph.Off < place.End {
				inPlace = true
				break
			}
		}
		if !inPlace {
			src = src[:ph.Off] + marker + src[ph.Off+len(ph.Text()):]
			count++
		}
	}
	transformed := ddl.Transform(src, ddl.TransformOptions{
		DB: marker, DatabaseVar: dbVar, Name: name, Objects: objects,
	})
	reproduced := 0
	for _, ph := range envsub.Scan(transformed) {
		if ph.Name == dbVar {
			reproduced++
		}
	}
	return count > 0 && reproduced == count && !strings.Contains(transformed, marker)
}

// independentDictionaryQuery returns the quoted QUERY token for the narrow
// ClickHouse dictionary contract. Query edits require an explicit model edit
// if the prior query used database_var; arbitrary query expressions are not
// treated as semantic binding addresses.
func independentDictionaryQuery(src string) string {
	for _, st := range sqlfile.Statements(src) {
		for i, token := range st.Tokens {
			if i > 0 && token.IsQuoted() && st.Tokens[i-1].Is("QUERY") {
				return token.Text
			}
		}
	}
	return ""
}
