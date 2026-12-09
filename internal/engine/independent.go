package engine

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// independentSchema is the first internal vertical slice of catalog-driven
// refresh. Its caller must provide a quiescent, disposable standalone source,
// an isolated scratch factory and the source's variable values. It supports
// one migration-free module, MergeTree and Kafka tables with visible bindings.
// It returns in-memory artifacts only, after a clean restore proof; it does not
// publish files, recover creation-only facts or run native graph/order probes.
// Unsupported object kinds, engines, credentials and scopes are refused.
func (e *Engine) independentSchema(ctx context.Context, vars Vars) (*Dump, Vars, error) {
	if e.db == nil {
		return nil, nil, ErrNoDatabase
	}
	if e.opts.scratch == nil {
		return nil, nil, ErrNoScratch
	}
	if e.opts.topology.IsCluster() || e.opts.topology.Replicated {
		return nil, nil, fmt.Errorf("independent schema: standalone topology required")
	}
	p, err := e.Load()
	if err != nil {
		return nil, nil, err
	}
	if len(p.Modules) != 1 || len(p.Modules[0].Migrations) != 0 {
		return nil, nil, fmt.Errorf("independent schema: exactly one module without native migrations required")
	}
	m := p.Modules[0]
	if len(m.DependsOn) != 0 || len(m.Objects) != 0 {
		return nil, nil, fmt.Errorf("independent schema: module dependencies and object policies are not supported yet")
	}
	var databaseEngine string
	if err := e.db.QueryRowContext(ctx, "SELECT engine FROM system.databases WHERE name = currentDatabase()").Scan(&databaseEngine); err != nil {
		return nil, nil, fmt.Errorf("independent schema: read database engine: %w", err)
	}
	if databaseEngine != "Atomic" {
		return nil, nil, fmt.Errorf("independent schema: Atomic database required")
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

	// Reserve names from every old file before allocating any new variable.
	allocator := PortableDump{used: make(map[string]bool)}
	for name := range values {
		allocator.used[name] = true
	}
	prior := make(map[string]independentDefinition)
	for _, f := range m.Schema {
		def, err := independentBindingDefinition(string(f.Content), values)
		if err != nil {
			return nil, nil, fmt.Errorf("independent schema: %s: %w", f.Path, err)
		}
		if _, exists := prior[def.name]; exists || def.name != f.Stem() {
			return nil, nil, fmt.Errorf("independent schema: duplicate or mismatched object definition in %s", f.Path)
		}
		prior[def.name] = def
		for _, expression := range def.bindings {
			for _, ph := range envsub.Scan(expression) {
				allocator.used[ph.Name] = true
			}
		}
	}

	facts, err := src.dumpFacts(ctx, p, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	for _, table := range facts.tables {
		if DefaultStateTables().Has(table.Name) || !independentEngine(table.Engine) {
			return nil, nil, fmt.Errorf("independent schema: unsupported source object %s", table.Name)
		}
	}
	d, err := src.dump(ctx, p, facts, m.Name, runOptions{}, nil)
	if err != nil {
		return nil, nil, err
	}
	if len(d.Files) != len(facts.tables) {
		return nil, nil, fmt.Errorf("independent schema: source contains objects outside module scope")
	}
	for _, name := range slices.Sorted(maps.Keys(prior)) {
		if _, exists := d.Lock.Objects[name]; !exists && len(prior[name].bindings) != 0 {
			return nil, nil, fmt.Errorf("independent schema: %s: authored object missing; explicitly remove or move its bindings", name)
		}
	}
	for i, f := range d.Files {
		content := string(f.Content)
		entry := d.Lock.Objects[f.Object]
		engine := sqlfile.ScanRefs(content).Engine
		found := ddl.PortableOf(f.Object, engine, content, dbVar)
		// Check every object, including old ones. This slice cannot establish
		// secret equality or recreate external resource/placement contracts.
		if found.Unclassified || len(found.Dependencies) != 0 || hiddenLiteral(content) || hiddenLiteral(entry.DDL) {
			return nil, nil, fmt.Errorf("independent schema: %s: unsupported or masked resource", f.Object)
		}
		for _, place := range found.Places {
			if place.Required {
				return nil, nil, fmt.Errorf("independent schema: %s: required secret or URL is outside this slice", f.Object)
			}
		}
		bindings := make(map[string]string)
		if old, exists := prior[f.Object]; exists {
			if old.engine != engine && len(old.bindings) != 0 {
				return nil, nil, fmt.Errorf("independent schema: %s: incompatible engine", f.Object)
			}
			bindings = old.bindings
		} else {
			for _, place := range found.Places {
				name := allocator.name(f.Object, place.Role)
				values[name] = place.Value
				bindings[place.Address] = "'${" + name + "}'"
			}
		}
		content, bindErr := ddl.Bind(content, bindings, false)
		if bindErr != nil {
			return nil, nil, fmt.Errorf("independent schema: %s: missing address %s", f.Object, bindErr.Address)
		}
		entry.DDL, bindErr = ddl.Bind(entry.DDL, bindings, true)
		if bindErr != nil {
			return nil, nil, fmt.Errorf("independent schema: %s: missing lock address %s", f.Object, bindErr.Address)
		}
		d.Files[i].Content = []byte(content)
		d.Lock.Objects[f.Object] = entry
	}

	// Check the staged project, not the previous schema or a subset of it.
	dumps := []*Dump{d}
	staged, err := writtenFS(src.fsys, p, dumps)
	if err != nil {
		return nil, nil, err
	}
	check := &Engine{db: src.db, fsys: staged, opts: src.opts}
	if err := check.CheckSchemaLock(ctx); err != nil {
		return nil, nil, fmt.Errorf("independent schema: source lock: %w", err)
	}
	// Use the existing lock-based fresh install, including its empty database
	// guard, source-shape checks and cleanup. Never mutate or drop source A.
	if _, err := src.installWritten(ctx, p, dumps, func(db *sql.DB) error {
		target := &Engine{db: db, fsys: staged, opts: src.opts}
		target, err := target.ForScratch(ctx)
		if err != nil {
			return err
		}
		if err := target.CheckSchemaLock(ctx); err != nil {
			return err
		}
		snapshot, err := facts.canonicalSchema(ctx)
		if err != nil {
			return err
		}
		report, err := diffFrom(ctx, src.db, db, snapshot)
		if err != nil {
			return err
		}
		if !report.OK() || len(report.Unverified) != 0 {
			return fmt.Errorf("independent schema: scratch catalog is not fully equivalent")
		}
		// Re-read the source at the end to detect visible drift. This is not
		// a transactional snapshot; quiescence is still a caller contract.
		report, err = Diff(ctx, src.db, db)
		if err != nil {
			return err
		}
		if !report.OK() || len(report.Unverified) != 0 {
			return fmt.Errorf("independent schema: source changed during proof")
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("independent schema: restore proof: %w", err)
	}
	return d, values, nil
}

func independentEngine(engine string) bool {
	return engine == "MergeTree" || engine == "Kafka"
}

type independentDefinition struct {
	name, engine string
	bindings     map[string]string
}

// independentBindingDefinition extracts model-owned expressions, not their
// current concrete values. In this table-only slice the database variable is
// allowed at the same supported addresses as any other binding.
func independentBindingDefinition(src string, values Vars) (independentDefinition, error) {
	sts := sqlfile.Statements(src)
	if len(sts) != 1 {
		return independentDefinition{}, fmt.Errorf("expected one CREATE TABLE")
	}
	c, ok := sqlfile.ParseCreate(sts[0])
	engine := sqlfile.ScanRefs(src).Engine
	if !ok || c.Kind != sqlfile.Table || c.OnCluster || !independentEngine(engine) {
		return independentDefinition{}, fmt.Errorf("unsupported definition")
	}
	d := independentDefinition{name: c.Name, engine: engine, bindings: make(map[string]string)}
	places := sqlfile.DefinitionPlaces(sts[0])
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
		if !found {
			return independentDefinition{}, fmt.Errorf("unsupported placeholder %s", ph.Name)
		}
	}
	if strings.Contains(src, "[HIDDEN]") {
		return independentDefinition{}, fmt.Errorf("masked definition is outside this slice")
	}
	return d, nil
}
