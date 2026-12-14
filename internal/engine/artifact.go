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
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The checks of the files as an artifact (docs/spec/CLI.md, "schema render"): schema/,
// schema.lock, data/ and the values of the environment give the whole schema, before
// anything is written.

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

// dataProblems are the reasons why the initial data of the selected modules is not
// whole or cannot be restored here.
func (r *run) dataProblems(ctx context.Context) ([]string, error) {
	tables := r.dataTables()
	var out []string
	after := make(map[string]map[string]string)
	for _, module := range r.order {
		m := r.p.Module(module)
		if m.Lock == nil {
			continue
		}
		for name, o := range m.Lock.Objects {
			after[name] = o.After
		}
		out = append(out, m.DataProblems()...)
	}
	if len(tables) == 0 {
		return out, nil
	}
	shards, err := r.checkShards(ctx)
	if err != nil {
		return nil, err
	}
	if shards != "" {
		out = append(out, shards)
	}
	for _, t := range tables {
		if why := r.unfitDataTable(t.m, t.name, t.m.Lock.Objects[t.name].DDL, after); why != "" {
			out = append(out, "initial data of "+t.name+": "+why)
		}
	}

	return out, nil
}
