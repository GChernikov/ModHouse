// Package loader reads a project (modules, schema files, migrations) from an fs.FS
// into the model of internal/project.
//
// Loading is lenient about naming: invalid migration file names are kept with
// Valid=false so that the rules can report all of them at once. Only unreadable files,
// invalid module.yaml and an empty project are errors.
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
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

var migrationPattern = regexp.MustCompile(`^(\d{1,14})_(.*)\.sql$`)

var (
	// ErrNoModules is returned when the project contains no modules.
	ErrNoModules = errors.New("no modules found")
	// errInvalidManifest is returned for a module.yaml with unknown keys or values.
	errInvalidManifest = errors.New("invalid module.yaml")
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
	for _, name := range []string{project.ManifestFile, project.SchemaDir, project.MigrationsDir} {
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
	readContracts(fsys, m)
	lockPath := path.Join(dir, project.LockFile)
	data, err := fs.ReadFile(fsys, lockPath)
	switch {
	case err == nil:
		m.HasLock = true
		if m.Lock, err = project.ParseLock(data); err != nil {
			m.LockErr = fmt.Errorf("%s: %w", lockPath, err)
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
	Layer      string             `yaml:"layer"`
}

var manifestKeys = []string{"name", "depends_on", "prefix", "visibility", "layer"}

func readManifest(fsys fs.FS, m *project.Module) error {
	p := path.Join(m.Dir, project.ManifestFile)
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
			return fmt.Errorf("%w: %s: unknown key %q", errInvalidManifest, p, k)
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
	m.Layer = mf.Layer
	switch mf.Visibility {
	case "":
	case project.Public, project.Private:
		m.Visibility = mf.Visibility
	default:
		return fmt.Errorf("%w: %s: visibility must be public or private, got %q", errInvalidManifest, p, mf.Visibility)
	}

	return nil
}

// readContracts reads the objects of the contracts of the module (tests/contracts/*.yaml,
// docs/spec/TESTS_FORMAT.md) for rule public_tested; a contract that cannot be read is
// left to modhouse test, which reports it.
func readContracts(fsys fs.FS, m *project.Module) {
	entries, err := fs.ReadDir(fsys, path.Join(m.Dir, "tests", "contracts"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") && !strings.HasSuffix(e.Name(), ".yml") {
			continue
		}
		data, err := fs.ReadFile(fsys, path.Join(m.Dir, "tests", "contracts", e.Name()))
		if err != nil {
			continue
		}
		var c struct {
			Table string `yaml:"table"`
		}
		if yaml.Unmarshal(data, &c) == nil && c.Table != "" {
			m.Contracts = append(m.Contracts, c.Table)
		}
	}
}

// readSchema reads the .sql files of schema/ and of its subfolders at any depth
// (hidden folders skipped), sorted by path.
func readSchema(fsys fs.FS, m *project.Module) error {
	dir := path.Join(m.Dir, project.SchemaDir)
	if _, err := fs.Stat(fsys, dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	m.HasSchema = true

	return fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			if p != dir && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}

			return nil
		case !strings.HasSuffix(d.Name(), ".sql"):
			return nil
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		m.Schema = append(m.Schema, &project.File{Path: p, Content: data})

		return nil
	})
}

func readMigrations(fsys fs.FS, m *project.Module) error {
	dir := path.Join(m.Dir, project.MigrationsDir)
	files, err := readSQLFiles(fsys, dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		mig := &project.Migration{File: *f, Aliases: sqlfile.Aliases(string(f.Content))}
		if sm := migrationPattern.FindStringSubmatch(f.Name()); sm != nil {
			v, err := strconv.ParseInt(sm[1], 10, 64)
			if err == nil {
				mig.Version, mig.Description, mig.Valid = v, sm[2], true
			}
		}
		m.Migrations = append(m.Migrations, mig)
	}

	// Repeatable migrations were removed before v0.1.0: a leftover directory is a
	// project error (rule repeatable_dir), so that its files are not silently ignored.
	if fi, err := fs.Stat(fsys, path.Join(dir, project.RepeatableDir)); err == nil && fi.IsDir() {
		m.RepeatableDir = true
	}

	return nil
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
