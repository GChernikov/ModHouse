package engine

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/server"
)

// clusterCatalogEngine permits homogeneous local storage and views with
// dependencies checked separately by validateCatalogObjects.
func clusterCatalogEngine(engine string) bool {
	return strings.HasSuffix(engine, "MergeTree") && !strings.HasPrefix(engine, "Shared") ||
		engine == "View" || engine == engineMaterializedView || engine == engineDistributed
}

// independentClusterCatalog verifies one homogeneous cluster against
// a fixed, canonical schema. Every configured replica must respond, host
// names must be unique and every database must exist. It is intentionally
// strict: no per-object placement policy or remote
// engine arguments are inferred. nil expected means an empty schema.
// When state tables are allowed, only ModHouse's own state tables are ignored.
func (e *Engine) independentClusterCatalog(ctx context.Context,
	expected map[string]string, allowState bool) (map[string]bool, error) {
	srv, err := server.Read(ctx, e.db, e.opts.topology.Cluster)
	if err != nil {
		return nil, err
	}
	wantEngine := "Atomic"
	if e.opts.topology.Replicated {
		wantEngine = "Replicated"
	}
	// A Replicated database also registers a dynamic cluster under its
	// database name. It may collide with the static remote_servers name.
	// The catalog queries below use the configured static cluster; count
	// only its entries rather than counting both logical registrations.
	var configured uint64
	if err := e.db.QueryRowContext(ctx, "SELECT count() FROM system.clusters "+
		"WHERE cluster = ? AND database_shard_name = '' AND database_replica_name = ''", srv.Cluster).
		Scan(&configured); err != nil {
		return nil, err
	}
	rows, err := e.db.QueryContext(ctx, `SELECT hostName(), engine FROM clusterAllReplicas(?, system.databases)
WHERE name = ? SETTINGS skip_unavailable_shards = 0`, srv.Cluster, srv.Database)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hosts := make(map[string]bool)
	for rows.Next() {
		var host, engine string
		if err := rows.Scan(&host, &engine); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if hosts[host] || engine != wantEngine {
			_ = rows.Close()
			return nil, fmt.Errorf("%w: duplicate host or unexpected database engine on %s", errClusterProof, host)
		}
		hosts[host] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if configured == 0 || uint64(len(hosts)) != configured {
		return nil, fmt.Errorf("%w: database found on %d of %d configured replicas",
			errClusterProof, len(hosts), configured)
	}
	k := &ddl.Canonicalizer{Conn: e.db, DB: srv.Database, Objects: make(map[string]bool)}
	for name := range expected {
		k.Objects[name] = true
	}
	// Buffer metadata before using the connection pool to format DDL.
	rows, err = e.db.QueryContext(ctx, `SELECT hostName(), name, engine, create_table_query
FROM clusterAllReplicas(?, system.tables)
WHERE database = ? AND NOT is_temporary AND NOT startsWith(name, '.')
SETTINGS skip_unavailable_shards = 0`, srv.Cluster, srv.Database)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type object struct {
		host, name, engine, raw string
	}
	var objects []object
	for rows.Next() {
		var o object
		if err := rows.Scan(&o.host, &o.name, &o.engine, &o.raw); err != nil {
			_ = rows.Close()
			return nil, err
		}
		objects = append(objects, o)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	seen := make(map[string]map[string]bool, len(hosts))
	for host := range hosts {
		seen[host] = make(map[string]bool)
	}
	for _, o := range objects {
		if !hosts[o.host] {
			return nil, fmt.Errorf("%w: unexpected host %s", errClusterProof, o.host)
		}
		if allowState && DefaultStateTables().Has(o.name) {
			continue
		}
		want, ok := expected[o.name]
		if !ok || seen[o.host][o.name] || !clusterCatalogEngine(o.engine) {
			return nil, fmt.Errorf("%w: unexpected object %s on %s", errClusterProof, o.name, o.host)
		}
		actual, err := k.Canonical(ctx, o.raw)
		if err != nil {
			return nil, err
		}
		// No masked values or semantic guesses in the first cluster slice.
		if hiddenLiteral(actual) || actual != want {
			return nil, fmt.Errorf("%w: different DDL for %s on %s", errClusterProof, o.name, o.host)
		}
		seen[o.host][o.name] = true
	}
	for host, names := range seen {
		if len(names) != len(expected) {
			return nil, fmt.Errorf("%w: missing objects on %s", errClusterProof, host)
		}
	}
	return hosts, nil
}

func sameIndependentHosts(want, got map[string]bool) error {
	if !maps.Equal(want, got) {
		return fmt.Errorf("%w: replica set changed", errClusterProof)
	}
	return nil
}
