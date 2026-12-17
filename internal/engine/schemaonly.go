package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/runner"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The schema without the migration engine (docs/spec/CLI.md, "schema install", "schema
// render"): the plan of a fresh install, its schema files only, executed by the
// scheduler of install or written as one SQL file. No state table, no lock, no journal:
// who runs it owns the database and records its own history.

// TargetNotEmptyError is returned by InstallSchema when the database has any object on
// a replica, also one equal to the schema, a detached one or a state table. Nothing is
// changed.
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

// NoSchemaError is returned by InstallSchema and Render for selected modules that have
// migrations and no schema files: their schema is in the migrations, which they do not
// run.
type NoSchemaError struct {
	Modules []string
}

func (e *NoSchemaError) Error() string {
	return "modules with migrations and no schema/: " + list(e.Modules) + "; schema install and render create " +
		"the schema files only (run schema refresh, or install)"
}

// Code is the code of the error (errcode).
func (*NoSchemaError) Code() string { return "project_invalid" }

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
	// SchemaInstalled: every object is created where it should be and equals schema.lock.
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
}

// Render returns the schema of the selected modules as one SQL file for the database of
// the connection: the statements a fresh install would run, in its order, one by one,
// after the database and the settings of the session. The database is only read.
func (e *Engine) Render(ctx context.Context, opts ...RunOption) (*RenderedSchema, error) {
	r, plan, err := e.planSchema(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err := r.preflight(ctx, plan.scripts(), r.externals(plan)); err != nil {
		return nil, err
	}
	settings := r.runner().Settings
	out := &RenderedSchema{Database: r.srv.Database, Modules: r.order, Settings: slices.Sorted(maps.Keys(settings))}
	var b strings.Builder
	b.WriteString("-- Written by modhouse schema render for one environment: it may hold secrets.\n" +
		"-- Run every statement in this order in one session, stop at the first error.\n" +
		"USE " + sqlfile.QuoteName(out.Database) + ";\n")
	for _, name := range out.Settings {
		b.WriteString("SET " + name + " = " + sqlfile.QuoteString(fmt.Sprint(settings[name])) + ";\n")
	}
	out.Objects = len(proofFiles(plan))
	for _, f := range schemaInstallFiles(plan) {
		b.WriteString("\n-- " + f.Path + "\n")
		for _, text := range runner.Texts(f.SQL) {
			out.Statements++
			b.WriteString(text + "\n;\n")
		}
	}
	out.SQL = b.String()

	return out, nil
}

// InstallSchema creates the schema of the selected modules in the empty database of the
// connection, with the order, the parallelism and the checks of a fresh install, then
// proves it: every object where it should be, equal to schema.lock, and no other. It
// writes no state and takes no lock: nothing else may use the database meanwhile. The
// result is nil while nothing can have changed.
func (e *Engine) InstallSchema(ctx context.Context, opts ...RunOption) (*SchemaInstall, error) {
	r, plan, err := e.planSchema(ctx, opts)
	if err != nil {
		return nil, err
	}
	// A statement of a killed run still in the queue of the cluster would come later.
	if err := r.awaitDDL(ctx); err != nil {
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
	rn := r.runner()
	for _, mp := range plan.Modules {
		if err := r.applyFiles(ctx, rn, mp.Schema, r.parallel()); err != nil {
			return out, fmt.Errorf("the database is left incomplete, create it anew: %w", err)
		}
	}
	if err := r.applyFiles(ctx, rn, plan.initialData, 1); err != nil {
		return out, fmt.Errorf("the database is left incomplete, create it anew: %w", err)
	}
	if err := r.verifyInitialData(ctx, plan.initialData); err != nil {
		return out, fmt.Errorf("the database is left incomplete, create it anew: %w", err)
	}
	if err := r.applyFiles(ctx, rn, plan.Tail.Objects, 1); err != nil {
		return out, fmt.Errorf("the database is left incomplete, create it anew: %w", err)
	}
	if err := r.proveSchema(ctx); err != nil {
		return out, fmt.Errorf("the installed schema is not proven, create the database anew: %w", err)
	}
	out.Outcome = SchemaInstalled

	return out, nil
}

// planSchema plans the schema files of the selected modules as a bootstrap; their
// migrations are not read.
func (e *Engine) planSchema(ctx context.Context, opts []RunOption) (*run, *Plan, error) {
	r, err := e.begin(ctx, opts, validated)
	if err != nil {
		return nil, nil, err
	}
	r.stateless = true
	var noSchema []string
	plan := &Plan{Mode: ModeFresh, Tail: &TailPlan{}}
	for _, name := range r.order {
		m := r.p.Module(name)
		if len(m.Migrations) > 0 && len(m.SchemaFiles()) == 0 {
			noSchema = append(noSchema, name)
		}
		plan.Modules = append(plan.Modules, &ModulePlan{
			Name: name, Action: ActionBootstrap, hasSchema: len(m.SchemaFiles()) > 0,
		})
	}
	if len(noSchema) > 0 {
		return nil, nil, &NoSchemaError{Modules: noSchema}
	}
	if err := r.planObjects(plan, r.order); err != nil {
		return nil, nil, err
	}

	if err := r.planInitialData(ctx, plan); err != nil {
		return nil, nil, err
	}

	return r, plan, nil
}

// checkEmpty refuses a database that has any object on any replica of the cluster
// (hidden .inner tables, detached tables and state tables too), or that a replica does
// not have.
func (r *run) checkEmpty(ctx context.Context) error {
	tables, detached, databases := "system.tables", "system.detached_tables", "system.databases"
	replicas := uint64(1)
	if c := r.srv.Cluster; c != "" {
		ctx = r.srv.AllReplicas(ctx)
		on := func(t string) string { return "clusterAllReplicas(" + sqlfile.QuoteString(c) + ", " + t + ")" }
		tables, detached, databases = on(tables), on(detached), on(databases)
		if err := r.e.db.QueryRowContext(ctx, "SELECT count() FROM system.clusters WHERE cluster = ?", c).
			Scan(&replicas); err != nil {
			return fmt.Errorf("read the replicas of %s: %w", c, err)
		}
	}
	var have uint64
	if err := r.e.db.QueryRowContext(ctx, "SELECT count() FROM "+databases+" WHERE name = ?", r.srv.Database).
		Scan(&have); err != nil {
		return fmt.Errorf("read the databases of the replicas: %w", err)
	}
	if have != replicas {
		return &PreflightError{Problems: []server.Problem{server.Problem(fmt.Sprintf(
			"database %s exists on %d of %d replica(s)", r.srv.Database, have, replicas))}}
	}
	found, err := chsql.Set(ctx, r.e.db, "SELECT name FROM "+tables+" WHERE database = ? AND NOT is_temporary "+
		"UNION ALL SELECT concat(table, ' (detached)') FROM "+detached+" WHERE database = ?",
		r.srv.Database, r.srv.Database)
	if err != nil {
		return fmt.Errorf("read the objects of %s: %w", r.srv.Database, err)
	}
	if len(found) > 0 {
		return &TargetNotEmptyError{Database: r.srv.Database, Objects: slices.Sorted(maps.Keys(found))}
	}

	return nil
}

// proveSchema compares the database with the files: every object where it should be
// (verify), equal to schema.lock, and no other object but those of dump.exclude.
func (r *run) proveSchema(ctx context.Context) error {
	rep, err := r.verify(ctx)
	if err != nil {
		return err
	}
	if !rep.OK() {
		return &VerifyError{Report: rep}
	}
	if err := r.checkLocks(ctx, r.order, nil); err != nil {
		return err
	}
	tables, err := chsql.Set(ctx, r.e.db, "SELECT name FROM system.tables WHERE database = currentDatabase() "+
		"AND NOT is_temporary AND NOT startsWith(name, '.inner')")
	if err != nil {
		return err
	}
	declared := make(map[string]bool)
	for _, name := range r.order {
		for _, o := range r.declaredNames(r.p.Module(name)) {
			declared[o] = true
		}
	}
	out := &SchemaLockError{}
	for _, name := range slices.Sorted(maps.Keys(tables)) {
		if !declared[name] && !replacementTableName.MatchString(name) && !excluded(name, r.e.opts.dump.Exclude) {
			out.Mismatched = append(out.Mismatched, name+" (created by something else meanwhile)")
		}
	}
	if len(out.Mismatched) > 0 {
		return out
	}

	return nil
}
