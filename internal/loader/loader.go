// Package loader reads a project (modules, schema phases, migrations) from an fs.FS
// into the model of internal/project.
//
// Loading is lenient about naming: invalid phase directories and migration file names
// are kept with Valid=false so that the rules can report all of them at once. Only
// unreadable files, invalid module.yaml and an empty project are errors.
package loader

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/gchernikov/modhouse/internal/project"
)

// Paths and patterns of docs/spec/MODULE_FORMAT.md.
const (
	ManifestFile  = "module.yaml"
	SchemaDir     = "schema"
	MigrationsDir = "migrations"
	RepeatableDir = "repeatable"
	LockFile      = "schema.lock"
)

var (
	phaseDirPattern  = regexp.MustCompile(`^(\d+)_([a-z0-9_]+)$`)
	migrationPattern = regexp.MustCompile(`^(\d{14})_(.*)\.sql$`)
)

var (
	// ErrNoModules is returned when the project contains no modules.
	ErrNoModules = errors.New("no modules found")
	// ErrInvalidManifest is returned for a module.yaml with unknown keys or values.
	ErrInvalidManifest = errors.New("invalid module.yaml")
)

// Options control loading.
type Options struct {
	// RootName is the module name for a single-module project without a name in
	// module.yaml (the fs.FS root has no name of its own). Default "main".
	RootName string
}

// Load reads the project at the root of fsys.
func Load(fsys fs.FS, opts Options) (*project.Project, error) {
	if opts.RootName == "" {
		opts.RootName = "main"
	}

	single, err := isModuleDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	if single {
		m, err := loadModule(fsys, ".", opts.RootName)
		if err != nil {
			return nil, err
		}

		return &project.Project{Layout: project.SingleModule, Modules: []*project.Module{m}}, nil
	}

	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read modules dir: %w", err)
	}
	p := &project.Project{Layout: project.MultiModule}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		ok, err := isModuleDir(fsys, e.Name())
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		m, err := loadModule(fsys, e.Name(), e.Name())
		if err != nil {
			return nil, err
		}
		p.Modules = append(p.Modules, m)
	}
	if len(p.Modules) == 0 {
		return nil, ErrNoModules
	}

	return p, nil
}

// isModuleDir reports whether dir contains module.yaml, schema/ or migrations/.
func isModuleDir(fsys fs.FS, dir string) (bool, error) {
	for _, name := range []string{ManifestFile, SchemaDir, MigrationsDir} {
		_, err := fs.Stat(fsys, path.Join(dir, name))
		switch {
		case err == nil:
			return true, nil
		case !errors.Is(err, fs.ErrNotExist):
			return false, err
		}
	}

	return false, nil
}

func loadModule(fsys fs.FS, dir, defaultName string) (*project.Module, error) {
	m := &project.Module{Name: defaultName, Dir: dir, Visibility: project.Public}
	if err := readManifest(fsys, m); err != nil {
		return nil, err
	}
	if err := readSchema(fsys, m); err != nil {
		return nil, err
	}
	if err := readMigrations(fsys, m); err != nil {
		return nil, err
	}
	lockPath := path.Join(dir, LockFile)
	data, err := fs.ReadFile(fsys, lockPath)
	switch {
	case err == nil:
		m.HasLock = true
		if m.Lock, err = project.ParseLock(data); err != nil {
			return nil, fmt.Errorf("%s: %w", lockPath, err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}

	return m, nil
}

type manifest struct {
	Name       string             `yaml:"name"`
	DependsOn  []string           `yaml:"depends_on"`
	Prefix     string             `yaml:"prefix"`
	Visibility project.Visibility `yaml:"visibility"`
}

var manifestKeys = []string{"name", "depends_on", "prefix", "visibility"}

func readManifest(fsys fs.FS, m *project.Module) error {
	p := path.Join(m.Dir, ManifestFile)
	data, err := fs.ReadFile(fsys, p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	m.Manifest = p

	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	var keys map[string]yaml.Node
	if err := yaml.Unmarshal(data, &keys); err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	for k := range keys {
		if !slices.Contains(manifestKeys, k) && !strings.HasPrefix(k, "x-") {
			return fmt.Errorf("%w: %s: unknown key %q", ErrInvalidManifest, p, k)
		}
	}
	var mf manifest
	if err := yaml.Unmarshal(data, &mf); err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}

	if mf.Name != "" {
		m.Name = mf.Name
	}
	m.DependsOn = mf.DependsOn
	m.Prefix = mf.Prefix
	switch mf.Visibility {
	case "":
	case project.Public, project.Private:
		m.Visibility = mf.Visibility
	default:
		return fmt.Errorf("%w: %s: visibility must be public or private, got %q", ErrInvalidManifest, p, mf.Visibility)
	}

	return nil
}

func readSchema(fsys fs.FS, m *project.Module) error {
	dir := path.Join(m.Dir, SchemaDir)
	entries, err := fs.ReadDir(fsys, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	m.HasSchema = true

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pd := &project.PhaseDir{Dir: e.Name(), Path: path.Join(dir, e.Name()), Number: -1}
		if sm := phaseDirPattern.FindStringSubmatch(e.Name()); sm != nil {
			n, err := strconv.Atoi(sm[1])
			if err == nil {
				pd.Number, pd.Phase, pd.Valid = n, sm[2], true
			}
		}
		if pd.Files, err = readSQLFiles(fsys, pd.Path); err != nil {
			return err
		}
		m.Phases = append(m.Phases, pd)
	}
	slices.SortStableFunc(m.Phases, func(a, b *project.PhaseDir) int {
		if a.Valid != b.Valid {
			if a.Valid {
				return -1
			}

			return 1
		}
		if a.Number != b.Number {
			return a.Number - b.Number
		}

		return strings.Compare(a.Dir, b.Dir)
	})

	return nil
}

func readMigrations(fsys fs.FS, m *project.Module) error {
	dir := path.Join(m.Dir, MigrationsDir)
	files, err := readSQLFiles(fsys, dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		mig := &project.Migration{File: *f}
		if sm := migrationPattern.FindStringSubmatch(f.Name()); sm != nil {
			v, err := strconv.ParseInt(sm[1], 10, 64)
			if err == nil {
				mig.Version, mig.Description, mig.Valid = v, sm[2], true
			}
		}
		m.Migrations = append(m.Migrations, mig)
	}

	m.Repeatables, err = readSQLFiles(fsys, path.Join(dir, RepeatableDir))

	return err
}

// readSQLFiles reads the *.sql files directly in dir, sorted by name; a missing dir
// yields no files.
func readSQLFiles(fsys fs.FS, dir string) ([]*project.File, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*project.File
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		p := path.Join(dir, e.Name())
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, err
		}
		out = append(out, &project.File{Path: p, Content: data})
	}

	return out, nil
}
