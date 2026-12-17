package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/runner"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// A journal on a cluster has one replication group. No shard placement or
// distributed INSERT routing is inferred from the schema.
type dataCluster struct {
	name, database string
	replicas       uint64
	singleShard    bool
}

const dataClusterReadSettings = initialDataReadSettings +
	", skip_unavailable_shards = 0, distributed_group_by_no_merge = 0, group_by_overflow_mode = 'throw'"

func resolveDataCluster(ctx context.Context, db *sql.DB, srv *server.Info) (dataCluster, error) {
	if srv.Cluster == "" {
		return dataCluster{}, nil
	}
	c := dataCluster{
		name: srv.Cluster, database: srv.Database, singleShard: srv.DatabaseEngine == initialDataReplicatedDB,
	}
	var shards, local uint64
	query := "SELECT count(), uniqExact(shard_num), countIf(is_local) FROM system.clusters " +
		"WHERE cluster = ? SETTINGS " + dataClusterReadSettings
	if err := db.QueryRowContext(ctx, query, c.name).Scan(&c.replicas, &shards, &local); err != nil {
		return dataCluster{}, fmt.Errorf("initial_data: read topology: %w", err)
	}
	if local != 1 {
		return dataCluster{}, initialDataInvalid("cluster must include the connected replica exactly once")
	}
	// Shared cross-shard tables in a Replicated database may still be read-only
	// after successful metadata DDL. Keep its established one-shard scope.
	if c.singleShard && shards != 1 {
		return dataCluster{}, initialDataInvalid("a Replicated database must have one shard for initial_data")
	}
	return c, nil
}

func (c dataCluster) engine() string {
	if c.name == "" {
		return "MergeTree"
	}
	return "ReplicatedMergeTree"
}

func (c dataCluster) remote(table string) string {
	return "clusterAllReplicas(" + sqlfile.QuoteString(c.name) + ", " + table + ")"
}

// Verify membership after CREATE, not the DDL's engine name or Keeper macro text.
// Reject a group with additional or missing replicas, including unavailable ones;
// the Replicated database's normal skip-unavailable policy is not safe here.
func (c dataCluster) groupCheck(name string) string {
	shardCheck := ""
	if c.singleShard {
		shardCheck = " OR uniqExact(shard_num) != 1"
	}
	topology := fmt.Sprintf("SELECT throwIf(count() != %[1]d OR countIf(is_local) != 1%[5]s, "+
		"%[2]s) FROM system.clusters WHERE cluster = %[3]s SETTINGS %[4]s;\n",
		c.replicas, sqlfile.QuoteString("initial_data: cluster membership changed or connected replica missing"),
		sqlfile.QuoteString(c.name), dataClusterReadSettings, shardCheck)
	return topology + fmt.Sprintf("SELECT throwIf(count() != %[1]d OR uniqExact(_shard_num) != %[1]d "+
		"OR uniqExact(zookeeper_path) != 1 OR uniqExact(replica_name) != %[1]d "+
		"OR countIf(total_replicas != %[1]d OR is_readonly OR is_session_expired) != 0, "+
		"%[2]s) FROM %[3]s WHERE database = %[4]s AND table = %[5]s SETTINGS %[6]s;\n",
		c.replicas, sqlfile.QuoteString("initial_data "+name+": not one complete replication group"),
		c.remote("system.replicas"), sqlfile.QuoteString(c.database),
		sqlfile.QuoteString(name), dataClusterReadSettings)
}

// Each remote view returns one row, even for an empty journal. Compare sorted row
// digests (including duplicates); fixed-size hashes bound the aggregation memory.
// A LIMIT of cap+1 detects oversized replicas rather than accepting a prefix.
func (c dataCluster) rowsCheck(name, data string) string {
	table := sqlfile.QuoteName(c.database) + "." + sqlfile.QuoteName(name)
	query := fmt.Sprintf("SELECT count() AS n FROM (SELECT 1 FROM %s LIMIT %d)", table, initialDataRows+1)
	condition := "n != 0"
	if data != initialDataEmpty {
		cols, digest, n := dataDigest(data)
		query = fmt.Sprintf("SELECT count() AS n, hex(SHA256(arrayStringConcat(arraySort(groupArray(h))))) AS digest "+
			"FROM (SELECT SHA256(formatRow('Values', %s)) AS h FROM %s LIMIT %d)", cols, table, initialDataRows+1)
		condition = fmt.Sprintf("n != %d OR digest != %s", n, sqlfile.QuoteString(digest))
	}
	return fmt.Sprintf("SELECT throwIf(count() != %[1]d OR uniqExact(_shard_num) != %[1]d "+
		"OR countIf(%[2]s) != 0, %[3]s) FROM %[4]s "+
		"SETTINGS date_time_output_format = 'unix_timestamp', %[5]s;\n",
		c.replicas, condition, sqlfile.QuoteString("initial_data "+name+": replica rows differ from the snapshot"),
		c.remote("view("+query+")"), dataClusterReadSettings)
}

// The artifact is already validated. The dumper emits one escaped VALUES tuple per
// line, in canonical order. Hash the tuples independently to match the remote proof
// without putting row literals into an additional (non-INSERT) SQL statement.
func dataDigest(data string) (string, string, int) {
	header, values, _ := strings.Cut(data, initialDataValues)
	tokens := sqlfile.LexCode(header)
	cols := header[tokens[3].End:tokens[len(tokens)-1].Off]
	tuples := strings.Split(strings.TrimSuffix(values, ";\n"), ",\n")
	hashes := make([]string, len(tuples))
	for i, tuple := range tuples {
		h := sha256.Sum256([]byte(tuple))
		hashes[i] = string(h[:])
	}
	slices.Sort(hashes)
	return cols, fmt.Sprintf("%X", sha256.Sum256([]byte(strings.Join(hashes, "")))), len(tuples)
}

func (c dataCluster) prove(ctx context.Context, db *sql.DB, name, data string) error {
	for _, query := range runner.Texts(c.groupCheck(name) + c.rowsCheck(name, data)) {
		if _, err := db.ExecContext(ctx, query); err != nil {
			return initialDataInvalid("%s: replica verification: %v", name, err)
		}
	}
	return nil
}

// Same SQL for install and render. A single synchronous quorum INSERT into the
// connected replica; there is no per-replica insertion or migration journal adapter.
func (c dataCluster) installSQL(name, data string) string {
	sql := c.groupCheck(name) + c.rowsCheck(name, initialDataEmpty)
	if data == initialDataEmpty {
		return sql
	}
	settings := strings.TrimSuffix(initialDataValues, " VALUES\n") +
		fmt.Sprintf(", insert_quorum = %d, insert_quorum_parallel = 1 VALUES\n", c.replicas)
	return sql + strings.Replace(data, initialDataValues, settings, 1) + c.rowsCheck(name, data)
}
