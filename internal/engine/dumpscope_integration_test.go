//go:build integration

package engine_test

import (
	"bytes"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestDumpNeedsNoHistory (docs/spec/CLI.md, "schema dump"): a module with migrations, an
// invalid file too, or with a schema.lock that includes some, in the module or where the
// dump writes, is not dumped; neither is one whose files declare an object without its
// prefix, which no module would dump.
func TestDumpNeedsNoHistory(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	db := chtest.Database(t, env)
	execOK(t, db, env.SQL("CREATE TABLE t @on (id UInt64) ENGINE = MergeTree ORDER BY id"))
	bare := fstest.MapFS{"m/module.yaml": file("")}
	d, err := testEngine(t, env, db, bare).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	want(t, "migration", d.Lock.Migration, int64(0))
	dumped := withDump(bare, d)
	with := func(path, content string) fstest.MapFS {
		out := maps.Clone(dumped)
		out[path] = file(content)

		return out
	}
	lock := *d.Lock
	lock.Migration = 20260101000001
	for name, c := range map[string]struct {
		fsys fstest.MapFS
		opts []engine.RunOption
		want []string
	}{
		"a migration":          {with("m/migrations/20260101000001_t.sql", "SELECT 1"), nil, []string{"has migrations"}},
		"an invalid one":       {with("m/migrations/bad_name.sql", "SELECT 1"), nil, []string{"has migrations"}},
		"a lock of some":       {with("m/schema.lock", string(lock.Marshal())), nil, []string{"up to 20260101000001"}},
		"a lock of the output": {dumped, []engine.RunOption{engine.OutputFiles(nil, &lock, false)}, []string{"would replace"}},
		"another output":       {with("m/migrations/20260101000001_t.sql", "SELECT 1"), []engine.RunOption{engine.OutputFiles(nil, d.Lock, false)}, []string{"has migrations"}},
	} {
		_, err := testEngine(t, env, db, c.fsys).Dump(ctx, "m", c.opts...)
		t.Log(name)
		wantDumpRefused(t, err, append(c.want, "module m", "schema refresh")...)
	}
	_, err = testEngine(t, env, db, with("m/module.yaml", "prefix: m__\n")).Dump(ctx, "m")
	wantDumpRefused(t, err, "prefix m__", "t (m/schema/t.sql)")
}

// TestSplitIntoModules (docs/guides/MIGRATING.md): a database whose names share no prefix
// is split into modules by moving the files of one full dump: each module dumps what its
// files declare, the installed modules are the database, and a dump of each again
// changes nothing. A placeholder the author named and one of the first module's names are
// kept by the objects that moved.
func TestSplitIntoModules(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	db := chtest.Database(t, env)
	name := dbName(t, db)
	for _, s := range []string{
		"CREATE TABLE events @on (id UInt64) ENGINE = @replicated(events) ORDER BY id",
		"CREATE TABLE totals @on (id UInt64) ENGINE = @replicated(totals) ORDER BY id",
		"CREATE MATERIALIZED VIEW totals_mv @on TO totals AS SELECT id FROM events",
		"CREATE DICTIONARY names @on (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST '127.0.0.1' PORT 9000 " +
			"USER 'default' PASSWORD 'modhouse' DB '" + name + "' TABLE 'events')) LIFETIME(0) LAYOUT(FLAT())",
	} {
		execOK(t, db, env.SQL(s))
	}
	vars := engine.WithVars(engine.Vars{
		"CH_DB": name, "CH_PASSWORD": "modhouse", "core.names.source.host": "127.0.0.1", "core.names.source.port": "9000",
		"core.names.source.user": "default", "core.names.source.db": name,
	})
	//nolint:contextcheck // the database lives as long as the test
	dump := func(fsys fstest.MapFS, module string) fstest.MapFS {
		t.Helper()
		d, err := testEngine(t, env, db, fsys, vars).Dump(ctx, module)
		if err != nil {
			t.Fatalf("dump %s: %v", module, explain(err))
		}
		out := maps.Clone(fsys)
		for p := range fsys {
			if strings.HasPrefix(p, module+"/schema/") {
				delete(out, p)
			}
		}
		for _, f := range d.Files {
			out[module+"/schema/"+f.Path] = file(string(f.Content))
		}
		out[module+"/schema.lock"] = file(string(d.Lock.Marshal()))

		return out
	}
	fsys := dump(fstest.MapFS{"core/module.yaml": file("")}, "core")
	fsys["reports/module.yaml"] = file("depends_on: [core]\n")
	for _, object := range []string{"totals", "totals_mv", "names"} {
		from := "core/schema/" + object + ".sql"
		fsys["reports/schema/"+object+".sql"] = file(strings.ReplaceAll(string(fsys[from].Data),
			"${core.names.source.password}", "${CH_PASSWORD}"))
		delete(fsys, from)
	}
	for _, module := range []string{"core", "reports"} {
		fsys = dump(fsys, module)
	}
	want(t, "files", len(fsys), 2+2+4)
	if got := string(fsys["reports/schema/names.sql"].Data); !strings.Contains(got, "PORT ${core.names.source.port} ") ||
		!strings.Contains(got, "'${CH_PASSWORD}'") {
		t.Errorf("the moved dictionary:\n%s", got)
	}
	if lock := string(fsys["core/schema.lock"].Data); strings.Contains(lock, "totals") {
		t.Errorf("the lock of core keeps an object that moved:\n%s", lock)
	}
	again := dump(dump(fsys, "reports"), "core")
	for p, f := range fsys {
		if !bytes.Equal(again[p].Data, f.Data) {
			t.Errorf("%s dumped again:\n%s\nwas\n%s", p, again[p].Data, f.Data)
		}
	}
	fresh := chtest.Database(t, env)
	if _, err := testEngine(t, env, fresh, fsys, vars).InstallSchema(ctx); err != nil {
		t.Fatalf("schema install: %v", explain(err))
	}
	diffOK(t, db, fresh)
}
