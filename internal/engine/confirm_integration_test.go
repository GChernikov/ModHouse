//go:build integration

package engine_test

import (
	"reflect"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestRefreshConfirmsEdges (docs/research/DWH_LAYERS.md, "Edges confirmed by the
// server"): schema.lock lists as unconfirmed the references the server records nowhere
// (dictGet in a view, the destination of a Buffer), not those it does (the tables a
// DESCRIBE of a view reads, the table an MV fires on and the target it writes into, the
// source of a dictionary); it records the table functions a view reads and whether the
// outer query of an MV aggregates, by the aggregate functions of the server.
func TestRefreshConfirmsEdges(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	f := func(s string) *fstest.MapFile { return file(env.SQL(s)) }
	fsys := fstest.MapFS{
		"m/schema/t.sql":   f("CREATE TABLE IF NOT EXISTS t@on (id UInt64, v String) ENGINE = MergeTree ORDER BY id"),
		"m/schema/tgt.sql": f("CREATE TABLE IF NOT EXISTS tgt@on (id UInt64, v String) ENGINE = MergeTree ORDER BY id"),
		"m/schema/agg.sql": f("CREATE TABLE IF NOT EXISTS agg@on (id UInt64, n UInt64) " +
			"ENGINE = SummingMergeTree ORDER BY id"),
		"m/schema/d.sql": f("CREATE DICTIONARY IF NOT EXISTS d@on (id UInt64, v String) PRIMARY KEY id\n" +
			"SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${CH_PASSWORD}' QUERY 'SELECT id, v FROM ${CH_DB}.t'))\n" +
			"LIFETIME(0) LAYOUT(FLAT())"),
		"m/schema/v_dict.sql": f("CREATE VIEW IF NOT EXISTS v_dict@on AS SELECT id, dictGet('d', 'v', id) AS x FROM t"),
		"m/schema/v_tf.sql":   f("CREATE VIEW IF NOT EXISTS v_tf@on AS SELECT number FROM numbers(3)"),
		"m/schema/mv.sql":     f("CREATE MATERIALIZED VIEW IF NOT EXISTS mv@on TO tgt AS SELECT id, v FROM t"),
		"m/schema/mv_agg.sql": f("CREATE MATERIALIZED VIEW IF NOT EXISTS mv_agg@on TO agg AS " +
			"SELECT id, count() AS n FROM t GROUP BY id"),
		"m/schema/b.sql": f("CREATE TABLE IF NOT EXISTS b@on AS tgt " +
			"ENGINE = Buffer(currentDatabase(), 'tgt', 1, 10, 100, 10000, 1000000, 10000000, 100000000)"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	db := chtest.Database(t, env)
	d, err := one(testEngine(t, env, db, fsys).RefreshSchemas(ctx, engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	type entry struct {
		after          map[string]string
		unconfirmed    []string
		tableFunctions []string
		aggregates     bool
	}
	for name, want := range map[string]entry{
		"v_dict": {after: map[string]string{"t": "ref", "d": "dict"}, unconfirmed: []string{"d"}},
		"v_tf":   {tableFunctions: []string{"numbers"}},
		"mv":     {after: map[string]string{"t": "fires_on", "tgt": "to"}},
		"mv_agg": {after: map[string]string{"t": "fires_on", "agg": "to"}, aggregates: true},
		"b":      {after: map[string]string{"tgt": "engine"}, unconfirmed: []string{"tgt"}},
		"d":      {after: map[string]string{"t": "source"}},
	} {
		o := d.Lock.Objects[name]
		got := entry{after: o.After, unconfirmed: o.Unconfirmed, tableFunctions: o.TableFunctions, aggregates: o.Aggregates}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
}
