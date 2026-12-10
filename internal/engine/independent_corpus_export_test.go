//go:build integration && corpus

package engine

import "context"

// IndependentSchemasForCorpus exercises the single structural generator in
// the offline fixture environment. No public API is exposed.
func (e *Engine) IndependentSchemasForCorpus(ctx context.Context, vars Vars) ([]*Dump, Vars, error) {
	return e.independentSchemas(ctx, vars, independentScope{isolated: true})
}
