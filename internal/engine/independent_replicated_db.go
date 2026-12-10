package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/gchernikov/modhouse/internal/server"
)

type independentDatabaseLog struct {
	path string
	ptr  uint64
}

// independentDatabaseIdentity reads the physical DDL-log identity and checks
// that every configured host is present and caught up. Unlike the normal
// replicated installer this proof does not accept queued DDL on inactive
// replicas. The caller must keep source DDL quiescent throughout the proof.
func (e *Engine) independentDatabaseIdentity(ctx context.Context, hosts map[string]bool) (independentDatabaseLog, error) {
	srv, err := server.Read(ctx, e.db, e.opts.topology.Cluster)
	if err != nil {
		return independentDatabaseLog{}, err
	}
	var count, ready uint64
	if err := e.db.QueryRowContext(ctx, "SELECT count(), countIf(is_active = 1 AND replication_lag = 0) FROM system.clusters WHERE cluster = ? AND database_shard_name != '' AND database_replica_name != ''", srv.Database).Scan(&count, &ready); err != nil {
		return independentDatabaseLog{}, err
	}
	if count != uint64(len(hosts)) || ready != count {
		return independentDatabaseLog{}, fmt.Errorf("independent replicated database: incomplete or lagging DDL group")
	}
	rows, err := e.db.QueryContext(ctx, `SELECT hostName(), zookeeper_path, log_ptr, max_log_ptr
FROM clusterAllReplicas(?, system.database_replicas) WHERE database = ?
SETTINGS skip_unavailable_shards = 0`, srv.Cluster, srv.Database)
	if err != nil {
		return independentDatabaseLog{}, err
	}
	defer rows.Close()
	var identity independentDatabaseLog
	seen := make(map[string]bool)
	for rows.Next() {
		var host, path string
		var ptr, maxPtr uint64
		if err := rows.Scan(&host, &path, &ptr, &maxPtr); err != nil {
			return independentDatabaseLog{}, err
		}
		current := independentDatabaseLog{path: path, ptr: ptr}
		if !hosts[host] || seen[host] || path == "" || path == "/" || ptr != maxPtr ||
			(identity.path != "" && current != identity) {
			return independentDatabaseLog{}, fmt.Errorf("independent replicated database: inconsistent DDL identity or log on %s", host)
		}
		identity = current
		seen[host] = true
	}
	if err := rows.Err(); err != nil {
		return independentDatabaseLog{}, err
	}
	if len(seen) != len(hosts) || identity.path == "" {
		return independentDatabaseLog{}, fmt.Errorf("independent replicated database: incomplete DDL identity")
	}
	return identity, nil
}

func independentDisjointDatabaseLogs(source, target independentDatabaseLog) error {
	a, b := strings.TrimRight(source.path, "/"), strings.TrimRight(target.path, "/")
	if a == "" || b == "" || a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") {
		return fmt.Errorf("independent replicated database: source and scratch DDL paths overlap")
	}
	return nil
}
