//go:build integration

package modhouse_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/chtest"
)

// scratchDatabases gives schema refresh its second scratch database (sentinel values).
func scratchDatabases(t *testing.T, env chtest.Env) modhouse.Option {
	t.Helper()

	return modhouse.WithScratch(func(context.Context) (*sql.DB, func() error, error) {
		return chtest.Database(t, env), func() error { return nil }, nil //nolint:contextcheck // the database lives as long as the test
	})
}

// TestRefreshVerbatimAndSentinels (docs/DESIGN.md, "Schema refresh"): placeholders come
// back from sentinel values whatever the values are (empty, equal), a variable outside
// string literals and a password from the sources of the object; an unchanged object
// keeps its file byte for byte; what has no source is listed to restore by hand; EMPTY
// of a refreshable view comes back from its source. A server that loads dictionaries at
// CREATE is refused (ErrEagerDictionaries).
func TestRefreshVerbatimAndSentinels(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := context.Background()
	on := ""
	if env.IsCluster() {
		on = " ON CLUSTER '{cluster}'"
	}
	f := func(s string) *fstest.MapFile { return file(strings.ReplaceAll(s, "@on", on)) }
	queue := func(name, columns string) string {
		return "CREATE TABLE IF NOT EXISTS " + name + "@on (" + columns + ")\n" +
			"  ENGINE = Kafka SETTINGS kafka_broker_list = '${BROKERS}', kafka_topic_list = '${TOPIC_PREFIX}orders',\n" +
			"    kafka_group_name = '${GROUP_PREFIX}shop', kafka_format = 'JSONEachRow', kafka_num_consumers = ${N}"
	}
	dict := func(name string) string {
		return "CREATE DICTIONARY IF NOT EXISTS " + name + "@on (id UInt64)\nPRIMARY KEY id\n" +
			"SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${CH_PASSWORD}' QUERY 'SELECT id FROM ${CH_DB}.t'))\n" +
			"LIFETIME(0) LAYOUT(FLAT())"
	}
	handwritten := "-- orders from the shop\n" + queue("q", "id UInt64") + "\n"
	fsys := fstest.MapFS{
		"m/schema/kafka/q.sql":                 f(handwritten),
		"m/schema/t.sql":                       f("CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY id"),
		"m/schema/d.sql":                       f(dict("d")),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	engine := func(db *sql.DB, fsys fstest.MapFS, prefix string) *modhouse.Engine {
		opts := []modhouse.Option{
			modhouse.WithAppliedBy("test"), scratchDatabases(t, env),
			modhouse.WithVars(modhouse.Vars{
				"CH_DB": "unused", "CH_PASSWORD": "modhouse", "BROKERS": "kafka:9092", "N": "1",
				"TOPIC_PREFIX": prefix, "GROUP_PREFIX": prefix,
			}),
			modhouse.WithDump(modhouse.DumpConfig{DatabaseVar: "CH_DB"}),
		}
		if env.IsCluster() {
			opts = append(opts, modhouse.WithTopology(modhouse.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
		}
		eng, err := modhouse.New(db, fsys, opts...)
		if err != nil {
			t.Fatal(err)
		}

		return eng
	}
	content := func(d *modhouse.Dump, p string) string {
		t.Helper()
		for _, f := range d.Files {
			if f.Path == p {
				return string(f.Content)
			}
		}
		t.Fatalf("%s not dumped: %+v", p, d.Files)

		return ""
	}

	// 1. No lock yet: everything is dumped, with empty and equal prefixes. A server that
	// loads dictionaries at CREATE cannot create d with a sentinel password: refused
	// before the install with sentinel values.
	first, err := engine(chtest.Database(t, env), fsys, "").RefreshSchema(ctx, nil, "m")
	if chtest.EagerDictionaries(t, env) {
		if !errors.Is(err, modhouse.ErrEagerDictionaries) || !strings.Contains(err.Error(), "m/schema/d.sql") {
			t.Fatalf("want ErrEagerDictionaries for m/schema/d.sql, got %v", err)
		}

		return
	}
	if err != nil {
		t.Fatal(err)
	}
	q := content(first, "kafka/q.sql")
	for _, want := range []string{
		"kafka_broker_list = '${BROKERS}'", "kafka_topic_list = '${TOPIC_PREFIX}orders'",
		"kafka_group_name = '${GROUP_PREFIX}shop'", "kafka_num_consumers = ${N}",
	} {
		if !strings.Contains(q, want) || !strings.Contains(first.Lock.Objects["q"].DDL, want) {
			t.Errorf("q.sql or its lock entry without %s:\n%s\n%s", want, q, first.Lock.Objects["q"].DDL)
		}
	}
	if d := content(first, "d.sql"); !strings.Contains(d, "PASSWORD '${CH_PASSWORD}'") ||
		!strings.Contains(d, "${CH_DB}") {
		t.Errorf("d.sql:\n%s", d)
	}
	if len(first.Restore) != 0 {
		t.Errorf("restore: %+v", first.Restore)
	}

	// 2. With the lock, other values: every file and lock entry kept verbatim, also the
	// hand-written q.sql.
	locked := withDump(fsys, first)
	locked["m/schema/kafka/q.sql"] = f(handwritten)
	second, err := engine(chtest.Database(t, env), locked, "dev_").RefreshSchema(ctx, nil, "m")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range second.Files {
		if !f.Verbatim || !bytes.Equal(f.Content, locked["m/schema/"+f.Path].Data) {
			t.Errorf("%s not kept verbatim:\n%s", f.Path, f.Content)
		}
	}
	if !reflect.DeepEqual(second.Lock.Objects, first.Lock.Objects) || len(second.Restore) != 0 {
		t.Errorf("lock changed:\n%s\n%s", second.Lock.Marshal(), first.Lock.Marshal())
	}

	// 3. Migrations change q, create q2 and d2 under another name: q is dumped with its
	// placeholders from its migration, t and d stay verbatim, q2 and d2 have no source
	// of their own and are listed to restore.
	base := maps.Clone(locked)
	head := maps.Clone(locked)
	head["m/migrations/20260102000000_note.sql"] = f("DROP TABLE IF EXISTS q@on SYNC;\n" +
		queue("q", "id UInt64, note String") + ";\n")
	head["m/migrations/20260103000000_renamed.sql"] = f(queue("q2_tmp", "id UInt64") + ";\n" +
		"RENAME TABLE q2_tmp TO q2@on;\n" + dict("d2_tmp") + ";\nRENAME DICTIONARY d2_tmp TO d2@on;\n")
	head["m/migrations/20260104000000_rmv.sql"] = file("CREATE MATERIALIZED VIEW IF NOT EXISTS r " +
		"REFRESH EVERY 1 HOUR APPEND TO t EMPTY AS SELECT 1 AS id")
	third, err := engine(chtest.Database(t, env), head, "").RefreshSchema(ctx, base, "m")
	if verr := (*modhouse.ValidationError)(nil); errors.As(err, &verr) {
		t.Fatalf("%v: %+v", err, verr.Violations)
	}
	if err != nil {
		t.Fatal(err)
	}
	var verbatim []string
	for _, f := range third.Files {
		if f.Verbatim {
			verbatim = append(verbatim, f.Path)
		}
	}
	if want := []string{"d.sql", "t.sql"}; !slices.Equal(verbatim, want) {
		t.Errorf("verbatim %v, want %v", verbatim, want)
	}
	if q := content(third, "kafka/q.sql"); !strings.Contains(q, "`note` String") ||
		!strings.Contains(q, "kafka_num_consumers = ${N}") || !strings.Contains(q, "'${TOPIC_PREFIX}orders'") {
		t.Errorf("q.sql:\n%s", q)
	}
	if r := content(third, "r.sql"); !strings.Contains(r, "EMPTY AS") { // the server drops EMPTY (GUESSES 38)
		t.Errorf("r.sql:\n%s", r)
	}
	if q2 := content(third, "q2.sql"); !strings.Contains(q2, "'${TOPIC_PREFIX}orders'") ||
		!strings.Contains(q2, "kafka_num_consumers = 1") {
		t.Errorf("q2.sql:\n%s", q2)
	}
	restore := make([]string, 0, len(third.Restore))
	for _, r := range third.Restore {
		restore = append(restore, r.Path+":"+r.Text)
	}
	slices.Sort(restore)
	if len(restore) != 2 || !strings.HasPrefix(restore[0], "d2.sql:") || !strings.Contains(restore[0], "'[HIDDEN]'") ||
		!strings.HasPrefix(restore[1], "q2.sql:") || !strings.Contains(restore[1], "kafka_num_consumers = 1") {
		t.Errorf("restore %q", restore)
	}
}
