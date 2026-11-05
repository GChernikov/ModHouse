// Package project is the domain model of a modhouse project: modules, schema phases,
// migrations and phase definitions. It has no dependencies on other modhouse packages;
// internal/loader fills it from an fs.FS.
package project

import (
	"path"
	"slices"
	"strings"
)

// Replicas tells where the objects of a phase exist in cluster topology.
type Replicas string

const (
	ReplicasAll Replicas = "all"
	ReplicasOne Replicas = "one"
)

// Phase is a phase definition from the project configuration.
type Phase struct {
	Name     string
	Tags     []string
	Exempt   []string // rule names not applied to files of this phase
	Replicas Replicas // "" means all
}

// HasTag reports whether the phase has the tag.
func (p Phase) HasTag(tag string) bool { return slices.Contains(p.Tags, tag) }

// Exempts reports whether the rule is not applied to files of this phase.
func (p Phase) Exempts(rule string) bool { return slices.Contains(p.Exempt, rule) }

// DefaultPhases returns the phases used when the configuration declares none
// (docs/spec/MODULE_FORMAT.md, "Phases").
func DefaultPhases() []Phase {
	external := []string{"external"}

	return []Phase{
		{Name: "table", Replicas: ReplicasAll},
		{Name: "dict", Replicas: ReplicasAll},
		{Name: "view", Replicas: ReplicasAll},
		{Name: "mv", Replicas: ReplicasAll},
		{Name: "rmv", Exempt: []string{"on_cluster"}, Replicas: ReplicasOne},
		{Name: "source", Tags: external, Replicas: ReplicasAll},
		{Name: "source_mv", Tags: external, Replicas: ReplicasAll},
		{Name: "sink", Tags: external, Replicas: ReplicasAll},
		{Name: "sink_mv", Tags: external, Replicas: ReplicasAll},
	}
}

// Layout is the project layout.
type Layout string

const (
	SingleModule Layout = "single"
	MultiModule  Layout = "multi"
)

// Visibility of a module.
type Visibility string

const (
	Public  Visibility = "public"
	Private Visibility = "private"
)

// Project is a loaded project.
type Project struct {
	Layout  Layout
	Modules []*Module // in directory order
}

// Module returns the first module with the name, or nil.
func (p *Project) Module(name string) *Module {
	for _, m := range p.Modules {
		if m.Name == name {
			return m
		}
	}

	return nil
}

// Module is one module of the project.
type Module struct {
	Name       string
	Dir        string // path in the fs.FS; "." for a single-module project at the root
	Manifest   string // path of module.yaml, "" when absent
	DependsOn  []string
	Prefix     string
	Visibility Visibility

	HasSchema   bool        // schema/ exists
	Phases      []*PhaseDir // subdirectories of schema/: valid ones by number, then invalid by name
	Migrations  []*Migration
	Repeatables []*File
	HasLock     bool  // schema.lock exists
	Lock        *Lock // parsed schema.lock, nil when absent or unreadable
	// LockErr is why schema.lock cannot be read (e.g. an older format); reported where
	// the lock is compared, so that schema refresh can still regenerate it.
	LockErr error
}

// SchemaFiles returns the files of all phase directories in application order.
func (m *Module) SchemaFiles() []*File {
	var out []*File
	for _, p := range m.Phases {
		out = append(out, p.Files...)
	}

	return out
}

// SQLFiles returns all SQL files of the module: schema, migrations, repeatables.
func (m *Module) SQLFiles() []*File {
	out := m.SchemaFiles()
	for _, mig := range m.Migrations {
		out = append(out, &mig.File)
	}

	return append(out, m.Repeatables...)
}

// PhaseDir is a directory under schema/.
type PhaseDir struct {
	Dir    string // directory name, e.g. "01_table"
	Path   string
	Number int
	Phase  string // phase name parsed from Dir
	Valid  bool   // Dir matches ^(\d+)_([a-z0-9_]+)$
	Files  []*File
}

// File is an SQL file.
type File struct {
	Path    string // path in the fs.FS
	Content []byte
}

// Name returns the base name of the file.
func (f *File) Name() string { return path.Base(f.Path) }

// Stem returns the base name without the .sql extension.
func (f *File) Stem() string { return strings.TrimSuffix(f.Name(), ".sql") }

// Migration is a file directly in migrations/.
type Migration struct {
	File
	Version     int64 // 14-digit timestamp
	Description string
	Valid       bool // name matches YYYYMMDDHHMMSS_<description>.sql
}
