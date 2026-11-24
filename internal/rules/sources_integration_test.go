//go:build integration

package rules

import (
	"net/url"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// TestReplacingRefreshFiresNoView: the fact of rule mv_on_replace_rmv. A refresh
// without APPEND exchanges a new table with its target, so a materialized view on the
// target receives nothing; with APPEND it receives the rows.
func TestReplacingRefreshFiresNoView(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	db := chtest.Database(t, env)
	exec := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), env.SQL(q)); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, name := range []string{"src", "snap", "app", "down_snap", "down_app"} {
		exec("CREATE TABLE " + name + "@on (n UInt64) ENGINE = MergeTree ORDER BY n")
	}
	exec("INSERT INTO src VALUES (1), (2)")
	exec("CREATE MATERIALIZED VIEW mv_snap@on TO down_snap AS SELECT n FROM snap")
	exec("CREATE MATERIALIZED VIEW mv_app@on TO down_app AS SELECT n FROM app")
	exec("CREATE MATERIALIZED VIEW rmv_snap REFRESH EVERY 1 HOUR TO snap AS SELECT n FROM src")
	exec("CREATE MATERIALIZED VIEW rmv_app REFRESH EVERY 1 HOUR APPEND TO app AS SELECT n FROM src")
	exec("SYSTEM WAIT VIEW rmv_snap")
	exec("SYSTEM WAIT VIEW rmv_app")
	got := chtest.Strings(t, db, "SELECT concat(t, ':', toString(c)) FROM (SELECT 'snap' AS t, count() AS c FROM snap "+
		"UNION ALL SELECT 'down_snap', count() FROM down_snap UNION ALL SELECT 'app', count() FROM app "+
		"UNION ALL SELECT 'down_app', count() FROM down_app) ORDER BY t")
	if want := "app:2 down_app:2 down_snap:0 snap:2"; strings.Join(got, " ") != want {
		t.Fatalf("rows: got %v, want %s", got, want)
	}
}

// TestDictionaryQueryDatabase: the fact of rule dict_query_qualified. A table without a
// database in the QUERY of a ClickHouse source is looked up in the default database of
// the user of the source, also with DB; the TABLE of a source without DB is the
// dictionary's database.
func TestDictionaryQueryDatabase(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	db := chtest.Database(t, env)
	u, err := url.Parse(env.DSN)
	if err != nil {
		t.Fatal(err)
	}
	password, _ := u.User.Password()
	name := chtest.Scalar[string](t, db, "SELECT currentDatabase()")
	cred := "USER '" + u.User.Username() + "' PASSWORD '" + password + "' "
	exec := func(q string) error {
		_, err := db.ExecContext(t.Context(), env.SQL(q))

		return err
	}
	if err := exec("CREATE TABLE src@on (id UInt64, name String) ENGINE = MergeTree ORDER BY id"); err != nil {
		t.Fatal(err)
	}
	if err := exec("INSERT INTO src VALUES (1, 'a')"); err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{
		"bare":      "QUERY 'SELECT id, name FROM src'",
		"bare_db":   "DB '" + name + "' QUERY 'SELECT id, name FROM src'",
		"qualified": "QUERY 'SELECT id, name FROM " + name + ".src'",
		"table":     "TABLE 'src'",
	}
	for d, wantLoad := range map[string]bool{"bare": false, "bare_db": false, "qualified": true, "table": true} {
		// A server with eager dictionaries loads one at CREATE (chtest.EagerDictionaries).
		err := exec("CREATE DICTIONARY d_" + d + " (id UInt64, name String) PRIMARY KEY id " +
			"SOURCE(CLICKHOUSE(" + cred + sources[d] + ")) LIFETIME(0) LAYOUT(HASHED())")
		if err == nil {
			err = exec("SYSTEM RELOAD DICTIONARY d_" + d)
		}
		switch {
		case wantLoad && err != nil:
			t.Errorf("%s does not load: %v", d, err)
		case !wantLoad && (err == nil || !strings.Contains(err.Error(), "code: 60")):
			t.Errorf("%s: want UNKNOWN_TABLE (code 60), got %v", d, err)
		}
	}
}

// TestKafkaSourceAsPrinted: rule duplicate_stream_group reads the broker list, the
// topics and the group of a Kafka table from the DDL the server prints, in both forms
// (SETTINGS and the arguments of the engine). No broker is needed to create the table.
func TestKafkaSourceAsPrinted(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	db := chtest.Database(t, env)
	for name, engine := range map[string]string{
		"k_settings": "Kafka SETTINGS kafka_broker_list = 'k:9092', kafka_topic_list = 'orders, payments', " +
			"kafka_group_name = 'g', kafka_format = 'JSONEachRow'",
		"k_args": "Kafka('k:9092', 'orders, payments', 'g', 'JSONEachRow')",
	} {
		if _, err := db.ExecContext(t.Context(), env.SQL("CREATE TABLE "+name+"@on (a String) ENGINE = "+engine)); err != nil {
			t.Fatal(err)
		}
		ddl := chtest.Scalar[string](t, db, "SELECT create_table_query FROM system.tables "+
			"WHERE database = currentDatabase() AND name = ?", name)
		brokers, topics, group := kafkaSource(ddl, nil)
		if got := brokers + " " + strings.Join(topics, ",") + " " + group; got != "k:9092 orders,payments g" {
			t.Errorf("%s: got %q from %s", name, got, ddl)
		}
	}
}
