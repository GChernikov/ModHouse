package modhouse

import (
	"io/fs"
	"log/slog"
)

// VarSource provides values for ${NAME} placeholders in SQL files.
type VarSource interface {
	// LookupVar returns the value and whether the variable is defined. An empty value
	// is a defined value.
	LookupVar(name string) (string, bool)
}

// Vars is a VarSource backed by a map.
type Vars map[string]string

// LookupVar implements VarSource.
func (v Vars) LookupVar(name string) (string, bool) {
	s, ok := v[name]

	return s, ok
}

// Option configures an Engine.
type Option func(*options)

type options struct {
	topology Topology
	phases   []Phase
	rules    []Rule
	disabled map[string]bool
	vars     VarSource
	logger   *slog.Logger
	rootName string
}

func defaultOptions() options {
	return options{
		phases:   DefaultPhases(),
		disabled: make(map[string]bool),
		logger:   slog.New(slog.DiscardHandler),
	}
}

// WithTopology sets the topology; default SingleNode().
func WithTopology(t Topology) Option { return func(o *options) { o.topology = t } }

// WithPhases replaces the phase definitions; default DefaultPhases().
func WithPhases(phases ...Phase) Option { return func(o *options) { o.phases = phases } }

// WithRules adds custom validation rules, run after the built-in ones.
func WithRules(rules ...Rule) Option { return func(o *options) { o.rules = append(o.rules, rules...) } }

// DisableRules turns off rules by name (built-in or custom).
func DisableRules(names ...string) Option {
	return func(o *options) {
		for _, n := range names {
			o.disabled[n] = true
		}
	}
}

// WithVars sets the source of values for ${NAME} placeholders. Without it no variable
// is defined.
func WithVars(src VarSource) Option { return func(o *options) { o.vars = src } }

// WithLogger sets the logger; default discards all records.
func WithLogger(l *slog.Logger) Option { return func(o *options) { o.logger = l } }

// WithRootModuleName names the module of a single-module project whose module.yaml
// has no name (an fs.FS root has no directory name). Default "main".
func WithRootModuleName(name string) Option { return func(o *options) { o.rootName = name } }

// RunOption configures one operation.
type RunOption func(*runOptions)

type runOptions struct {
	modules []string
	base    fs.FS
}

// Modules selects modules; empty names are ignored, so a list may be built from env.
// Dependencies are always included. Without it all modules are selected.
func Modules(names ...string) RunOption {
	return func(o *runOptions) {
		for _, n := range names {
			if n != "" {
				o.modules = append(o.modules, n)
			}
		}
	}
}

// BaseFS is the modules fs.FS at the base ref; Validate then also runs rule
// migration_order.
func BaseFS(fsys fs.FS) RunOption { return func(o *runOptions) { o.base = fsys } }

func newRunOptions(opts []RunOption) runOptions {
	var o runOptions
	for _, opt := range opts {
		opt(&o)
	}

	return o
}
