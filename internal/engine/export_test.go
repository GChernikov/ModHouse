package engine

import "context"

// ProveSchema is the check InstallSchema ends with, of a database as it is.
func (e *Engine) ProveSchema(ctx context.Context) error {
	r, _, err := e.planSchema(ctx, nil)
	if err != nil {
		return err
	}

	return r.proveSchema(ctx)
}

// SkipProjectErrors leaves project errors out, for tests of what the engine does
// behind them (an install without schema.lock, the runner refusing SET).
func SkipProjectErrors(names ...string) Option {
	return func(o *options) {
		for _, n := range names {
			o.skip[n] = true
		}
	}
}

// WithAppliedBy sets the identifier recorded with every state row; default the host
// name.
func WithAppliedBy(id string) Option { return func(o *options) { o.appliedBy = id } }

// SingleNode returns the topology of a single ClickHouse server.
func SingleNode() Topology { return Topology{} }

// Cluster returns a cluster topology; an empty engineTemplate selects the default
// replicated engine.
func Cluster(name, engineTemplate string) Topology {
	return Topology{Cluster: name, StateEngine: engineTemplate}
}
