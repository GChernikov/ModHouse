package engine

import "github.com/gchernikov/modhouse/internal/state"

// Topology describes how modhouse talks to ClickHouse (docs/DESIGN.md, "Topology").
// User SQL is never rewritten; the topology affects the state tables, the on_cluster
// rule and verification.
type Topology struct {
	// Cluster is the cluster name for ON CLUSTER of service DDL, usually "{cluster}",
	// and the cluster whose replicas verify reads. Empty means single-node topology.
	Cluster string
	// Replicated (with Cluster) is the topology of a database with engine Replicated:
	// its log applies DDL on every replica, so no statement has ON CLUSTER (refused
	// there), every object is on every replica, distributed DDL waits for the active
	// replicas only, and unfinished DDL is the lag of a replica behind that log.
	Replicated bool
	// StateEngine is the engine of the state tables; "{table}" is replaced with the
	// table name. Empty selects the default for the topology.
	StateEngine string
	// InsertQuorum of state writes in cluster topology: 0 (default) the number of
	// replicas of the versions table, read from system.replicas; NoInsertQuorum
	// disables it.
	InsertQuorum int
	// Settings are set per query on state writes, state DDL and every statement of
	// user SQL (for example distributed_ddl_task_timeout). In cluster topology
	// distributed_ddl_output_mode is always 'throw'; New rejects another value.
	Settings map[string]string
	// DDLQueuePath is the Keeper path of the distributed DDL queue (distributed_ddl.path
	// in the configuration of the server), read for unfinished DDL of the database; empty
	// is DefaultDDLQueuePath.
	DDLQueuePath string
}

// DefaultDDLQueuePath is distributed_ddl.path of a server that does not set it.
const DefaultDDLQueuePath = state.DefaultDDLQueue

// NoInsertQuorum as Topology.InsertQuorum writes the state without insert_quorum.
const NoInsertQuorum = -1

// Default state table engines (docs/spec/CONFIG.md).
const (
	DefaultSingleStateEngine  = "MergeTree"
	DefaultClusterStateEngine = "ReplicatedMergeTree('/clickhouse/tables/{cluster}/{database}/{table}', '{replica}')"
)

// SingleNode returns the topology of a single ClickHouse server.
func SingleNode() Topology { return Topology{} }

// Cluster returns a cluster topology; an empty engineTemplate selects the default
// replicated engine.
func Cluster(name, engineTemplate string) Topology {
	return Topology{Cluster: name, StateEngine: engineTemplate}
}

// IsCluster reports whether the topology is a cluster (cluster or replicated): more
// than one replica, read by verify.
func (t Topology) IsCluster() bool { return t.Cluster != "" }

// OnCluster is the cluster of ON CLUSTER for the DDL of modhouse: "" in single and
// replicated topology.
func (t Topology) OnCluster() string {
	if t.Replicated {
		return ""
	}

	return t.Cluster
}

// Engine returns the state table engine with defaults applied.
func (t Topology) Engine() string {
	switch {
	case t.StateEngine != "":
		return t.StateEngine
	case t.IsCluster():
		return DefaultClusterStateEngine
	default:
		return DefaultSingleStateEngine
	}
}
