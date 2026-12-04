//go:build integration

package engine_test

import (
	"bytes"
	"database/sql"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestRefreshParametrisation: a migration that changes only the placeholders of an
// object, not its DDL with the values of the run (A and B both 'x'), still changes its
// file and lock entry; a CREATE IF NOT EXISTS that does nothing does not. A fresh
// install of the result with other values equals the upgrade.
func TestRefreshParametrisation(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	f := func(s string) *fstest.MapFile { return file(env.SQL(s)) }
	table := func(name, a, b string) string {
		return "CREATE TABLE IF NOT EXISTS " + name + "@on (id UInt64, a String DEFAULT '" + a +
			"', b String DEFAULT '" + b + "') ENGINE = MergeTree ORDER BY id"
	}
	newEngine := func(db *sql.DB, fsys fstest.MapFS, a, b string) *engine.Engine {
		opts := []engine.Option{
			engine.WithAppliedBy("test"), scratchDatabases(t, env),
			engine.WithVars(engine.Vars{"CH_DB": "unused", "A": a, "B": b}),
			engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}),
		}
		if env.IsCluster() {
			opts = append(opts, engine.WithTopology(engine.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
		}
		eng, err := engine.New(db, fsys, opts...)
		if err != nil {
			t.Fatal(err)
		}

		return eng
	}
	fsys := fstest.MapFS{
		"m/schema/lit2ph.sql":                  f(table("lit2ph", "x", "-")),
		"m/schema/ph2lit.sql":                  f(table("ph2lit", "${A}", "-")),
		"m/schema/a2b.sql":                     f(table("a2b", "${A}", "-")),
		"m/schema/swap.sql":                    f(table("swap", "${A}", "${B}")),
		"m/schema/noop.sql":                    f(table("noop", "${A}", "-")),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	first, err := one(newEngine(chtest.Database(t, env), fsys, "x", "x").RefreshSchemas(ctx, engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	base := withDump(fsys, first)
	redefine := func(name, a, b string) string {
		return env.SQL("DROP TABLE IF EXISTS "+name+"@on SYNC;\n"+table(name, a, b)) + ";\n"
	}
	head := maps.Clone(base)
	head["m/migrations/20260102000000_params.sql"] = file(redefine("lit2ph", "${A}", "-") +
		redefine("ph2lit", "x", "-") + redefine("a2b", "${B}", "-") + redefine("swap", "${B}", "${A}") +
		env.SQL(table("noop", "${B}", "-")) + ";\n")
	second, err := one(newEngine(chtest.Database(t, env), head, "x", "x").RefreshSchemas(ctx, engine.BaseFS(base),
		engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		"lit2ph": {"${A}", "-"}, "ph2lit": {"x", "-"}, "a2b": {"${B}", "-"}, "swap": {"${B}", "${A}"},
		"noop": {"${A}", "-"},
	}
	for _, df := range second.Files {
		w := want[df.Object]
		wantFile := env.SQL(table(df.Object, w[0], w[1]))
		got := strings.TrimSuffix(strings.TrimSpace(string(df.Content)), ";")
		entry := second.Lock.Objects[df.Object].DDL
		wantEntry := "DEFAULT '" + w[0] + "'"
		if got != wantFile || !strings.Contains(entry, wantEntry) || df.Verbatim != (df.Object == "noop") {
			t.Errorf("%s (verbatim %v):\nfile  %s\nwant  %s\nentry %s", df.Object, df.Verbatim, got, wantFile, entry)
		}
	}

	// A fresh install of the refreshed schema with A, B = 'y', 'z' equals the upgrade.
	columns := func(db *sql.DB) []string {
		return chtest.Strings(t, db, "SELECT concat(table, '.', name, ' ', default_expression) FROM system.columns "+
			"WHERE database = currentDatabase() AND name IN ('a', 'b') ORDER BY table, name")
	}
	up := chtest.Database(t, env)
	if _, err := newEngine(up, base, "y", "z").Install(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := newEngine(up, head, "y", "z").Install(ctx); err != nil {
		t.Fatal(err)
	}
	fresh := chtest.Database(t, env)
	if _, err := newEngine(fresh, withDump(head, second), "y", "z").Install(ctx); err != nil {
		t.Fatal(err)
	}
	if u, fr := columns(up), columns(fresh); strings.Join(u, "\n") != strings.Join(fr, "\n") {
		t.Errorf("upgrade:\n%s\nfresh install:\n%s", strings.Join(u, "\n"), strings.Join(fr, "\n"))
	}

	// A second refresh of the same history writes the same.
	again, err := one(newEngine(chtest.Database(t, env), head, "x", "x").RefreshSchemas(ctx, engine.BaseFS(base),
		engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again.Lock.Marshal(), second.Lock.Marshal()) {
		t.Errorf("a second refresh:\n%s\nfirst:\n%s", again.Lock.Marshal(), second.Lock.Marshal())
	}
	for i, df := range again.Files {
		if !bytes.Equal(df.Content, second.Files[i].Content) {
			t.Errorf("a second refresh changes %s:\n%s", df.Path, df.Content)
		}
	}

	// A refresh of the refreshed module, with other values, keeps every file verbatim.
	refreshed := withDump(head, second)
	third, err := one(newEngine(chtest.Database(t, env), refreshed, "y", "z").RefreshSchemas(ctx,
		engine.BaseFS(refreshed), engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	for _, df := range third.Files {
		if !df.Verbatim {
			t.Errorf("%s not kept verbatim:\n%s", df.Path, df.Content)
		}
	}
}
