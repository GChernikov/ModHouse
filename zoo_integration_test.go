//go:build integration

package modhouse_test

import (
	"strings"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// zooFS is module z with the kinds of objects and the parts of DDL that versions of
// ClickHouse print differently: types (Tuple, Map, JSON, Dynamic, Nested, enums,
// DateTime64), codecs, defaults, skip indexes, projections, TTL, partitions, table and
// column comments, replacing / aggregating engines, a Distributed table, views with
// settings and window functions, a parameterised view called with its database by a
// refreshable view created EMPTY, a materialized view, dictionaries (query with a
// password, table, dictGet with the database), a Kafka table and its MV. @on is ON
// CLUSTER in cluster topology (not for the refreshable view), @cluster the cluster of
// the Distributed table.
func zooFS(env chtest.Env) fstest.MapFS {
	files := map[string]string{
		"types.sql": "CREATE TABLE IF NOT EXISTS types@on (\n" +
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
		"agg.sql": "CREATE TABLE IF NOT EXISTS agg@on (s LowCardinality(String), total AggregateFunction(sum, UInt64), " +
			"top SimpleAggregateFunction(max, UInt64)) ENGINE = AggregatingMergeTree ORDER BY s",
		"out.sql":       "CREATE TABLE IF NOT EXISTS out@on (id UInt64, rate Float64) ENGINE = MergeTree ORDER BY id",
		"null_sink.sql": "CREATE TABLE IF NOT EXISTS null_sink@on (id UInt64) ENGINE = Null",
		"types_all.sql": "CREATE TABLE IF NOT EXISTS types_all@on AS types " +
			"ENGINE = Distributed('@cluster', '${CH_DB}', 'types', cityHash64(id))",
		"v_window.sql": "CREATE OR REPLACE VIEW v_window@on AS WITH ranked AS (SELECT id, s, " +
			"row_number() OVER (PARTITION BY s ORDER BY id DESC) AS rn FROM types) " +
			"SELECT id, s, if(rn = 1, 1, (if(rn = 2, 2, 3))) AS r FROM ranked WHERE rn <= 3 SETTINGS max_threads = 2",
		"pv.sql": "CREATE OR REPLACE VIEW pv@on AS SELECT id, toFloat64(id) / {d:Float64} AS rate FROM types " +
			"WHERE id > {from:UInt64}",
		"rmv.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS rmv REFRESH EVERY 1 HOUR APPEND TO out EMPTY AS " +
			"WITH (SELECT max(id) FROM out) AS last SELECT id, rate FROM ${CH_DB}.pv(d = 2, from = 1) WHERE id > last",
		"mv.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS mv@on TO agg AS SELECT s, sumState(id) AS total, " +
			"max(id) AS top FROM types GROUP BY s",
		"dict_q.sql": "CREATE DICTIONARY IF NOT EXISTS dict_q@on (id UInt64, s String DEFAULT '?') PRIMARY KEY id " +
			"SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${CH_PASSWORD}' QUERY '\n  SELECT id, s\n" +
			"  FROM ${CH_DB}.types -- latest\n')) LIFETIME(MIN 0 MAX 300) LAYOUT(HASHED())",
		"dict_t.sql": "CREATE DICTIONARY IF NOT EXISTS dict_t@on (s String, top UInt64) PRIMARY KEY s " +
			"SOURCE(CLICKHOUSE(DB '${CH_DB}' TABLE 'agg' USER 'default' PASSWORD '${CH_PASSWORD}')) " +
			"LIFETIME(0) LAYOUT(COMPLEX_KEY_HASHED())",
		"v_dict.sql": "CREATE OR REPLACE VIEW v_dict@on AS SELECT id, dictGet('${CH_DB}.dict_q', 's', id) AS s, " +
			"dictGetOrDefault('${CH_DB}.dict_t', 'top', tuple(s), toUInt64(0)) AS top FROM types",
		"kafka/queue.sql": "CREATE TABLE IF NOT EXISTS queue@on (id UInt64, s String) ENGINE = Kafka SETTINGS " +
			"kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = 'zoo', kafka_group_name = 'zoo', " +
			"kafka_format = 'JSONEachRow', kafka_num_consumers = 1",
		"kafka/queue_mv.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS queue_mv@on TO null_sink AS SELECT id FROM queue",
	}
	on, cluster := "", "default"
	if env.IsCluster() {
		on, cluster = " ON CLUSTER '{cluster}'", "{cluster}"
	}
	out := fstest.MapFS{"z/migrations/20260101000000_init.sql": file("SELECT 1")}
	for p, sql := range files {
		out["z/schema/"+p] = file(strings.NewReplacer("@on", on, "@cluster", cluster).Replace(sql))
	}

	return out
}
