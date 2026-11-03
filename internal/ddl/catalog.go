// Package ddl reads the ClickHouse catalog (objects, dependencies, replicas), collects
// SHOW CREATE output, normalises DDL for comparison and transforms it into schema files
// (docs/spec/TESTS_FORMAT.md, "DDL normalisation"; docs/spec/CLI.md, "dump").
package ddl

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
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
	// Dependents are the objects of the same database that read from the table
	// (system.tables.dependencies_table), e.g. materialized views.
	Dependents []string
}

// CurrentDatabase returns the database of the connection.
func CurrentDatabase(ctx context.Context, c Conn) (string, error) {
	var db string
	if err := c.QueryRowContext(ctx, "SELECT currentDatabase()").Scan(&db); err != nil {
		return "", fmt.Errorf("current database: %w", err)
	}

	return db, nil
}

// Tables lists the objects of the current database, sorted by name. Temporary tables
// and names starting with "." (the .inner tables of materialized views, whose names
// depend on UUIDs) are skipped.
func Tables(ctx context.Context, c Conn) ([]Table, error) {
	rows, err := c.QueryContext(ctx, `SELECT name, engine,
    arrayFilter((n, d) -> d = database, dependencies_table, dependencies_database)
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
		if err := rows.Scan(&t.Name, &t.Engine, &t.Dependents); err != nil {
			return nil, fmt.Errorf("list tables: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}

	return out, nil
}

// ShowCreate returns SHOW CREATE TABLE of an object of the current database.
func ShowCreate(ctx context.Context, c Conn, name string) (string, error) {
	var ddl string
	q := "SHOW CREATE TABLE `" + strings.ReplaceAll(name, "`", "``") + "`"
	if err := c.QueryRowContext(ctx, q).Scan(&ddl); err != nil {
		return "", fmt.Errorf("show create %s: %w", name, err)
	}

	return ddl, nil
}

// Collect returns SHOW CREATE TABLE of every named object.
func Collect(ctx context.Context, c Conn, names []string) (map[string]string, error) {
	out := make(map[string]string, len(names))
	for _, n := range names {
		ddl, err := ShowCreate(ctx, c, n)
		if err != nil {
			return nil, err
		}
		out[n] = ddl
	}

	return out, nil
}

// Placement is where the objects of a database exist in a cluster.
type Placement struct {
	// Replicas is the number of replicas of the cluster.
	Replicas int
	// Hosts is, per object name, the number of replicas that have it.
	Hosts map[string]int
}

// ReplicaPlacement reads system.tables of every replica of the cluster
// (clusterAllReplicas) for database db. An unreachable replica is an error.
func ReplicaPlacement(ctx context.Context, c Conn, cluster, db string) (*Placement, error) {
	p := &Placement{Hosts: make(map[string]int)}
	var replicas uint64
	q := "SELECT uniqExact(hostName()) FROM clusterAllReplicas(?, system.one)"
	if err := c.QueryRowContext(ctx, q, cluster).Scan(&replicas); err != nil {
		return nil, fmt.Errorf("count replicas of %s: %w", cluster, err)
	}
	p.Replicas = int(replicas)
	rows, err := c.QueryContext(ctx, `SELECT name, uniqExact(hostName())
FROM clusterAllReplicas(?, system.tables)
WHERE database = ? AND NOT startsWith(name, '.')
GROUP BY name`, cluster, db)
	if err != nil {
		return nil, fmt.Errorf("read tables of all replicas: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			name string
			n    uint64
		)
		if err := rows.Scan(&name, &n); err != nil {
			return nil, fmt.Errorf("read tables of all replicas: %w", err)
		}
		p.Hosts[name] = int(n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read tables of all replicas: %w", err)
	}

	return p, nil
}
