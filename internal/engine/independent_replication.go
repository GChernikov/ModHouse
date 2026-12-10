package engine

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Only this explicitly selected template is supported by the first
// independent replication slice. It allocates a fresh path using the
// scratch database and server-assigned UUID, never the source identity.
const independentKeeperArgs = "'/clickhouse/{cluster}/{shard}/{database}/{table}-{uuid}', '{replica}'"

var independentKeeperComponent = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func replicatedMergeTree(engine string) bool {
	return strings.HasPrefix(engine, "Replicated") && strings.HasSuffix(engine, "MergeTree")
}

func independentKeeperFile(content string, replicatedDB bool) error {
	sts := sqlfile.Statements(content)
	if len(sts) != 1 {
		return fmt.Errorf("expected one replicated definition")
	}
	st := sts[0]
	c, ok := sqlfile.ParseCreate(st)
	if !ok || c.Kind != sqlfile.Table || c.OnCluster == replicatedDB || c.Database != "" || !independentKeeperComponent.MatchString(c.Name) {
		return fmt.Errorf("expected unqualified replicated CREATE matching database topology")
	}
	engine := sqlfile.EngineOf(st)
	if !replicatedMergeTree(engine) {
		return fmt.Errorf("expected replicated MergeTree family definition")
	}
	for i, tok := range st.Tokens {
		if tok.Off >= c.End && tok.Is("UUID") {
			// The first slice refuses explicit UUIDs, including ambiguous
			// uses of the token, rather than allowing identity reuse.
			return fmt.Errorf("explicit UUID not supported in replicated definition")
		}
		if tok.Kind != sqlfile.Word || !tok.Is(engine) || i+1 >= len(st.Tokens) {
			continue
		}
		p, r, ok := sqlfile.KeeperArgs(st.Tokens, i+1)
		if replicatedDB {
			if ok || (engine == "ReplicatedMergeTree" && st.Tokens[i+1].Is("(")) {
				return fmt.Errorf("explicit Keeper arguments not supported in Replicated database")
			}
			return nil
		}
		if ok && r+1 < len(st.Tokens) && (st.Tokens[r+1].Is(")") || st.Tokens[r+1].Is(",")) &&
			st.Tokens[p].Text+", "+st.Tokens[r].Text == independentKeeperArgs {
			return nil
		}
	}
	return fmt.Errorf("explicit safe Keeper template required")
}

type independentReplicaMacro struct {
	cluster, shard, replica string
	shardNum                int
}

type independentKeeperIdentity struct {
	path, uuid string
}

type independentKeeperGroup struct {
	table string
	shard int
}

// independentReplicationEnv reads the actual macro values on every host.
// Check the configured shard of every host independently of its macro.
// Macro values must be safe path components, not arbitrary fragments.
func (e *Engine) independentReplicationEnv(ctx context.Context, hosts map[string]bool) (string, map[string]independentReplicaMacro, error) {
	srv, err := server.Read(ctx, e.db, e.opts.topology.Cluster)
	if err != nil {
		return "", nil, err
	}
	if !independentKeeperComponent.MatchString(srv.Database) || e.opts.topology.StateEngine != "" {
		return "", nil, fmt.Errorf("independent replication: safe database name and default state engine required")
	}
	shards, err := ddl.ReplicaShards(ctx, e.db, srv.Cluster)
	if err != nil {
		return "", nil, err
	}
	if len(shards) != len(hosts) {
		return "", nil, fmt.Errorf("independent replication: incomplete configured shard mapping")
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
	if err := independentShardMacros(srv.Cluster, hosts, shards, macros); err != nil {
		return "", nil, err
	}
	if e.opts.topology.Replicated {
		defaults, err := server.ReplicaDefaults(ctx, e.db, srv.Cluster)
		if err != nil {
			return "", nil, err
		}
		if len(defaults) != len(hosts) {
			return "", nil, fmt.Errorf("independent replication: incomplete replica defaults")
		}
		for host := range hosts {
			d := defaults[host]
			if d.Path != "/clickhouse/tables/{uuid}/{shard}" || d.Name != "{replica}" {
				return "", nil, fmt.Errorf("independent replication: unsupported replica defaults on %s", host)
			}
		}
	}
	return srv.Database, macros, nil
}

// independentShardMacros validates a bijection between configured shards and
// shard macros. Replica names must also be globally unique: the default
// ModHouse state engine shares one Keeper group across the whole cluster.
func independentShardMacros(cluster string, hosts map[string]bool, shards map[string]int, macros map[string]independentReplicaMacro) error {
	shardNames := make(map[int]string)
	shardNumbers := make(map[string]int)
	replicas := make(map[string]bool)
	for _, host := range slices.Sorted(maps.Keys(hosts)) {
		m := macros[host]
		n := shards[host]
		if n <= 0 || m.cluster != cluster || m.shard == "" || m.replica == "" || replicas[m.replica] {
			return fmt.Errorf("independent replication: inconsistent shard or replica macros on %s", host)
		}
		if old := shardNames[n]; old != "" && old != m.shard {
			return fmt.Errorf("independent replication: different shard macros within configured shard %d", n)
		}
		if old := shardNumbers[m.shard]; old != 0 && old != n {
			return fmt.Errorf("independent replication: shared shard macro across configured shards")
		}
		shardNames[n], shardNumbers[m.shard], replicas[m.replica] = m.shard, n, true
		m.shardNum = n
		macros[host] = m
	}
	return nil
}

// independentReplicationIdentity verifies the actual physical group, not the
// normalized Keeper arguments in schema.lock. The same table must have one
// UUID across the cluster and one path per configured shard; a path may
// belong to only one table/shard group.
func (e *Engine) independentReplicationIdentity(ctx context.Context, names, hosts map[string]bool) (map[independentKeeperGroup]independentKeeperIdentity, error) {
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
WHERE database = ? AND startsWith(engine, 'Replicated') AND endsWith(engine, 'MergeTree')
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
	groups := make(map[independentKeeperGroup]independentKeeperIdentity)
	seen := make(map[key]bool)
	paths := make(map[string]independentKeeperGroup)
	tableUUIDs := make(map[string]string)
	shardSizes := make(map[int]uint64)
	for _, m := range macros {
		shardSizes[m.shardNum]++
	}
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
		if e.opts.topology.Replicated {
			want = "/clickhouse/tables/" + uuid + "/" + m.shard
		}
		if !hosts[host] || seen[k] || uuid == "" || uuid == "00000000-0000-0000-0000-000000000000" ||
			path != want || replica != m.replica || count != shardSizes[m.shardNum] {
			return nil, fmt.Errorf("independent replication: unexpected Keeper identity for %s on %s", name, host)
		}
		group := independentKeeperGroup{table: name, shard: m.shardNum}
		if old, ok := groups[group]; ok && (old.path != path || old.uuid != uuid) {
			return nil, fmt.Errorf("independent replication: split Keeper group for %s in shard %d", name, m.shardNum)
		}
		if old := tableUUIDs[name]; old != "" && old != uuid {
			return nil, fmt.Errorf("independent replication: different UUIDs for %s across shards", name)
		}
		if other, ok := paths[path]; ok && other != group {
			return nil, fmt.Errorf("independent replication: shared Keeper path between groups")
		}
		tableUUIDs[name] = uuid
		groups[group] = independentKeeperIdentity{path: path, uuid: uuid}
		paths[path] = group
		seen[k] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(seen) != len(names)*len(hosts) || len(groups) != len(names)*len(shardSizes) {
		return nil, fmt.Errorf("independent replication: incomplete Keeper group")
	}
	return groups, nil
}

func independentDisjointGroups(source, target map[independentKeeperGroup]independentKeeperIdentity) error {
	for name, a := range source {
		for _, b := range target {
			if a.path == b.path || a.uuid == b.uuid {
				return fmt.Errorf("independent replication: source and scratch share identity for %s in shard %d", name.table, name.shard)
			}
		}
	}
	return nil
}
