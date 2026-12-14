package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The schema without the migration engine (docs/spec/CLI.md, "schema render", "schema
// install"): the plan of a fresh install, its schema files only, written as one SQL file
// or executed by the scheduler of install. No state table, no lock, no journal: who runs
// it owns the database and records its own history.

// ArtifactError is returned by Render and InstallSchema when schema/, schema.lock or the
// values of the environment cannot give the schema. Nothing is changed.
type ArtifactError struct {
	Problems []string
}

func (e *ArtifactError) Error() string {
	return "the schema cannot be installed from these files and values, nothing was changed:\n  " +
		strings.Join(e.Problems, "\n  ")
}

// Code is the code of the error (errcode).
func (*ArtifactError) Code() string { return "artifact_refused" }

// TargetNotEmptyError is returned by InstallSchema when the database has any object, also
// one equal to the schema, a detached one or a state table. Nothing is changed.
type TargetNotEmptyError struct {
	Database string
	Objects  []string
}

func (e *TargetNotEmptyError) Error() string {
	return "database " + e.Database + " is not empty (" + list(e.Objects) + "), nothing was changed: schema " +
		"install creates the schema of a new database only"
}

// Code is the code of the error (errcode).
func (*TargetNotEmptyError) Code() string { return "target_not_empty" }

// RenderedSchema is the result of Render.
type RenderedSchema struct {
	// File is where the SQL was written (set by the CLI).
	File     string   `json:"file"`
	Database string   `json:"database"`
	Modules  []string `json:"modules"`
	// Objects is the number of schema files, Statements of their statements: USE and SET
	// are not counted.
	Objects    int `json:"objects"`
	Statements int `json:"statements"`
	// Settings are the names of the settings the file sets for its session.
	Settings []string `json:"settings"`
	// SQL holds the values of the environment, secrets too.
	SQL string `json:"-"`
}

// Outcomes of InstallSchema.
const (
	// SchemaInstalled: every object is created and equals schema.lock, every table with
	// initial data has its rows.
	SchemaInstalled = "installed"
	// SchemaIncomplete: statements may have run and the schema is not proven; the database
	// is of no use.
	SchemaIncomplete = "incomplete"
)

// SchemaInstall is the result of InstallSchema once it may have changed the database.
type SchemaInstall struct {
	Database string   `json:"database"`
	Outcome  string   `json:"outcome"`
	Modules  []string `json:"modules"`
	// Objects is the number of objects of the schema.
	Objects int `json:"objects"`
	// InitialData are the tables whose rows are restored and compared.
	InitialData []DataTable `json:"initial_data,omitempty"`
}

// Render returns the schema of the selected modules as one SQL file for the database of
// the connection: the statements a fresh install would run one by one, in its order,
// after the database and the settings of the session. session are the settings of the
// connection itself (the DSN). The database is only read.
func (e *Engine) Render(ctx context.Context, session map[string]string, opts ...RunOption) (*RenderedSchema, error) {
	r, plan, err := e.planSchema(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err := refuseInitialData(r.p, r.order); err != nil {
		return nil, err
	}
	settings := r.renderSettings(session)
	if err := r.checkNested(ctx, plan); err != nil {
		return nil, err
	}
	if err := r.preflight(ctx, plan.scripts(), r.externals(plan)); err != nil {
		return nil, err
	}
	out := &RenderedSchema{
		Database: r.srv.Database, Modules: r.order, Settings: slices.Sorted(maps.Keys(settings)),
	}
	var b strings.Builder
	b.WriteString("-- Written by modhouse schema render for one environment: it may hold secrets.\n" +
		"-- Run every statement in this order in one session, stop at the first error.\n" +
		"USE " + sqlfile.QuoteName(out.Database) + ";\n")
	for _, name := range out.Settings {
		b.WriteString("SET " + name + " = " + sqlfile.QuoteString(settings[name]) + ";\n")
	}
	for _, f := range proofFiles(plan) {
		out.Objects++
		b.WriteString("\n-- " + f.Path + "\n")
		for _, text := range sqlfile.UpTexts(f.SQL) {
			out.Statements++
			b.WriteString(text + ";\n")
		}
	}
	out.SQL = b.String()

	return out, nil
}

// InstallSchema creates the schema of the selected modules in the empty database of the
// connection, with the order, the parallelism (WithParallel) and the checks of a fresh
// install, compares every object with schema.lock, then restores the initial data. It writes no state and takes no
// lock: nothing else may use the database meanwhile. The result is nil while nothing can
// have changed.
func (e *Engine) InstallSchema(ctx context.Context, opts ...RunOption) (*SchemaInstall, error) {
	r, plan, err := e.planSchema(ctx, opts)
	if err != nil {
		return nil, err
	}
	// A statement of a killed run still in the queue of the cluster would come later.
	if err := r.awaitDDL(ctx); err != nil {
		return nil, err
	}
	if err := r.checkNested(ctx, plan); err != nil {
		return nil, err
	}
	if err := r.preflight(ctx, plan.scripts(), r.externals(plan)); err != nil {
		return nil, err
	}
	if err := r.checkEmpty(ctx); err != nil {
		return nil, err
	}
	out := &SchemaInstall{
		Database: r.srv.Database, Outcome: SchemaIncomplete, Modules: r.order, Objects: len(proofFiles(plan)),
	}
	if err := r.applySchema(ctx, plan); err != nil {
		return out, fmt.Errorf("the database is left incomplete, create it anew: %w", err)
	}
	if err := r.proveSchema(ctx); err != nil {
		return out, fmt.Errorf("the installed schema is not proven, create the database anew: %w", err)
	}
	if out.InitialData, err = r.restoreData(ctx); err != nil {
		return out, fmt.Errorf("the initial data is not restored, create the database anew: %w", err)
	}
	out.Outcome = SchemaInstalled

	return out, nil
}

// applySchema runs the schema files of the plan as install does: module by module, level
// by level, then the tail one by one.
func (r *run) applySchema(ctx context.Context, plan *Plan) error {
	rn := r.runner()
	for _, mp := range plan.Modules {
		if err := r.applyFiles(ctx, rn, mp.Schema, r.parallel()); err != nil {
			return err
		}
	}

	return r.applyFiles(ctx, rn, plan.Tail.Objects, 1)
}

// planSchema plans the schema files of the selected modules as a bootstrap, once they
// and the values of the environment are known to give the whole schema.
func (e *Engine) planSchema(ctx context.Context, opts []RunOption) (*run, *Plan, error) {
	r, err := e.begin(ctx, opts, artifact)
	if err != nil {
		return nil, nil, err
	}
	r.stateless, r.srv.EveryReplica = true, true
	problems := r.artifactProblems()
	data, err := r.dataProblems(ctx)
	if err != nil {
		return nil, nil, err
	}
	if problems = append(problems, data...); len(problems) > 0 {
		return nil, nil, &ArtifactError{Problems: problems}
	}
	plan := &Plan{Mode: ModeFresh, Tail: &TailPlan{}}
	for _, name := range r.order {
		plan.Modules = append(plan.Modules, &ModulePlan{Name: name, Action: ActionBootstrap, hasSchema: true})
	}
	if err := r.planObjects(plan, r.order); err != nil {
		return nil, nil, err
	}
	if problems := r.sqlProblems(plan); len(problems) > 0 {
		return nil, nil, &ArtifactError{Problems: problems}
	}

	return r, plan, nil
}

// artifactProblems are the reasons why the files of the selected modules are no whole
// schema: no lock, migrations the lock does not include (nothing here runs them), a
// reference to an object no selected module has.
func (r *run) artifactProblems() []string {
	var out []string
	in := make(map[string]bool)
	for _, name := range r.order {
		for _, n := range r.declaredNames(r.p.Module(name)) {
			in[n] = true
		}
	}
	if len(in) == 0 {
		return []string{"the selected modules have no schema files"}
	}
	for _, name := range r.order {
		m := r.p.Module(name)
		switch {
		case len(m.Schema) == 0 && m.LastMigration() == 0:
			continue
		case len(m.Schema) == 0:
			out = append(out, "module "+name+" has migrations and no schema files: run schema refresh")

			continue
		case m.Lock == nil:
			out = append(out, "module "+name+" has no schema.lock")

			continue
		}
		for _, mig := range staleLockMigrations(m) {
			out = append(out, "schema.lock does not include migration "+mig+": run schema refresh")
		}
		for _, obj := range slices.Sorted(maps.Keys(m.Lock.Objects)) {
			for _, to := range slices.Sorted(maps.Keys(m.Lock.Objects[obj].After)) {
				if !in[to] && !strings.Contains(to, ".") {
					out = append(out, name+"/"+obj+" references "+to+", which no selected module has")
				}
			}
		}
	}

	return out
}

// sqlProblems are the reasons why the SQL of the plan would not create the objects of
// its files: a value that changes the statements, a hidden value, a statement that is no
// CREATE, a database variable that is not the target database.
func (r *run) sqlProblems(plan *Plan) []string {
	var out []string
	dbVar := r.e.opts.dump.DatabaseVar
	db, _ := r.e.lookup()(dbVar)
	named := false
	for _, f := range proofFiles(plan) {
		if err := sqlfile.CheckRefreshExpansion(f.Source, f.SQL, dbVar, db); err != nil {
			out = append(out, f.Path+": "+err.Error())
		}
		if hiddenLiteral(f.SQL) {
			out = append(out, f.Path+": holds '[HIDDEN]', not the value the server hides: write a variable there")
		}
		for _, st := range sqlfile.Statements(f.SQL) {
			if _, ok := sqlfile.ParseCreateOf(st, (&File{Path: f.Path}).Stem()); !ok && st.Section == sqlfile.Up {
				out = append(out, fmt.Sprintf("%s:%d: %s is not the CREATE of the object",
					f.Path, st.Line, st.Keyword(0)))
			}
		}
		named = named || slices.ContainsFunc(envsub.Scan(f.Source), func(ph envsub.Placeholder) bool {
			return ph.Name == dbVar
		})
	}
	if named && db != r.srv.Database {
		out = append(out, fmt.Sprintf("${%s} (dump.database_var) is not the database of the connection, %s: the "+
			"objects would read another database", dbVar, r.srv.Database))
	}

	return out
}

// checkNested refuses a session that flattens the Nested columns the lock has: the same
// text would create arrays.
func (r *run) checkNested(ctx context.Context, plan *Plan) error {
	var nested []string
	for _, mp := range plan.Modules {
		if l := r.p.Module(mp.Name).Lock; l != nil {
			for name, o := range l.Objects {
				if o.Kind == "table" && ddl.HasNested(o.DDL) {
					nested = append(nested, mp.Name+"/"+name)
				}
			}
		}
	}
	if len(nested) == 0 {
		return nil
	}
	on, err := chsql.Set(clickhouse.Context(ctx, clickhouse.WithSettings(r.e.opts.ddlSettings)), r.e.db,
		"SELECT name FROM system.settings WHERE name = 'flatten_nested' AND value = '1'")
	if err != nil {
		return fmt.Errorf("read flatten_nested: %w", err)
	}
	if len(on) == 0 {
		return nil
	}
	slices.Sort(nested)

	return &ArtifactError{Problems: []string{
		"flatten_nested is 1, and would turn the Nested columns of " + list(nested) +
			" into arrays: set flatten_nested: 0 in connection.settings",
	}}
}

// defaultDDLSettings are settings of every statement of modhouse that a file of CREATE
// statements does not need.
var defaultDDLSettings = []string{"database_atomic_wait_for_drop_and_detach_synchronously", "alter_sync"}

// renderSettings are the settings the statements of install have and those of the
// session: what an executor has to set to run them alike.
func (r *run) renderSettings(session map[string]string) map[string]string {
	out := maps.Clone(session)
	if out == nil {
		out = make(map[string]string)
	}
	configured := r.e.opts.topology.Settings
	for k, v := range r.runner().Settings {
		if _, set := configured[k]; set || !slices.Contains(defaultDDLSettings, k) {
			out[k] = fmt.Sprint(v)
		}
	}

	return out
}

// checkEmpty refuses a database that has any object on any replica: hidden .inner
// tables, detached tables and state tables too. A replica that does not answer, or one
// without the database, is an error, also in a Replicated database.
func (r *run) checkEmpty(ctx context.Context) error {
	from := func(table string) string { return "system." + table }
	if r.srv.Cluster != "" {
		from = func(table string) string {
			return "clusterAllReplicas(" + sqlfile.QuoteString(r.srv.Cluster) + ", system." + table + ")"
		}
		replicas, err := r.srv.CheckReplicas(ctx, r.e.db)
		if err != nil {
			return err
		}
		ctx = r.srv.AllReplicas(ctx)
		var have uint64
		q := "SELECT uniqExact(_shard_num) FROM " + from("databases") + " WHERE name = ?"
		if err := r.e.db.QueryRowContext(ctx, q, r.srv.Database).Scan(&have); err != nil {
			return fmt.Errorf("read the databases of all replicas: %w", err)
		}
		if have != replicas {
			return &PreflightError{Problems: []server.Problem{server.Problem(fmt.Sprintf(
				"database %s does not exist on %d replica(s) of %s", r.srv.Database, replicas-have, r.srv.Cluster))}}
		}
	}
	found, err := chsql.Set(ctx, r.e.db, "SELECT name FROM "+from("tables")+" WHERE database = ? AND NOT is_temporary "+
		"UNION ALL SELECT concat(table, ' (detached)') FROM "+from("detached_tables")+" WHERE database = ?",
		r.srv.Database, r.srv.Database)
	if err != nil {
		return fmt.Errorf("read the objects of %s: %w", r.srv.Database, err)
	}
	if len(found) > 0 {
		return &TargetNotEmptyError{Database: r.srv.Database, Objects: slices.Sorted(maps.Keys(found))}
	}

	return nil
}

// proveSchema compares the database with the files on every replica the configuration
// names: every object where it should be and alike, equal to schema.lock, and no object
// besides them anywhere.
func (r *run) proveSchema(ctx context.Context) error {
	placement, err := r.catalog(ctx)
	if err != nil {
		return err
	}
	if rep := r.placementReport(placement); !rep.OK() {
		return &VerifyError{Report: rep}
	}
	if err := r.checkLocks(ctx, r.order, nil); err != nil {
		return err
	}
	declared := make(map[string]bool)
	for _, name := range r.order {
		for _, n := range r.declaredNames(r.p.Module(name)) {
			declared[n] = true
		}
	}
	out := &SchemaLockError{}
	for _, name := range slices.Sorted(maps.Keys(placement.Hosts)) {
		if !declared[name] && !replacementTableName.MatchString(name) {
			out.Mismatched = append(out.Mismatched, name+" (created by something else meanwhile)")
		}
	}
	differ, err := r.differingReplicas(ctx)
	if err != nil {
		return err
	}
	for _, n := range differ {
		out.Mismatched = append(out.Mismatched, n+" (differs between replicas)")
	}
	if len(out.Mismatched) > 0 {
		return out
	}

	return nil
}

// catalog returns where every object of the database exists, of every replica the
// configuration names.
func (r *run) catalog(ctx context.Context) (*ddl.Placement, error) {
	if r.srv.Cluster == "" {
		tables, err := ddl.Tables(ctx, r.e.db)
		if err != nil {
			return nil, err
		}
		all := make(map[string]bool, len(tables))
		for _, t := range tables {
			all[t.Name] = true
		}

		return singlePlacement(all), nil
	}
	replicas, err := r.srv.CheckReplicas(ctx, r.e.db)
	if err != nil {
		return nil, err
	}
	p, err := r.placement(ctx)
	if err != nil {
		return nil, err
	}
	if p.Replicas != int(replicas) { //nolint:gosec // a number of servers
		return nil, fmt.Errorf("%w: %d of %d", server.ErrReplicaGone, p.Replicas, replicas)
	}

	return p, nil
}

// differingReplicas returns the objects whose definitions are not the same on the
// replicas that have them, as canonical DDL.
func (r *run) differingReplicas(ctx context.Context) ([]string, error) {
	if r.srv.Cluster == "" {
		return nil, nil
	}
	texts, err := ddl.ReplicaDDL(ctx, r.e.db, r.srv.Cluster, r.srv.Database)
	if err != nil {
		return nil, err
	}
	k, err := ddl.NewCanonicalizer(ctx, r.e.db, nil)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		same, err := sameDDL(ctx, k, texts[name])
		if err != nil {
			return nil, fmt.Errorf("compare %s of the replicas: %w", name, err)
		}
		if !same {
			out = append(out, name)
		}
	}

	return out, nil
}

// sameDDL reports whether the DDLs of an object, as servers print them, are one definition.
func sameDDL(ctx context.Context, k *ddl.Canonicalizer, ddls []string) (bool, error) {
	first, err := k.Canonical(ctx, ddls[0])
	if err != nil {
		return false, err
	}
	for _, d := range ddls[1:] {
		c, err := k.Canonical(ctx, d)
		if err != nil {
			return false, err
		}
		if same, err := k.Same(ctx, first, c); err != nil || !same {
			return false, err
		}
	}

	return true, nil
}
