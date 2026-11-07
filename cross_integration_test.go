//go:build integration && cross

package modhouse_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/chtest"
)

// zooFS is module z with the kinds of objects and the parts of DDL that versions of
// ClickHouse print differently: types (Tuple, Map, JSON, Dynamic, Nested, enums,
// DateTime64), codecs, defaults, skip indexes, projections, TTL, partitions, table and
// column comments, replacing / aggregating engines, a Distributed table, views with
// settings and window functions, a parameterised view called with its database by a
// refreshable view created EMPTY, a materialized view, dictionaries (query with a
// password, table, dictGet with the database), a Kafka table and its MV.
func zooFS() fstest.MapFS {
	files := map[string]string{
		"types.sql": "CREATE TABLE IF NOT EXISTS types (\n" +
			"  id UInt64 COMMENT 'the key',\n  ver UInt32,\n  s LowCardinality(String) CODEC(ZSTD(3)),\n" +
			"  n Nullable(Decimal(18, 4)),\n  at DateTime64(3, 'UTC') DEFAULT now64(3),\n" +
			"  day Date MATERIALIZED toDate(at),\n  len UInt64 ALIAS length(s),\n" +
			"  e Enum8('a' = 1, 'b' = 2),\n  tup Tuple(a UInt8, b String),\n  m Map(String, UInt64),\n" +
			"  arr Array(Tuple(k String, v Float64)) CODEC(LZ4HC(9)),\n  nested Nested(x UInt32, y String),\n" +
			"  j JSON,\n  dyn Dynamic,\n  delta UInt64 CODEC(Delta, ZSTD),\n" +
			"  INDEX idx_s s TYPE bloom_filter GRANULARITY 4,\n  INDEX idx_n id TYPE minmax GRANULARITY 1,\n" +
			"  PROJECTION by_s (SELECT s, count() GROUP BY s)\n" +
			") ENGINE = ReplacingMergeTree(ver) PARTITION BY toYYYYMM(day) ORDER BY (id, s)\n" +
			"TTL toDateTime(at) + INTERVAL 1 YEAR\nSETTINGS index_granularity = 4096, min_bytes_for_wide_part = 0, deduplicate_merge_projection_mode = 'rebuild'\n" +
			"COMMENT 'every type'",
		"agg.sql": "CREATE TABLE IF NOT EXISTS agg (s LowCardinality(String), total AggregateFunction(sum, UInt64), " +
			"top SimpleAggregateFunction(max, UInt64)) ENGINE = AggregatingMergeTree ORDER BY s",
		"out.sql":       "CREATE TABLE IF NOT EXISTS out (id UInt64, rate Float64) ENGINE = MergeTree ORDER BY id",
		"null_sink.sql": "CREATE TABLE IF NOT EXISTS null_sink (id UInt64) ENGINE = Null",
		"types_all.sql": "CREATE TABLE IF NOT EXISTS types_all AS types " +
			"ENGINE = Distributed('default', '${CH_DB}', 'types', cityHash64(id))",
		"v_window.sql": "CREATE OR REPLACE VIEW v_window AS WITH ranked AS (SELECT id, s, " +
			"row_number() OVER (PARTITION BY s ORDER BY id DESC) AS rn FROM types) " +
			"SELECT id, s, if(rn = 1, 1, (if(rn = 2, 2, 3))) AS r FROM ranked WHERE rn <= 3 SETTINGS max_threads = 2",
		"pv.sql": "CREATE OR REPLACE VIEW pv AS SELECT id, toFloat64(id) / {d:Float64} AS rate FROM types " +
			"WHERE id > {from:UInt64}",
		"rmv.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS rmv REFRESH EVERY 1 HOUR APPEND TO out EMPTY AS " +
			"WITH (SELECT max(id) FROM out) AS last SELECT id, rate FROM ${CH_DB}.pv(d = 2, from = last)",
		"mv.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS mv TO agg AS SELECT s, sumState(id) AS total, " +
			"max(id) AS top FROM types GROUP BY s",
		"dict_q.sql": "CREATE DICTIONARY IF NOT EXISTS dict_q (id UInt64, s String DEFAULT '?') PRIMARY KEY id " +
			"SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${CH_PASSWORD}' QUERY '\n  SELECT id, s\n" +
			"  FROM ${CH_DB}.types -- latest\n')) LIFETIME(MIN 0 MAX 300) LAYOUT(HASHED())",
		"dict_t.sql": "CREATE DICTIONARY IF NOT EXISTS dict_t (s String, top UInt64) PRIMARY KEY s " +
			"SOURCE(CLICKHOUSE(DB '${CH_DB}' TABLE 'agg' USER 'default' PASSWORD '${CH_PASSWORD}')) " +
			"LIFETIME(0) LAYOUT(COMPLEX_KEY_HASHED())",
		"v_dict.sql": "CREATE OR REPLACE VIEW v_dict AS SELECT id, dictGet('${CH_DB}.dict_q', 's', id) AS s, " +
			"dictGetOrDefault('${CH_DB}.dict_t', 'top', tuple(s), toUInt64(0)) AS top FROM types",
		"kafka/queue.sql": "CREATE TABLE IF NOT EXISTS queue (id UInt64, s String) ENGINE = Kafka SETTINGS " +
			"kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = 'zoo', kafka_group_name = 'zoo', " +
			"kafka_format = 'JSONEachRow', kafka_num_consumers = 1",
		"kafka/queue_mv.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS queue_mv TO null_sink AS SELECT id FROM queue",
	}
	out := fstest.MapFS{"z/migrations/20260101000000_init.sql": file("SELECT 1")}
	for p, sql := range files {
		out["z/schema/"+p] = file(sql)
	}

	return out
}

// TestCrossVersionLock (docs/ROADMAP.md, H6): schema.lock written by schema refresh on
// one version of ClickHouse is compared by adopt (CheckSchemaLock, no scratch database)
// on every other version: equal objects pass, a real difference (a column type) is a
// diff. MODHOUSE_TEST_CROSS_DSNS lists single servers of different versions (`make
// test-cross`).
func TestCrossVersionLock(t *testing.T) {
	dsns := strings.Fields(os.Getenv("MODHOUSE_TEST_CROSS_DSNS"))
	if len(dsns) < 2 {
		t.Skip("MODHOUSE_TEST_CROSS_DSNS needs two servers or more: `make test-cross`")
	}
	ctx := context.Background()
	type server struct {
		env     chtest.Env
		version string
		lock    *fstest.MapFile
	}
	servers := make([]*server, len(dsns))
	var wg sync.WaitGroup
	for i, dsn := range dsns {
		s := &server{env: chtest.Env{DSN: dsn, Topology: "single", Cluster: "modhouse"}}
		servers[i] = s
		db := chtest.Database(t, s.env)
		if err := db.QueryRowContext(ctx, "SELECT version()").Scan(&s.version); err != nil {
			t.Fatal(err)
		}
		eng := shopEngine(t, s.env, db, zooFS())
		wg.Go(func() {
			d, err := eng.RefreshSchema(ctx, nil, "z")
			if err != nil {
				t.Errorf("schema refresh on %s: %v", s.version, err)

				return
			}
			s.lock = file(string(d.Lock.Marshal()))
		})
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}

	for _, c := range servers {
		t.Run(c.version, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db := chtest.Database(t, c.env)
			own := zooFS()
			own["z/schema.lock"] = c.lock
			if _, err := shopEngine(t, c.env, db, own).Install(ctx); err != nil {
				t.Fatal(err)
			}
			check := func(lock *fstest.MapFile) error {
				fsys := maps.Clone(zooFS())
				fsys["z/schema.lock"] = lock

				return shopEngine(t, c.env, db, fsys).CheckSchemaLock(ctx) //nolint:contextcheck // the engine lives as long as the test
			}
			for _, w := range servers {
				if err := check(w.lock); err != nil {
					t.Errorf("schema.lock written on %s, adopt on %s: %v", w.version, c.version, err)
				}
			}

			// A real difference is still one: a column type changed in the lock.
			for _, w := range servers {
				changed := strings.Replace(string(w.lock.Data), "`rate` Float64", "`rate` Float32", 1)
				var lockErr *modhouse.SchemaLockError
				err := check(file(changed))
				if !errors.As(err, &lockErr) || len(lockErr.Diffs) != 1 || lockErr.Diffs[0].Object != "z/out" ||
					!strings.Contains(lockErr.Diffs[0].Diff, "`rate` Float32") ||
					!strings.Contains(lockErr.Diffs[0].Diff, "`rate` Float64") {
					t.Errorf("schema.lock written on %s with a changed column type, adopt on %s: want a diff of "+
						"z/out, got %v", w.version, c.version, err)
				}
			}
		})
	}
}
