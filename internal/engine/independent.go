package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// independentScope is internal until the caller and isolation contracts are
// settled. isolatedStreams asserts that BOTH disposable databases have no
// access to production brokers or consumer groups, including via DNS and
// advertised listeners. ModHouse does not configure or verify that network
// boundary. The default refuses Kafka in a model with views before restore.
type independentScope struct {
	owners          map[string]string
	exclude         []string
	isolatedStreams bool
	// structuralOnly is a research mode for trusted, disposable standalone
	// fixtures. It omits behavioral probes and the independent engine
	// allowlist, not binding, restoration, catalog or reverse-order proof.
	// The caller owns the external-resource isolation boundary; do not
	// expose this mode to production-connected scratch databases.
	structuralOnly bool
}

// independentSchemas is the internal vertical slice of catalog-driven
// refresh. Its caller must provide a quiescent, disposable source,
// an isolated scratch factory and the source's variable values. It supports
// migration-free modules, local MergeTree storage and Kafka tables, and ClickHouse-source
// dictionaries with explicitly authored masked-password bindings. Local views
// and materialized views are supported in local models, including refreshable
// views with explicitly authored EMPTY. Kafka consumer and producer edges require the
// caller's explicit isolated-stream proof contract. One known
// creation-only setting can be retained from the model. It returns in-memory
// artifacts only, after restore and reverse-order proof; it does not publish.
// Exact exclusions are allowed only for isolated, undeclared MergeTree tables.
// Cluster mode supports homogeneous Atomic MergeTree and explicitly templated
// ReplicatedMergeTree schemas with one replication group per configured shard.
// Replicated databases use server defaults and strict all-host DDL-log proof.
// Unsupported object kinds, engines, credentials and scopes are refused.
func (e *Engine) independentSchemas(ctx context.Context, vars Vars, scope independentScope) ([]*Dump, Vars, error) {
	owners, exclude := scope.owners, scope.exclude
	if e.db == nil {
		return nil, nil, ErrNoDatabase
	}
	if e.opts.scratch == nil {
		return nil, nil, ErrNoScratch
	}
	if scope.structuralOnly && e.opts.topology.IsCluster() {
		return nil, nil, fmt.Errorf("independent schema: structural-only experiment requires standalone topology")
	}
	replicatedDB := e.opts.topology.Replicated
	if replicatedDB && (!e.opts.topology.IsCluster() || e.opts.topology.StateEngine != "" || e.opts.dump.ReplicatedArgs != ddl.OmitReplicatedArgs) {
		return nil, nil, fmt.Errorf("independent schema: Replicated database requires configured cluster, default state engine and omitted Keeper arguments")
	}
	cluster := e.opts.topology.OnCluster()
	if e.opts.topology.IsCluster() && (len(exclude) != 0 || scope.isolatedStreams) {
		return nil, nil, fmt.Errorf("independent schema: cluster exclusions and streams not supported yet")
	}
	p, err := e.Load()
	if err != nil {
		return nil, nil, err
	}
	if len(p.Modules) == 0 {
		return nil, nil, fmt.Errorf("independent schema: at least one module required")
	}
	selected := make(map[string]bool, len(p.Modules))
	for _, m := range p.Modules {
		if selected[m.Name] || len(m.Migrations) != 0 || len(m.Objects) != 0 {
			return nil, nil, fmt.Errorf("independent schema: %s: duplicate module, native migrations or object policies unsupported", m.Name)
		}
		selected[m.Name] = true
	}
	var databaseEngine string
	if err := e.db.QueryRowContext(ctx, "SELECT engine FROM system.databases WHERE name = currentDatabase()").Scan(&databaseEngine); err != nil {
		return nil, nil, fmt.Errorf("independent schema: read database engine: %w", err)
	}
	wantEngine := "Atomic"
	if replicatedDB {
		wantEngine = "Replicated"
	}
	if databaseEngine != wantEngine {
		return nil, nil, fmt.Errorf("independent schema: %s database required", wantEngine)
	}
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

	// Reserve all supplied names before allocation. Parsing the prior model
	// requires every authored variable to be present in these values.
	allocator := PortableDump{used: make(map[string]bool)}
	for name := range values {
		allocator.used[name] = true
	}
	prior := make(map[string]independentDefinition)
	declared := make(map[string]string)
	for _, m := range p.Modules {
		for _, f := range m.Schema {
			var def independentDefinition
			var err error
			if scope.structuralOnly {
				def, err = readIndependentDefinition(string(f.Content), dbVar, values, true, cluster)
			} else {
				def, err = independentBindingDefinition(string(f.Content), dbVar, values, cluster)
			}
			if err != nil {
				return nil, nil, fmt.Errorf("independent schema: %s: %w", f.Path, err)
			}
			if _, exists := prior[def.name]; exists || def.name != f.Stem() {
				return nil, nil, fmt.Errorf("independent schema: duplicate or mismatched object definition in %s", f.Path)
			}
			prior[def.name] = def
			declared[def.name] = m.Name
		}
	}

	facts, err := src.dumpFacts(ctx, p, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	excluded := make(map[string]bool, len(exclude))
	for _, name := range exclude {
		if excluded[name] || declared[name] != "" || owners[name] != "" {
			return nil, nil, fmt.Errorf("independent schema: %s: duplicate or managed exclusion", name)
		}
		for _, m := range p.Modules {
			if m.Lock != nil {
				if _, exists := m.Lock.Objects[name]; exists {
					return nil, nil, fmt.Errorf("independent schema: %s: cannot exclude an object in an existing lock", name)
				}
			}
		}
		excluded[name] = true
	}
	if err := independentExclusions(facts.graph, excluded); err != nil {
		return nil, nil, err
	}
	// Keep the complete graph and canonicalizer for reference validation;
	// only the enumerated source tables are removed from the managed scope.
	facts.tables = slices.DeleteFunc(facts.tables, func(t ddl.Table) bool {
		return excluded[t.Name]
	})
	facts.owners, err = independentOwners(p, facts, declared, owners)
	if err != nil {
		return nil, nil, err
	}
	hasViews := false
	for _, table := range facts.tables {
		if DefaultStateTables().Has(table.Name) || (!scope.structuralOnly && !independentEngine(table.Engine)) {
			return nil, nil, fmt.Errorf("independent schema: unsupported source object %s", table.Name)
		}
		o := facts.graph.Objects[table.Name]
		if scope.structuralOnly {
			// Standalone catalog equality does not prove physical replica
			// identity. Keep those cases on the existing topology path.
			for _, engine := range []string{table.Engine, sqlfile.ScanRefs(o.Create).Engine} {
				if strings.HasPrefix(engine, "Replicated") || strings.HasPrefix(engine, "Shared") || engine == "KeeperMap" {
					return nil, nil, fmt.Errorf("independent schema: %s: structural-only experiment cannot prove shared storage identity", table.Name)
				}
			}
			if table.Engine == "Kafka" && !scope.isolatedStreams {
				return nil, nil, fmt.Errorf("independent schema: %s: isolated stream proof required", table.Name)
			}
		}
		if table.Engine == "ReplicatedMergeTree" && !replicatedDB && (cluster == "" || e.opts.dump.ReplicatedArgs != independentKeeperArgs) {
			return nil, nil, fmt.Errorf("independent schema: %s: explicit safe Keeper template and cluster required", table.Name)
		}
		if e.opts.topology.IsCluster() && ((table.Engine != "MergeTree" && table.Engine != "ReplicatedMergeTree") || len(o.Refs)+len(o.External)+len(o.Missing)+len(o.Refusals) != 0) {
			return nil, nil, fmt.Errorf("independent schema: %s: cluster slice supports only independent MergeTree or ReplicatedMergeTree tables", table.Name)
		}
		switch table.Engine {
		case "View", "MaterializedView":
			hasViews = true
			if !scope.structuralOnly && len(o.Params) != 0 {
				return nil, nil, fmt.Errorf("independent schema: %s: parameterized views are unsupported", table.Name)
			}
			if o.IsRMV() {
				// The catalog loses EMPTY. Never infer the initial refresh
				// policy from a missing clause in the dumped definition.
				if !prior[table.Name].refreshEmpty || len(o.WritesInto()) != 1 {
					return nil, nil, fmt.Errorf("independent schema: %s: refreshable views require explicit authored EMPTY and local TO target", table.Name)
				}
				o.Empty = true
			}
		}
	}
	if hasViews && !scope.structuralOnly {
		if err := independentViewScope(facts.graph, facts.tables, scope.isolatedStreams); err != nil {
			return nil, nil, err
		}
		cc := src.classesWith(p, facts.graph)
		cycles, _ := facts.graph.Cycles(cc)
		if len(facts.graph.Check(cc.Opaque))+len(cycles) != 0 {
			return nil, nil, fmt.Errorf("independent schema: invalid source graph")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(prior)) {
		if _, exists := facts.graph.Objects[name]; !exists && prior[name].authored() {
			return nil, nil, fmt.Errorf("independent schema: %s: authored object missing; explicitly remove or move its bindings", name)
		}
	}
	dumps := make([]*Dump, 0, len(p.Modules))
	seen := make(map[string]bool)
	for _, m := range p.Modules {
		d, err := src.dump(ctx, p, facts, m.Name, runOptions{}, nil)
		if err != nil {
			return nil, nil, err
		}
		for _, f := range d.Files {
			if seen[f.Object] || facts.owners[f.Object] != m.Name {
				return nil, nil, fmt.Errorf("independent schema: %s: inconsistent object ownership", f.Object)
			}
			seen[f.Object] = true
		}
		if err := independentReconcileDump(d, facts, prior, &allocator, values, dbVar, replicatedDB); err != nil {
			return nil, nil, err
		}
		dumps = append(dumps, d)
	}
	if len(seen) != len(facts.tables) {
		return nil, nil, fmt.Errorf("independent schema: source contains objects outside module scope")
	}

	if err := src.proveIndependent(ctx, p, dumps, facts, selected, excluded, hasViews && !scope.structuralOnly); err != nil {
		return nil, nil, err
	}
	return dumps, values, nil
}

// proveIndependent checks the entire candidate. Graph probes may refine the
// lock's metadata, but only an actual install of the final lock can supply
// its reverse-order proof. Reinstall only if a refinement changed that lock.
func (e *Engine) proveIndependent(ctx context.Context, p *Project, dumps []*Dump, facts *dumpFacts, selected, excluded map[string]bool, hasViews bool) error {
	snapshot, err := facts.canonicalSchema(ctx)
	if err != nil {
		return err
	}
	replicated := make(map[string]bool)
	for _, table := range facts.tables {
		if table.Engine == "ReplicatedMergeTree" {
			replicated[table.Name] = true
		}
	}
	var hosts map[string]bool
	var sourceGroups map[independentKeeperGroup]independentKeeperIdentity
	var sourceLog independentDatabaseLog
	var scratchLog independentDatabaseLog
	var before func(*Engine) error
	if e.opts.topology.IsCluster() {
		hosts, err = e.independentClusterCatalog(ctx, snapshot, false)
		if err != nil {
			return fmt.Errorf("independent schema: source cluster: %w", err)
		}
		if e.opts.topology.Replicated {
			sourceLog, err = e.independentDatabaseIdentity(ctx, hosts)
			if err != nil {
				return err
			}
		}
		var sourceDB string
		var sourceMacros map[string]independentReplicaMacro
		if len(replicated) != 0 {
			sourceDB, sourceMacros, err = e.independentReplicationEnv(ctx, hosts)
			if err != nil {
				return err
			}
			sourceGroups, err = e.independentReplicationIdentity(ctx, replicated, hosts)
			if err != nil {
				return err
			}
		}
		before = func(target *Engine) error {
			got, err := target.independentClusterCatalog(ctx, nil, false)
			if err != nil {
				return fmt.Errorf("independent schema: scratch preflight: %w", err)
			}
			if err := sameIndependentHosts(hosts, got); err != nil {
				return err
			}
			if e.opts.topology.Replicated {
				scratchLog, err = target.independentDatabaseIdentity(ctx, got)
				if err != nil {
					return err
				}
				if err := independentDisjointDatabaseLogs(sourceLog, scratchLog); err != nil {
					return err
				}
			}
			if len(replicated) != 0 {
				db, macros, err := target.independentReplicationEnv(ctx, got)
				if err != nil {
					return err
				}
				if db == sourceDB || !maps.Equal(sourceMacros, macros) {
					return fmt.Errorf("independent replication: distinct scratch database and identical macros required")
				}
			}
			return nil
		}
	}
	for pass := 0; pass < 2; pass++ {
		staged, err := writtenFS(e.fsys, p, dumps)
		if err != nil {
			return err
		}
		source := &Engine{db: e.db, fsys: staged, opts: e.opts}
		if err := source.CheckSchemaLock(ctx); err != nil {
			return fmt.Errorf("independent schema: source lock: %w", err)
		}
		changed := false
		if _, err := e.installStaged(ctx, staged, dumps, before, func(target *Engine, plan *Plan) error {
			if err := target.CheckSchemaLock(ctx); err != nil {
				return err
			}
			report, err := diffFrom(ctx, e.db, target.db, snapshot)
			if err != nil {
				return err
			}
			if !report.OK() || len(report.Unverified) != 0 {
				return fmt.Errorf("independent schema: scratch catalog is not fully equivalent")
			}
			if hasViews {
				model, err := target.Load()
				if err != nil {
					return err
				}
				proved, err := target.proveGraph(ctx, model, nil, nil, selected)
				if err != nil {
					return fmt.Errorf("independent schema: scratch graph: %w", err)
				}
				for _, d := range dumps {
					for _, f := range d.Files {
						o := proved.Objects[f.Object]
						entry := d.Lock.Objects[f.Object]
						if o == nil || !maps.Equal(entry.After, lockAfter(o)) {
							return fmt.Errorf("independent schema: %s: scratch graph changed the staged dependencies", f.Object)
						}
						unconfirmed := o.Unconfirmed()
						changed = changed || !slices.Equal(entry.Unconfirmed, unconfirmed) || !slices.Equal(entry.TableFunctions, o.TableFunctions)
						entry.Unconfirmed = unconfirmed
						entry.TableFunctions = o.TableFunctions
						d.Lock.Objects[f.Object] = entry
					}
				}
			}
			// Detect visible drift after the graph probes. Quiescence remains
			// a caller contract, not a transactional snapshot guarantee.
			report, err = independentDiff(ctx, e, target, excluded)
			if err != nil {
				return err
			}
			if !report.OK() || len(report.Unverified) != 0 {
				return fmt.Errorf("independent schema: source changed during proof")
			}
			if changed {
				return nil
			}
			// This is the database of the actual final-lock installation,
			// not the caller's source. Use the shared native order proof.
			if hosts != nil {
				for _, checked := range []*Engine{e, target} {
					got, err := checked.independentClusterCatalog(ctx, snapshot, checked == target)
					if err != nil {
						return err
					}
					if err := sameIndependentHosts(hosts, got); err != nil {
						return err
					}
				}
			}
			if len(replicated) != 0 {
				currentGroups, err := e.independentReplicationIdentity(ctx, replicated, hosts)
				if err != nil {
					return err
				}
				if !maps.Equal(sourceGroups, currentGroups) {
					return fmt.Errorf("independent replication: source group changed during proof")
				}
				targetGroups, err := target.independentReplicationIdentity(ctx, replicated, hosts)
				if err != nil {
					return err
				}
				if err := independentDisjointGroups(sourceGroups, targetGroups); err != nil {
					return err
				}
			}
			if e.opts.topology.Replicated {
				current, err := target.independentDatabaseIdentity(ctx, hosts)
				if err != nil {
					return err
				}
				if current.path != scratchLog.path {
					return fmt.Errorf("independent replicated database: scratch DDL identity changed")
				}
				if err := independentDisjointDatabaseLogs(sourceLog, current); err != nil {
					return err
				}
			}
			if err := target.proveOrder(ctx, plan, dumps); err != nil {
				return err
			}
			if hosts != nil {
				got, err := target.independentClusterCatalog(ctx, nil, true)
				if err != nil {
					return err
				}
				if err := sameIndependentHosts(hosts, got); err != nil {
					return err
				}
				if e.opts.topology.Replicated {
					current, err := e.independentDatabaseIdentity(ctx, hosts)
					if err != nil {
						return err
					}
					if current != sourceLog {
						return fmt.Errorf("independent replicated database: source DDL log changed during proof")
					}
					final, err := target.independentDatabaseIdentity(ctx, hosts)
					if err != nil {
						return err
					}
					if final.path != scratchLog.path {
						return fmt.Errorf("independent replicated database: scratch DDL identity changed")
					}
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("independent schema: restore proof: %w", err)
		}
		if !changed {
			return nil
		}
	}
	return fmt.Errorf("independent schema: graph metadata did not stabilize")
}


// independentViewScope accepts local consumer and producer MVs with separate
// Kafka endpoints. No extra stream readers, multiple attached consumer MVs,
// or RMV writing directly to Kafka. Existing probes skip unsafe inserts;
// the proof verifies structure, not broker delivery.
func independentViewScope(g *ddl.Graph, tables []ddl.Table, isolatedStreams bool) error {
	// Isolation is a project-wide precondition, not an object-local check.
	// Catalog order can place a consumer MV before its Kafka source.
	if !isolatedStreams {
		for _, table := range tables {
			if table.Engine == "Kafka" {
				return fmt.Errorf("independent schema: %s: Kafka with views requires isolated stream proof", table.Name)
			}
		}
	}
	streamReaders := make(map[string]int)
	streamWriters := make(map[string]bool)
	for _, table := range tables {
		o := g.Objects[table.Name]
		if table.Engine == "Dictionary" || len(o.External) != 0 || len(o.Missing) != 0 || len(o.Refusals) != 0 {
			return fmt.Errorf("independent schema: %s: view proof requires a local model without external dependencies", table.Name)
		}
		if o.IsMV() || o.IsRMV() {
			// A view may own its storage instead of writing to an explicit
			// TO table. Check that storage with the same policy, not its
			// shape or number of sources. The installer and graph prove
			// the actual dependencies.
			if len(o.WritesInto()) == 0 && !independentLocalStorage(sqlfile.ScanRefs(o.Create).Engine) {
				return fmt.Errorf("independent schema: %s: unsupported implicit MV storage", table.Name)
			}
			for _, name := range o.WritesInto() {
				dst := g.Objects[name]
				if dst == nil || (!independentLocalStorage(dst.Engine) && dst.Engine != "Kafka") {
					return fmt.Errorf("independent schema: %s: unsupported MV target", table.Name)
				}
				if dst.Engine == "Kafka" {
					if !o.IsMV() || len(o.FiresOn) != 1 || g.Objects[o.FiresOn[0]] == nil || !independentLocalStorage(g.Objects[o.FiresOn[0]].Engine) {
						return fmt.Errorf("independent schema: %s: Kafka producer requires ordinary MV on local MergeTree", table.Name)
					}
					streamWriters[name] = true
				}
			}
		}
		for _, ref := range o.Refs {
			dst := g.Objects[ref.To]
			if dst == nil || dst.Engine != "Kafka" {
				continue
			}
			if ref.Kind == sqlfile.RefTo && o.IsMV() && streamWriters[ref.To] && slices.Contains(o.WritesInto(), ref.To) {
				continue
			}
			if !o.IsMV() || ref.Kind != ddl.RefFiresOn || !slices.Equal(o.FiresOn, []string{ref.To}) || len(o.WritesInto()) != 1 {
				return fmt.Errorf("independent schema: %s: Kafka only supported as direct MV consumer source", table.Name)
			}
			streamReaders[ref.To]++
			if streamReaders[ref.To] > 1 {
				return fmt.Errorf("independent schema: %s: multiple MVs on one Kafka stream", ref.To)
			}
		}
		for _, name := range o.FiresOn {
			if src := g.Objects[name]; src == nil || (!independentLocalStorage(src.Engine) && src.Engine != "Kafka") {
				return fmt.Errorf("independent schema: %s: unsupported MV source", table.Name)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(streamWriters)) {
		if streamReaders[name] != 0 {
			return fmt.Errorf("independent schema: %s: separate Kafka producer and consumer endpoints required", name)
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
			return fmt.Errorf("independent schema: %s: exclusion requires an existing ordinary MergeTree table", name)
		}
		if len(o.Refs)+len(o.External)+len(o.Missing)+len(o.Refusals)+len(o.FiresOn)+len(o.Loading) != 0 || o.Target != "" {
			return fmt.Errorf("independent schema: %s: excluded table has dependencies", name)
		}
	}
	for _, name := range g.Names() {
		o := g.Objects[name]
		for _, ref := range o.Refs {
			if excluded[ref.To] {
				return fmt.Errorf("independent schema: %s: depends on excluded object %s", name, ref.To)
			}
		}
		for _, ref := range append(slices.Clone(o.Loading), o.FiresOn...) {
			if excluded[ref] {
				return fmt.Errorf("independent schema: %s: depends on excluded object %s", name, ref)
			}
		}
		if excluded[o.Target] {
			return fmt.Errorf("independent schema: %s: depends on excluded object %s", name, o.Target)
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
			return nil, fmt.Errorf("independent schema: %s: excluded object disappeared during proof", name)
		}
		delete(current, name)
	}
	return diffFrom(ctx, source.db, target.db, current)
}

// independentReconcileDump applies model-owned bindings and creation facts to
// one staged module. Allocation state is shared by the whole project.
func independentReconcileDump(d *Dump, facts *dumpFacts, prior map[string]independentDefinition, allocator *PortableDump, values Vars, dbVar string, replicatedDB bool) error {
	for i, f := range d.Files {
		content := string(f.Content)
		entry := d.Lock.Objects[f.Object]
		engine := facts.graph.Objects[f.Object].Engine
		old, exists := prior[f.Object]
		if exists && old.engine != engine && old.authored() {
			return fmt.Errorf("independent schema: %s: incompatible engine", f.Object)
		}
		if old.refreshEmpty && !facts.graph.Objects[f.Object].IsRMV() {
			return fmt.Errorf("independent schema: %s: authored EMPTY no longer applies", f.Object)
		}
		if old.refreshEmpty {
			content = sqlfile.WithEmpty(content)
		}
		// Only known CREATE-only facts are accepted; never carry arbitrary
		// disappeared settings forward from stale schema files.
		if len(old.creationSettings) != 0 {
			if len(sqlfile.Statements(content)) != 1 {
				return fmt.Errorf("independent schema: %s: invalid generated definition", f.Object)
			}
			content = restoreCreationSettings(content, old.creationSettings)
		}
		if old.query != "" && old.query != independentDictionaryQuery(content) {
			return fmt.Errorf("independent schema: %s: database-qualified dictionary query changed; explicitly update the model", f.Object)
		}
		found := ddl.PortableOf(f.Object, engine, content, dbVar)
		if found.Unclassified || len(found.Dependencies) != 0 {
			return fmt.Errorf("independent schema: %s: unsupported resource", f.Object)
		}
		bindings := maps.Clone(old.bindings)
		if bindings == nil {
			bindings = make(map[string]string)
		}
		if engine == "Dictionary" {
			sts := sqlfile.Statements(content)
			if len(sts) != 1 || sqlfile.SourceType(sts[0]) != "CLICKHOUSE" || dbVar == "" {
				return fmt.Errorf("independent schema: %s: only ClickHouse dictionaries with database_var are supported", f.Object)
			}
			// This slice supports the masked PASSWORD slot only, not arbitrary
			// hidden arguments or credential-bearing URLs. Never export a visible
			// password, even if the server was configured to display secrets.
			password, ok := sqlfile.DefinitionPlaces(sts[0])["source.password"]
			if ok {
				if content[password.Off:password.End] != "'[HIDDEN]'" {
					return fmt.Errorf("independent schema: %s: visible dictionary password refused", f.Object)
				}
				expression := bindings["source.password"]
				ph := envsub.Scan(expression)
				if len(ph) != 1 || expression != "'"+ph[0].Text()+"'" || values[ph[0].Name] == "" {
					return fmt.Errorf("independent schema: %s: declare source.password as a single variable and supply its value", f.Object)
				}
				if d.Portable == nil {
					d.Portable = &PortableDump{}
				}
				d.Portable.Variables = append(d.Portable.Variables, Variable{
					Name: ph[0].Name, Object: f.Object, Place: "source.password", Required: true,
				})
			}
		}
		for _, place := range found.Places {
			if place.Required {
				if engine != "Dictionary" || place.Address != "source.password" || bindings[place.Address] == "" {
					return fmt.Errorf("independent schema: %s: unsupported hidden value or URL", f.Object)
				}
				continue
			}
			if !exists {
				name := allocator.name(f.Object, place.Role)
				values[name] = place.Value
				bindings[place.Address] = "'${" + name + "}'"
			}
		}
		content, bindErr := ddl.Bind(content, bindings, false)
		if bindErr != nil {
			return fmt.Errorf("independent schema: %s: missing address %s", f.Object, bindErr.Address)
		}
		entry.DDL, bindErr = ddl.Bind(entry.DDL, bindings, true)
		if bindErr != nil {
			return fmt.Errorf("independent schema: %s: missing lock address %s", f.Object, bindErr.Address)
		}
		if old.generatedDBDDL != "" && old.generatedDBDDL != content {
			return fmt.Errorf("independent schema: %s: generated database binding not reproduced; explicitly update the model", f.Object)
		}
		if hiddenLiteral(content) {
			return fmt.Errorf("independent schema: %s: unresolved hidden value", f.Object)
		}
		// The sole permitted masked lock field is a declared dictionary password.
		lockForCheck := entry.DDL
		if engine == "Dictionary" && bindings["source.password"] != "" {
			lockForCheck, bindErr = ddl.Bind(lockForCheck, map[string]string{"source.password": "'redacted'"}, false)
			if bindErr != nil {
				return fmt.Errorf("independent schema: %s: missing password lock address", f.Object)
			}
		}
		if hiddenLiteral(lockForCheck) {
			return fmt.Errorf("independent schema: %s: unsupported masked lock field", f.Object)
		}
		if engine == "ReplicatedMergeTree" {
			if err := independentKeeperFile(content, replicatedDB); err != nil {
				return fmt.Errorf("independent schema: %s: %w", f.Object, err)
			}
		}
		d.Files[i].Content = []byte(content)
		d.Lock.Objects[f.Object] = entry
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
			return nil, fmt.Errorf("independent schema: %s: unknown owner or source object", name)
		}
		if old := declared[name]; old != "" && old != module {
			return nil, fmt.Errorf("independent schema: %s: conflicting ownership", name)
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
					return nil, fmt.Errorf("independent schema: %s: ambiguous module prefix", name)
				}
				owner = m.Name
			}
			if owner == "" && len(p.Modules) == 1 {
				owner = p.Modules[0].Name
			}
		}
		m := p.Module(owner)
		if m == nil {
			return nil, fmt.Errorf("independent schema: %s: unassigned source object", name)
		}
		if m.Prefix != "" && !strings.HasPrefix(name, m.Prefix) {
			return nil, fmt.Errorf("independent schema: %s: owner prefix mismatch", name)
		}
		owners[name] = owner
	}
	return owners, nil
}

// independentLocalStorage is the common admission policy for local storage
// and MV endpoints. Keep the supported subset explicit: the broad native
// *MergeTree classification also includes replicated and shared engines
// whose identity and placement require different proofs.
func independentLocalStorage(engine string) bool {
	switch engine {
	case "MergeTree", "ReplacingMergeTree", "AggregatingMergeTree", "SummingMergeTree", "VersionedCollapsingMergeTree":
		return true
	default:
		return false
	}
}

func independentEngine(engine string) bool {
	return independentLocalStorage(engine) || engine == "ReplicatedMergeTree" || engine == "Kafka" || engine == "Dictionary" || engine == "View" || engine == "MaterializedView"
}

type independentDefinition struct {
	name, engine     string
	query            string // prior database-qualified QUERY, if any
	generatedDBDDL   string // prior definition requiring exact server-derived regeneration
	bindings         map[string]string
	refreshEmpty     bool
	creationSettings []sqlfile.Setting
}

func (d independentDefinition) authored() bool {
	return len(d.bindings) != 0 || len(d.creationSettings) != 0 || d.refreshEmpty || d.query != ""
}

// independentBindingDefinition extracts model-owned expressions, not their
// current concrete values. The only exception to address-based binding is the
// generated database qualifier in a dictionary QUERY, checked separately.
func independentBindingDefinition(src, dbVar string, values Vars, cluster ...string) (independentDefinition, error) {
	return readIndependentDefinition(src, dbVar, values, false, cluster...)
}

func readIndependentDefinition(src, dbVar string, values Vars, allowGeneratedDB bool, cluster ...string) (independentDefinition, error) {
	sts := sqlfile.Statements(src)
	if len(sts) != 1 {
		return independentDefinition{}, fmt.Errorf("expected one CREATE definition")
	}
	c, ok := sqlfile.ParseCreate(sts[0])
	scan := sqlfile.ScanRefs(src)
	engine := scan.Engine
	if ok && c.Kind == sqlfile.Dictionary && sqlfile.SourceType(sts[0]) == "CLICKHOUSE" {
		engine = "Dictionary"
	}
	if ok && c.Kind == sqlfile.View {
		engine = "View"
	}
	if ok && c.Kind == sqlfile.MaterializedView {
		engine = "MaterializedView"
	}
	if !ok || (c.Kind != sqlfile.Table && c.Kind != sqlfile.Dictionary && c.Kind != sqlfile.View && c.Kind != sqlfile.MaterializedView) {
		return independentDefinition{}, fmt.Errorf("unsupported definition")
	}
	if c.OnCluster {
		// Accept only the configured ON CLUSTER clause, as emitted by dump.
		// Never silently move a previously authored table to another cluster.
		valid := false
		if len(cluster) == 1 && cluster[0] != "" {
			for i, token := range sts[0].Tokens {
				if i+2 < len(sts[0].Tokens) && token.Off >= c.End && token.Is("ON") && sts[0].Tokens[i+1].Is("CLUSTER") {
					valid = sts[0].Tokens[i+2].Text == sqlfile.QuoteString(cluster[0])
					break
				}
			}
		}
		if !valid {
			return independentDefinition{}, fmt.Errorf("unsupported ON CLUSTER clause")
		}
	}
	if engine == "ReplicatedMergeTree" {
		if err := independentKeeperFile(src, !c.OnCluster); err != nil {
			return independentDefinition{}, err
		}
	}
	d := independentDefinition{name: c.Name, engine: engine, bindings: make(map[string]string)}
	places := sqlfile.DefinitionPlaces(sts[0])
	d.refreshEmpty = c.Kind == sqlfile.MaterializedView && scan.Refresh && scan.Empty
	if c.Kind == sqlfile.Table {
		// Deliberately support one demonstrated CREATE-only setting first.
		// Its value must be explicit and literal, not a binding absent from
		// the canonical lock.
		const name = "allow_suspicious_low_cardinality_types"
		for _, setting := range sqlfile.TableSettings(sts[0]) {
			if setting.Name != name {
				continue
			}
			place, ok := places["setting."+name]
			if !ok || src[place.Off:place.End] != "1" {
				return independentDefinition{}, fmt.Errorf("creation-only setting %s requires explicit literal 1", name)
			}
			d.creationSettings = append(d.creationSettings, setting)
		}
	}
	for _, ph := range envsub.ScanAt(src) {
		if !ph.Valid {
			return independentDefinition{}, fmt.Errorf("malformed placeholder")
		}
		if _, ok := values[ph.Name]; !ok {
			return independentDefinition{}, fmt.Errorf("undefined variable %s", ph.Name)
		}
		found := false
		for address, place := range places {
			if ph.Off >= place.Off && ph.Off < place.End {
				d.bindings[address] = src[place.Off:place.End]
				found = true
				break
			}
		}
		if !found && engine == "Dictionary" && ph.Name == dbVar && dbVar != "" {
			for i, token := range sts[0].Tokens {
				if i > 0 && token.IsQuoted() && sts[0].Tokens[i-1].Is("QUERY") && ph.Off >= token.Off && ph.Off < token.End {
					d.query = token.Text
					found = true
					break
				}
			}
		}
		if !found && allowGeneratedDB && dbVar != "" && ph.Name == dbVar {
			// The dump can emit its database variable in positions that
			// are not author-owned binding addresses. Never transfer it
			// by value or invent an address: require the regenerated
			// definition itself to contain precisely the same SQL.
			d.generatedDBDDL = src
			found = true
		}
		if !found {
			return independentDefinition{}, fmt.Errorf("unsupported placeholder %s", ph.Name)
		}
	}
	if strings.Contains(src, "[HIDDEN]") {
		return independentDefinition{}, fmt.Errorf("masked definition is outside this slice")
	}
	return d, nil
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
