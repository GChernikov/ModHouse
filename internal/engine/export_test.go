package engine

// SkipProjectErrors leaves project errors out, for tests of what the engine does
// behind them (an install without schema.lock, the runner refusing SET).
func SkipProjectErrors(names ...string) Option {
	return func(o *options) {
		for _, n := range names {
			o.skip[n] = true
		}
	}
}
