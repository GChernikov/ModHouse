// Package ddl reads the ClickHouse catalog (objects, dependencies, replicas), collects
// SHOW CREATE output, turns DDL into canonical DDL for comparison and transforms it into
// schema files (docs/spec/TESTS_FORMAT.md, "Canonical DDL"; docs/spec/CLI.md, "schema dump").
package ddl

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Conn is the subset of *sql.DB used by the package.
type Conn interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Table is an object of system.tables (table, view, materialized view, dictionary).
type Table struct {
	Name   string
	Engine string
	// Parameterized: a parameterised view (system.tables.parameterized_view_parameters).
	Parameterized bool
}

// CurrentDatabase returns the database of the connection.
func CurrentDatabase(ctx context.Context, c Conn) (string, error) {
	var db string
	if err := c.QueryRowContext(ctx, "SELECT currentDatabase()").Scan(&db); err != nil {
		return "", fmt.Errorf("current database: %w", err)
	}

	return db, nil
}

// replacement is a name the server gives a table while it replaces another (the refresh of
// a view, CREATE OR REPLACE TABLE): TemporaryReplaceTableName of ClickHouse.
var replacement = regexp.MustCompile("^_tmp_replace_[A-Za-z0-9_]+_[A-Za-z0-9_]+$")

const (
	// replacementWait is how long a read of the catalog waits for the server to finish the
	// replacement of a table.
	replacementWait  = 5 * time.Second
	replacementPause = 50 * time.Millisecond
)

// settled reads the catalog again, for at most replacementWait, while it has a table of a
// replacement in progress, which is no object of the project and gone a moment later. One
// that stays longer is returned as any other object: nothing is left out silently.
func settled[T any](ctx context.Context, read func() (T, error), names func(T) []string) (T, error) {
	for end := time.Now().Add(replacementWait); ; {
		out, err := read()
		if err != nil || !slices.ContainsFunc(names(out), replacement.MatchString) || time.Now().After(end) {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(replacementPause):
		}
	}
}

// Tables lists the objects of the current database, sorted by name. Temporary tables
// and names starting with "." (the .inner tables of materialized views, whose names
// depend on UUIDs) are skipped; a replacement in progress is waited for (settled).
func Tables(ctx context.Context, c Conn) ([]Table, error) {
	return settled(ctx, func() ([]Table, error) { return readTables(ctx, c) }, func(ts []Table) []string {
		out := make([]string, len(ts))
		for i, t := range ts {
			out[i] = t.Name
		}

		return out
	})
}

func readTables(ctx context.Context, c Conn) ([]Table, error) {
	rows, err := c.QueryContext(ctx, `SELECT name, engine, notEmpty(parameterized_view_parameters)
FROM system.tables
WHERE database = currentDatabase() AND NOT is_temporary AND NOT startsWith(name, '.')
ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close()
	var out []Table
	for rows.Next() {
		var t Table
		if err := rows.Scan(&t.Name, &t.Engine, &t.Parameterized); err != nil {
			return nil, fmt.Errorf("list tables: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}

	return out, nil
}

// FiresOn maps every materialized view of the current database that an insert into a
// table of the database fires to those tables, sorted: system.tables.dependencies_table,
// an edge the DDL of the view does not show (a view dropped without SYNC and re-created
// has been seen without it).
func FiresOn(ctx context.Context, c Conn) (map[string][]string, error) {
	rows, err := c.QueryContext(ctx, `SELECT name, engine,
    arrayFilter((n, d) -> d = database, dependencies_table, dependencies_database)
FROM system.tables
WHERE database = currentDatabase() AND NOT is_temporary`)
	if err != nil {
		return nil, fmt.Errorf("read dependencies: %w", err)
	}
	defer rows.Close()
	engines := make(map[string]string)
	dependents := make(map[string][]string)
	for rows.Next() {
		var (
			table, engine string
			views         []string
		)
		if err := rows.Scan(&table, &engine, &views); err != nil {
			return nil, fmt.Errorf("read dependencies: %w", err)
		}
		engines[table], dependents[table] = engine, views
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read dependencies: %w", err)
	}

	return firesOn(dependents, engines), nil
}

// firesOn reverses the dependents of each table (system.tables.dependencies_table) into
// the tables each materialized view fires on, sorted. Only materialized views fire: a
// server may list plain views there too (ClickHouse PR #92472, "Show views in
// dependencies in system.tables"), which an insert never fires.
func firesOn(dependents map[string][]string, engines map[string]string) map[string][]string {
	out := make(map[string][]string)
	for _, table := range slices.Sorted(maps.Keys(dependents)) {
		for _, v := range dependents[table] {
			if engines[v] == engineMV {
				out[v] = append(out[v], table)
			}
		}
	}

	return out
}

// readSettings are pinned on every read of DDL text (SHOW CREATE, create_table_query),
// so that the text does not depend on the profile of the user: multi-line named Tuple
// and Map types (25.x+), table UUIDs, displayed secrets, the quoting of identifiers.
// Setting a value equal to the current one is allowed even with readonly = 1.
var readSettings = clickhouse.Settings{
	"print_pretty_type_names":                          0,
	"show_table_uuid_in_table_create_query_if_not_nil": 0,
	"format_display_secrets_in_show_and_select":        0,
	"show_create_query_identifier_quoting_rule":        "when_necessary",
	"show_create_query_identifier_quoting_style":       "Backticks",
}

// readContext carries readSettings.
func readContext(ctx context.Context) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithSettings(readSettings))
}

// ShowCreate returns SHOW CREATE TABLE of an object of the current database, without the
// implicit indexes of the server (dropImplicitIndexes).
func ShowCreate(ctx context.Context, c Conn, name string) (string, error) {
	var ddl string
	q := "SHOW CREATE TABLE " + sqlfile.QuoteName(name)
	if err := c.QueryRowContext(readContext(ctx), q).Scan(&ddl); err != nil {
		return "", fmt.Errorf("show create %s: %w", name, err)
	}

	return dropImplicitIndexes(ddl), nil
}

// ReplicaDDL returns the texts of the DDL of every object of database db on the replicas of
// the cluster, the different ones, read with readSettings: without the UUID, which a
// refreshable view gives its target anew on the replica it runs on. An unreachable
// replica is an error.
func ReplicaDDL(ctx context.Context, c Conn, cluster, db string) (map[string][]string, error) {
	rows, err := c.QueryContext(readContext(ctx), `SELECT name, groupUniqArray(create_table_query)
FROM clusterAllReplicas(?, system.tables)
WHERE database = ? AND NOT startsWith(name, '.') AND NOT startsWith(name, '_tmp_replace_')
GROUP BY name
SETTINGS skip_unavailable_shards = 0`, cluster, db)
	if err != nil {
		return nil, fmt.Errorf("read the DDL of all replicas: %w", err)
	}
	defer rows.Close()
	out := make(map[string][]string)
	for rows.Next() {
		var (
			name  string
			texts []string
		)
		if err := rows.Scan(&name, &texts); err != nil {
			return nil, fmt.Errorf("read the DDL of all replicas: %w", err)
		}
		for i, t := range texts {
			texts[i] = dropImplicitIndexes(t)
		}
		out[name] = texts
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the DDL of all replicas: %w", err)
	}

	return out, nil
}

// Placement is where the objects of a database exist in a cluster.
type Placement struct {
	// Replicas is the number of replicas of the cluster, Shards the number of its shards.
	Replicas, Shards int
	// Hosts is, per object name, the number of replicas that have it.
	Hosts map[string]int
	// PerShard is, per object name, the number of replicas of each shard (by shard
	// number) that have it.
	PerShard map[string]map[int]int
}

// ReplicaPlacement reads system.tables of every replica of the cluster
// (clusterAllReplicas) for database db, and the shard of every replica: the row of
// system.clusters each replica marks is_local (clusterAllReplicas numbers replicas,
// not shards). A replica is told by that number (_shard_num), as host names may be the
// same. An unreachable replica is an error.
func ReplicaPlacement(ctx context.Context, c Conn, cluster, db string) (*Placement, error) {
	p := &Placement{Hosts: make(map[string]int), PerShard: make(map[string]map[int]int)}
	shards, err := replicaShards(ctx, c, cluster)
	if err != nil {
		return nil, err
	}
	p.Replicas = len(shards)
	seen := make(map[int]bool)
	for _, s := range shards {
		seen[s] = true
	}
	p.Shards = len(seen)
	rows, err := c.QueryContext(ctx, `SELECT DISTINCT name, _shard_num
FROM clusterAllReplicas(?, system.tables)
WHERE database = ? AND NOT startsWith(name, '.')`, cluster, db)
	if err != nil {
		return nil, fmt.Errorf("read tables of all replicas: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			name    string
			replica uint32
		)
		if err := rows.Scan(&name, &replica); err != nil {
			return nil, fmt.Errorf("read tables of all replicas: %w", err)
		}
		p.Hosts[name]++
		if p.PerShard[name] == nil {
			p.PerShard[name] = make(map[int]int)
		}
		p.PerShard[name][shards[replica]]++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read tables of all replicas: %w", err)
	}

	return p, nil
}

// replicaShards returns the shard number of every replica of the cluster by the number
// clusterAllReplicas gives it.
func replicaShards(ctx context.Context, c Conn, cluster string) (map[uint32]int, error) {
	var replicas uint64
	q := "SELECT uniqExact(_shard_num) FROM clusterAllReplicas(?, system.one)"
	if err := c.QueryRowContext(ctx, q, cluster).Scan(&replicas); err != nil {
		return nil, fmt.Errorf("count replicas of %s: %w", cluster, err)
	}
	rows, err := c.QueryContext(ctx, `SELECT _shard_num, any(hostName()), min(shard_num), uniqExact(shard_num)
FROM clusterAllReplicas(?, system.clusters)
WHERE cluster = ? AND is_local
GROUP BY _shard_num`, cluster, cluster)
	if err != nil {
		return nil, fmt.Errorf("read shards of %s: %w", cluster, err)
	}
	defer rows.Close()
	out := make(map[uint32]int)
	for rows.Next() {
		var (
			replica  uint32
			host     string
			shard, n uint64
		)
		if err := rows.Scan(&replica, &host, &shard, &n); err != nil {
			return nil, fmt.Errorf("read shards of %s: %w", cluster, err)
		}
		if n > 1 {
			return nil, fmt.Errorf("%w: replica %s is local in %d shards of %s", ErrShardUnknown, host, n, cluster)
		}
		out[replica] = int(shard)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read shards of %s: %w", cluster, err)
	}
	if len(out) != int(replicas) {
		return nil, fmt.Errorf("%w: %d of %d replicas of %s find themselves in system.clusters (is_local)",
			ErrShardUnknown, len(out), replicas, cluster)
	}

	return out, nil
}

// ErrShardUnknown is returned when the shard of a replica cannot be told.
var ErrShardUnknown = errcode.New("server_setup", "the shard of a replica is unknown")

// Version returns the version of the server.
func Version(ctx context.Context, c Conn) (string, error) {
	var v string
	if err := c.QueryRowContext(ctx, "SELECT version()").Scan(&v); err != nil {
		return "", fmt.Errorf("server version: %w", err)
	}

	return v, nil
}
