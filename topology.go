package modhouse

// Topology describes how modhouse talks to ClickHouse (docs/DESIGN.md, "Topology").
// User SQL is never rewritten; the topology affects the state tables, the on_cluster
// rule and verification.
type Topology struct {
	// Cluster is the cluster name for ON CLUSTER of service DDL, usually "{cluster}".
	// Empty means single-node topology.
	Cluster string
	// StateEngine is the engine of the state tables; "{table}" is replaced with the
	// table name. Empty selects the default for the topology.
	StateEngine string
	// InsertQuorum for state writes; 0 disables it.
	InsertQuorum int
	// Settings are added to state writes and ON CLUSTER DDL (for example
	// distributed_ddl_task_timeout). distributed_ddl_output_mode is always 'throw'.
	Settings map[string]string
}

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

// IsCluster reports whether the topology is a cluster.
func (t Topology) IsCluster() bool { return t.Cluster != "" }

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
