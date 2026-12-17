//go:build integration

package engine_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
)

// wantDumpRefused checks that err is a refusal of a dump that names want.
func wantDumpRefused(t *testing.T, err error, want ...string) {
	t.Helper()
	var e *engine.DumpRefusedError
	if !errors.As(err, &e) || errcode.Code(err) != "dump_refused" || !errcode.IsFinding(errcode.Code(err)) {
		t.Fatalf("want %T, got %v", e, err)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the error does not name %q: %v", w, err)
		}
	}
}

// keptDB is a database with two Kafka tables of one broker (second: that of q2) and a
// dictionary.
func keptDB(t *testing.T, env chtest.Env, second string) *engineDB {
	t.Helper()
	db := chtest.Database(t, env)
	name := dbName(t, db)
	for _, s := range []string{
		"CREATE TABLE c (id UInt64, n String) ENGINE = MergeTree ORDER BY id",
		"CREATE DICTIONARY d (id UInt64, n String) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' PASSWORD " +
			"'modhouse' DB '" + name + "' TABLE 'c')) LIFETIME(0) LAYOUT(FLAT())",
		kafkaTable("q1", "a:9092", "dev.orders", "g"), kafkaTable("q2", second, "dev.returns", "g"),
	} {
		execOK(t, db, s)
	}

	return &engineDB{fs: func(files map[string]string) fstest.MapFS {
		out := fstest.MapFS{"m/module.yaml": file("")}
		for n, s := range files {
			out["m/schema/"+n+".sql"] = file(s)
		}

		return out
	}, dump: func(t *testing.T, fsys fstest.MapFS, vars engine.Vars) (*engine.Dump, error) {
		t.Helper()
		vars = maps.Clone(vars)
		if vars == nil {
			vars = engine.Vars{}
		}
		vars["CH_DB"] = name

		return testEngine(t, env, db, fsys, engine.WithVars(vars),
			engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"})).Dump(t.Context(), "m")
	}}
}

type engineDB struct {
	fs   func(files map[string]string) fstest.MapFS
	dump func(t *testing.T, fsys fstest.MapFS, vars engine.Vars) (*engine.Dump, error)
}

func kafkaTable(name, brokers, topic, group string) string {
	return "CREATE TABLE IF NOT EXISTS " + name + " (s String) ENGINE = Kafka SETTINGS kafka_broker_list = '" +
		brokers + "', kafka_topic_list = '" + topic + "', kafka_group_name = '" + group +
		"', kafka_format = 'JSONEachRow'"
}

// TestPortableKeepsBindings (docs/spec/CLI.md, "schema dump", previous files): the
// placeholders of the author are put back by their place, and refused where one variable
// cannot give the live values; the other places get the names of their place.
func TestPortableKeepsBindings(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough: the binding does not depend on the topology")
	}
	same := keptDB(t, env, "a:9092")
	differ := keptDB(t, env, "b:9092")
	variables := func(d *engine.Dump) []string {
		out := make([]string, 0, len(d.Portable.Variables))
		for _, v := range d.Portable.Variables {
			out = append(out, v.Object+" "+v.Place+" "+v.Name+"="+v.Value+map[bool]string{true: " required"}[v.Required])
		}
		slices.Sort(out)

		return out
	}
	t.Run("a file that is the object", func(t *testing.T) {
		t.Parallel()
		files := map[string]string{
			// one variable at two tables, a template, a group that became a variable
			"q1": "-- of ${TEAM}\n" + kafkaTable("q1", "${BROKERS}", "${TOPIC_PREFIX}orders", "${GROUP}"),
			"q2": kafkaTable("q2", "${BROKERS}", "dev.returns", "g"),
			"d": "CREATE DICTIONARY IF NOT EXISTS d (id UInt64, n String) PRIMARY KEY id SOURCE(CLICKHOUSE(USER " +
				"'${DICT_USER}' PASSWORD '${DICT_PW}' DB '${CH_DB}' TABLE 'c')) LIFETIME(0) LAYOUT(FLAT())",
		}
		d, err := same.dump(t, same.fs(files), engine.Vars{"TOPIC_PREFIX": "dev."})
		if err != nil {
			t.Fatal(err)
		}
		want(t, "variables", variables(d), []string{
			"d source.password DICT_PW= required", "d source.user DICT_USER=default",
			"q1 setting.kafka_broker_list BROKERS=a:9092", "q1 setting.kafka_group_name GROUP=g",
			"q1 setting.kafka_topic_list TOPIC_PREFIX=", "q2 setting.kafka_broker_list BROKERS=a:9092",
		})
		want(t, "dropped", len(d.Portable.Dropped), 0)
		for _, f := range d.Files {
			if text, ok := files[f.Object]; ok != f.Verbatim || ok && text != string(f.Content) {
				t.Errorf("%s, kept %v:\n%s", f.Path, f.Verbatim, f.Content)
			}
		}
		// Every file of the dump is the object for the next one, the lock the same.
		again, err := same.dump(t, withDump(same.fs(nil), d), engine.Vars{"TOPIC_PREFIX": "dev."})
		if err != nil {
			t.Fatal(err)
		}
		for i, f := range again.Files {
			want(t, f.Path, string(f.Content), string(d.Files[i].Content))
			want(t, f.Path+" kept", f.Verbatim, true)
		}
		want(t, "lock", string(again.Lock.Marshal()), string(d.Lock.Marshal()))
		// A variable renamed in a file is renamed in the lock.
		renamed := withDump(same.fs(nil), again)
		renamed["m/schema/q2.sql"] = file(strings.ReplaceAll(files["q2"], "BROKERS", "KAFKA"))
		if again, err = same.dump(t, renamed, engine.Vars{"TOPIC_PREFIX": "dev."}); err != nil {
			t.Fatal(err)
		}
		if l := again.Lock.Objects["q2"].DDL; !strings.Contains(l, "'${KAFKA}'") || strings.Contains(l, "BROKERS") {
			t.Errorf("the lock of q2: %s", l)
		}
	})
	t.Run("shared with files this dump does not write", func(t *testing.T) {
		t.Parallel()
		q1 := kafkaTable("q1", "${BROKERS}", "dev.orders", "g")
		for name, c := range map[string]struct {
			db       *engineDB
			conflict bool
		}{"one value": {same, false}, "two values": {differ, true}} {
			fsys := c.db.fs(map[string]string{"q1": q1})
			fsys["other/schema/q2.sql"] = file(kafkaTable("q2", "${BROKERS}", "${OTHER}returns", "g"))
			d, err := c.db.dump(t, fsys, nil)
			if c.conflict {
				wantDumpRefused(t, err, "q2 [setting.kafka_broker_list]", "${BROKERS}")
			} else if err != nil || slices.ContainsFunc(d.Files, func(f engine.DumpFile) bool { return f.Object == "q2" }) {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	t.Run("a literal of the author", func(t *testing.T) {
		t.Parallel()
		d, err := same.dump(t, same.fs(map[string]string{"q1": kafkaTable("q1", "a:9092", "dev.orders", "g")}), nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := variables(d); slices.ContainsFunc(got, func(v string) bool { return strings.HasPrefix(v, "q1 ") }) {
			t.Errorf("variables %q", got)
		}
	})
	t.Run("a name only vars define", func(t *testing.T) {
		t.Parallel()
		d, err := same.dump(t, same.fs(nil), engine.Vars{"m.q1.setting.kafka_broker_list": "b:9092"})
		if err != nil {
			t.Fatal(err)
		}
		if got := variables(d); !slices.Contains(got, "q1 setting.kafka_broker_list m.q1.setting.kafka_broker_list=a:9092") {
			t.Errorf("variables %q", got)
		}
	})
	t.Run("two variables of one value", func(t *testing.T) {
		t.Parallel()
		d, err := same.dump(t, same.fs(map[string]string{
			"q1": kafkaTable("q1", "${N}", "dev.orders", "g"), "q2": kafkaTable("q2", "${M}", "dev.returns", "g"),
		}), nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := variables(d); !slices.Contains(got, "q1 setting.kafka_broker_list N=a:9092") ||
			!slices.Contains(got, "q2 setting.kafka_broker_list M=a:9092") {
			t.Errorf("variables %q", got)
		}
	})
	for name, c := range map[string]struct {
		files map[string]string
		vars  engine.Vars
		want  []string
	}{
		"one variable, two values": {map[string]string{
			"q1": kafkaTable("q1", "${BROKERS}", "dev.orders", "g"), "q2": kafkaTable("q2", "${BROKERS}", "dev.returns", "g"),
		}, nil, []string{"q2", "setting.kafka_broker_list", "${BROKERS}"}},
		"an expression with another value": {map[string]string{
			"q1": kafkaTable("q1", "a:9092", "${TOPIC_PREFIX}orders", "g"),
		}, engine.Vars{"TOPIC_PREFIX": "prod."}, []string{"q1", "setting.kafka_topic_list"}},
		"an expression without a value": {map[string]string{
			"q1": kafkaTable("q1", "a:9092", "${TOPIC_PREFIX}orders", "g"),
		}, nil, []string{"q1 [${TOPIC_PREFIX}]"}},
		"alone and in an expression": {map[string]string{
			"q1": kafkaTable("q1", "a:9092", "${P}.orders", "${P}"),
		}, engine.Vars{"P": "dev"}, []string{"q1", "setting.kafka_group_name", "${P}"}},
		"a place that is gone": {map[string]string{
			"c": "CREATE TABLE IF NOT EXISTS c (id UInt64, n String) ENGINE = Distributed('${CLUSTER}', '${CH_DB}', 'x')",
		}, nil, []string{"c"}},
		// q2 stands for its own broker under the name of the place of q1.
		"a name the author gave another place": {map[string]string{
			"q2": kafkaTable("q2", "${m.q1.setting.kafka_broker_list}", "dev.returns", "g"),
		}, nil, []string{"q1 [setting.kafka_broker_list]", "${m.q1.setting.kafka_broker_list}", "q2 setting.kafka_broker_list"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := differ.dump(t, differ.fs(c.files), c.vars)
			wantDumpRefused(t, err, c.want...)
		})
	}
}

// TestDumpExclude (docs/spec/CONFIG.md, dump.exclude): an excluded object is in no file
// and no lock entry of a full dump, what references it cannot be dumped without it, diff
// does not compare it on either side, and schema install leaves it to its owner.
func TestDumpExclude(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	db := chtest.Database(t, env)
	for _, s := range []string{
		"CREATE TABLE orders @on (id UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE TABLE schema_migrations @on (v String) ENGINE = MergeTree ORDER BY v",
	} {
		execOK(t, db, env.SQL(s))
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	exclude := engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB", Exclude: []string{"schema_*"}})
	d, err := testEngine(t, env, db, fsys, exclude).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 || d.Files[0].Object != "orders" || len(d.Lock.Objects) != 1 ||
		!slices.Equal(d.Excluded, []string{"schema_migrations"}) {
		t.Errorf("want a full dump of orders, got %+v", d)
	}

	// Installed elsewhere, and the owner creates its journal another way: diff compares
	// the rest; without the exclusion the journals differ.
	other := chtest.Database(t, env)
	if _, err := testEngine(t, env, other, withDump(fsys, d), exclude).InstallSchema(ctx); err != nil {
		t.Fatal(err)
	}
	execOK(t, other, env.SQL("CREATE TABLE schema_migrations @on (v String, at DateTime) ENGINE = MergeTree ORDER BY v"))
	rep, err := engine.Diff(ctx, db, other, "schema_*")
	if err != nil || !rep.OK() || !slices.Equal(rep.Excluded, []string{"schema_migrations"}) {
		t.Errorf("diff with the exclusion: %+v %v", rep, err)
	}
	if rep, err := engine.Diff(ctx, db, other); err != nil || rep.OK() {
		t.Errorf("diff without it: %+v %v", rep, err)
	}
	// A table of the module that is gone is still a difference.
	execOK(t, other, env.SQL("DROP TABLE orders @on SYNC"))
	if rep, err := engine.Diff(ctx, db, other, "schema_*"); err != nil || !slices.Equal(rep.OnlySource, []string{"orders"}) {
		t.Errorf("a missing object of the module: %+v %v", rep, err)
	}

	execOK(t, db, env.SQL("CREATE VIEW applied @on AS SELECT max(v) AS v FROM schema_migrations"))
	_, err = testEngine(t, env, db, fsys, exclude).Dump(ctx, "m")
	wantDumpRefused(t, err, "applied → schema_migrations")
}
