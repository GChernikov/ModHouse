//go:build integration && corpus

package engine

import "context"

// IndependentSchemasForCorpus is test-only. External corpus tests must call
// the production independent path without exposing a premature public API.
func (e *Engine) IndependentSchemasForCorpus(ctx context.Context, vars Vars, isolatedStreams bool) ([]*Dump, Vars, error) {
	return e.independentSchemas(ctx, vars, independentScope{isolatedStreams: isolatedStreams})
}

// IndependentEngineForCorpus exposes the production admission predicate to
// the diagnostic inventory. Avoid maintaining a second engine allowlist.
func IndependentEngineForCorpus(name string) bool {
	return independentEngine(name)
}

// StructuralSchemasForCorpus is an experiment for the pinned disposable
// standalone fixtures, not a safe general-purpose public entry point.
func (e *Engine) StructuralSchemasForCorpus(ctx context.Context, vars Vars, isolatedStreams bool) ([]*Dump, Vars, error) {
	return e.independentSchemas(ctx, vars, independentScope{isolatedStreams: isolatedStreams, structuralOnly: true})
}
