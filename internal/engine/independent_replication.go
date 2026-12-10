package engine

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Only this explicitly selected template is supported by the first
// independent replication slice. It allocates a fresh path using the
// scratch database and server-assigned UUID, never the source identity.
const independentKeeperArgs = "'/clickhouse/{cluster}/{shard}/{database}/{table}-{uuid}', '{replica}'"

var independentKeeperComponent = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func independentKeeperFile(content string) error {
	sts := sqlfile.Statements(content)
	if len(sts) != 1 {
		return fmt.Errorf("expected one replicated definition")
	}
	st := sts[0]
	c, ok := sqlfile.ParseCreate(st)
	if !ok || c.Kind != sqlfile.Table || !c.OnCluster || c.Database != "" || !independentKeeperComponent.MatchString(c.Name) {
		return fmt.Errorf("expected unqualified replicated CREATE ON CLUSTER")
	}
	for i, tok := range st.Tokens {
		if tok.Off >= c.End && tok.Is("UUID") {
			// The first slice refuses explicit UUIDs, including ambiguous
			// uses of the token, rather than allowing identity reuse.
			return fmt.Errorf("explicit UUID not supported in replicated definition")
		}
		if tok.Kind != sqlfile.Word || !tok.Is("ReplicatedMergeTree") || i+1 >= len(st.Tokens) {
			continue
		}
		p, r, ok := sqlfile.KeeperArgs(st.Tokens, i+1)
		if ok && r+1 < len(st.Tokens) && st.Tokens[r+1].Is(")") &&
			st.Tokens[p].Text+", "+st.Tokens[r].Text == independentKeeperArgs {
			return nil
		}
	}
	return fmt.Errorf("explicit safe Keeper template required")
}

type independentReplicaMacro struct {
	cluster, shard, replica string
}

type independentKeeperIdentity struct {
	path, replica, uuid string
}

// independentReplicationEnv reads the actual macro values on every host.
// Restrict the first implementation to a single configured shard. Macro
// values must be safe path components, not arbitrary Keeper path fragments.
func (e *Engine) independentReplicationEnv(ctx context.Context, hosts map[string]bool) (string, map[string]independentReplicaMacro, error) {
	srv, err := server.Read(ctx, e.db, e.opts.topology.Cluster)
	if err != nil {
		return "", nil, err
	}
	if !independentKeeperComponent.MatchString(srv.Database) || e.opts.topology.StateEngine != "" {
		return "", nil, fmt.Errorf("independent replication: safe database name and default state engine required")
	}
	var shards uint64
	if err := e.db.QueryRowContext(ctx, "SELECT uniqExact(shard_num) FROM system.clusters WHERE cluster = ?", srv.Cluster).Scan(&shards); err != nil {
		return "", nil, err
	}
	if shards != 1 {
		return "", nil, fmt.Errorf("independent replication: one shard required")
	}
	rows, err := e.db.QueryContext(ctx, `SELECT hostName(), macro, substitution
FROM clusterAllReplicas(?, system.macros) WHERE macro IN ('cluster', 'shard', 'replica')
SETTINGS skip_unavailable_shards = 0`, srv.Cluster)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	macros := make(map[string]independentReplicaMacro)
	for rows.Next() {
		var host, name, value string
		if err := rows.Scan(&host, &name, &value); err != nil {
			return "", nil, err
		}
		if !hosts[host] || !independentKeeperComponent.MatchString(value) {
			return "", nil, fmt.Errorf("independent replication: unsafe or unexpected macro on %s", host)
		}
		m := macros[host]
		switch name {
		case "cluster":
			if m.cluster != "" {
				return "", nil, fmt.Errorf("independent replication: duplicate cluster macro")
			}
			m.cluster = value
		case "shard":
			if m.shard != "" {
				return "", nil, fmt.Errorf("independent replication: duplicate shard macro")
			}
			m.shard = value
		case "replica":
			if m.replica != "" {
				return "", nil, fmt.Errorf("independent replication: duplicate replica macro")
			}
			m.replica = value
		}
		macros[host] = m
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	var shard string
	replicas := make(map[string]bool)
	for _, host := range slices.Sorted(maps.Keys(hosts)) {
		m := macros[host]
		if m.cluster != srv.Cluster || m.shard == "" || m.replica == "" || replicas[m.replica] || (shard != "" && m.shard != shard) {
			return "", nil, fmt.Errorf("independent replication: inconsistent one-shard macros on %s", host)
		}
		replicas[m.replica] = true
		shard = m.shard
	}
	return srv.Database, macros, nil
}

// independentReplicationIdentity verifies the actual physical group, not the
// normalized Keeper arguments in schema.lock. The same table must have one
// UUID and path across all replicas; a path may belong to only one table.
func (e *Engine) independentReplicationIdentity(ctx context.Context, names, hosts map[string]bool) (map[string]independentKeeperIdentity, error) {
	db, macros, err := e.independentReplicationEnv(ctx, hosts)
	if err != nil {
		return nil, err
	}
	srv, err := server.Read(ctx, e.db, e.opts.topology.Cluster)
	if err != nil {
		return nil, err
	}
	rows, err := e.db.QueryContext(ctx, `SELECT hostName(), name, toString(uuid)
FROM clusterAllReplicas(?, system.tables)
WHERE database = ? AND engine = 'ReplicatedMergeTree'
SETTINGS skip_unavailable_shards = 0`, srv.Cluster, db)
	if err != nil {
		return nil, err
	}
	type key struct{ host, table string }
	uuids := make(map[key]string)
	for rows.Next() {
		var host, name, uuid string
		if err := rows.Scan(&host, &name, &uuid); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if names[name] {
			uuids[key{host, name}] = uuid
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	rows, err = e.db.QueryContext(ctx, `SELECT hostName(), table, zookeeper_path, replica_name, total_replicas
FROM clusterAllReplicas(?, system.replicas) WHERE database = ?
SETTINGS skip_unavailable_shards = 0`, srv.Cluster, db)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := make(map[string]independentKeeperIdentity)
	seen := make(map[key]bool)
	paths := make(map[string]string)
	for rows.Next() {
		var host, name, path, replica string
		var count uint64
		if err := rows.Scan(&host, &name, &path, &replica, &count); err != nil {
			return nil, err
		}
		if !names[name] {
			continue
		}
		k := key{host, name}
		uuid, m := uuids[k], macros[host]
		want := "/clickhouse/" + m.cluster + "/" + m.shard + "/" + db + "/" + name + "-" + uuid
		if !hosts[host] || seen[k] || uuid == "" || uuid == "00000000-0000-0000-0000-000000000000" ||
			path != want || replica != m.replica || count != uint64(len(hosts)) {
			return nil, fmt.Errorf("independent replication: unexpected Keeper identity for %s on %s", name, host)
		}
		if old, ok := groups[name]; ok && (old.path != path || old.uuid != uuid) {
			return nil, fmt.Errorf("independent replication: split Keeper group for %s", name)
		}
		if other, ok := paths[path]; ok && other != name {
			return nil, fmt.Errorf("independent replication: shared Keeper path between objects")
		}
		groups[name] = independentKeeperIdentity{path: path, uuid: uuid}
		paths[path] = name
		seen[k] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(seen) != len(names)*len(hosts) || len(groups) != len(names) {
		return nil, fmt.Errorf("independent replication: incomplete Keeper group")
	}
	return groups, nil
}

func independentDisjointGroups(source, target map[string]independentKeeperIdentity) error {
	for name, a := range source {
		for _, b := range target {
			if a.path == b.path || a.uuid == b.uuid {
				return fmt.Errorf("independent replication: source and scratch share identity for %s", name)
			}
		}
	}
	return nil
}
