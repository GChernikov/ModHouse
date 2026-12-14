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
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

var migrationPattern = regexp.MustCompile(`^(\d{1,14})_(.*)\.sql$`)

var (
	// ErrNoModules is returned when the project contains no modules.
	ErrNoModules = errcode.New("project_invalid", "no modules found")
	// ErrInterruptedDump is returned for a module whose files a dump was replacing when
	// it was killed.
	ErrInterruptedDump = errcode.New("project_invalid", "a schema dump was interrupted")
	// errInvalidManifest is returned for a module.yaml with unknown keys or values.
	errInvalidManifest = errcode.New("project_invalid", "invalid module.yaml")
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

	if err := interruptedDump(fsys, "."); err != nil {
		return nil, err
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
		if err := interruptedDump(fsys, e.Name()); err != nil {
			return nil, err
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

// interruptedDump refuses a directory where a dump was killed between its renames: its
// schema/ or schema.lock may be missing, and the previous ones are in project.DumpOld.
func interruptedDump(fsys fs.FS, dir string) error {
	old := path.Join(dir, project.DumpOld)
	if _, err := fs.Stat(fsys, old); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	return fmt.Errorf("%w: %s holds the previous %s/, %s and %s/ it replaced: move them back, or check the "+
		"new ones, then delete %s", ErrInterruptedDump, old, project.SchemaDir, project.LockFile,
		project.InitialDataDir, path.Join(dir, project.DumpDir))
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
	m := &project.Module{Name: defaultName, Dir: dir}
	if err := readManifest(fsys, m); err != nil {
		return nil, err
	}
	if err := readSchema(fsys, m); err != nil {
		return nil, err
	}
	if err := readMigrations(fsys, m); err != nil {
		return nil, err
	}
	if err := readTests(fsys, m); err != nil {
		return nil, err
	}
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

	return m, readData(fsys, m)
}

type manifest struct {
	Name      string                 `yaml:"name"`
	DependsOn []string               `yaml:"depends_on"`
	Prefix    string                 `yaml:"prefix"`
	Exposes   *[]string              `yaml:"exposes"`
	Objects   map[string]objectEntry `yaml:"objects"`
}

// objectEntry is an entry of objects in module.yaml; unknown keys are refused.
type objectEntry struct {
	Allow    map[string]string `yaml:"allow"`
	Replicas string            `yaml:"replicas"`
	Opaque   bool              `yaml:"opaque"`

	InitialData bool `yaml:"initial_data"`
}

var manifestKeys = []string{"name", "depends_on", "prefix", "exposes", "objects"}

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
	if err := checkObjectKeys(p, keys["objects"]); err != nil {
		return err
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
	for _, k := range slices.Sorted(maps.Keys(mf.Objects)) {
		o := mf.Objects[k]
		if _, err := path.Match(k, ""); err != nil {
			return fmt.Errorf("%w: %s: objects: pattern %q: %w", errInvalidManifest, p, k, err)
		}
		if o.InitialData && strings.ContainsAny(k, `*?[\`) {
			return fmt.Errorf("%w: %s: objects: initial_data needs the exact name of a table, got the pattern %q",
				errInvalidManifest, p, k)
		}
		m.Objects = append(m.Objects, project.ObjectEntry{
			Pattern: k, Allow: o.Allow, Replicas: project.Replicas(o.Replicas), Opaque: o.Opaque,
			InitialData: o.InitialData,
		})
	}
	if mf.Exposes != nil {
		m.Exposes, m.HasExposes = *mf.Exposes, true
	}

	return nil
}

var objectKeys = []string{"allow", "replicas", "opaque", "initial_data"}

// checkObjectKeys refuses an entry of objects (of module.yaml at p) that is no mapping,
// and a key of one that is not one of objectKeys.
func checkObjectKeys(p string, objects yaml.Node) error {
	var entries map[string]map[string]yaml.Node
	if err := objects.Decode(&entries); err != nil {
		return fmt.Errorf("%w: %s: objects: %w", errInvalidManifest, p, err)
	}
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		for _, k := range slices.Sorted(maps.Keys(entries[name])) {
			if !slices.Contains(objectKeys, k) {
				return fmt.Errorf("%w: %s: objects: %s: unknown key %q (known: %s)", errInvalidManifest, p,
					name, k, strings.Join(objectKeys, ", "))
			}
		}
	}

	return nil
}

// readTests lists the files under tests/ (hidden files and folders skipped), the objects
// of the contracts (tests/contracts/<object>.csv) and the folders of the consumers
// (tests/contracts/<consumer>/, a symlink followed inside the project;
// docs/spec/TESTS_FORMAT.md).
func readTests(fsys fs.FS, m *project.Module) error {
	dir := path.Join(m.Dir, project.TestsDir)
	contracts := path.Join(dir, project.ContractsDir)
	var walk fs.WalkDirFunc
	walk = func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p != dir && strings.HasPrefix(d.Name(), "."):
			if d.IsDir() {
				return fs.SkipDir
			}

			return nil
		case path.Dir(p) == contracts && (d.IsDir() || d.Type()&fs.ModeSymlink != 0):
			return consumer(fsys, m, p, d, walk)
		case d.IsDir():
			return nil
		}
		m.Tests = append(m.Tests, p)
		if path.Dir(p) == contracts && path.Ext(p) == ".csv" {
			m.Contracts = append(m.Contracts, strings.TrimSuffix(path.Base(p), ".csv"))
		}

		return nil
	}
	err := fs.WalkDir(fsys, dir, walk)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	return err
}

// consumer records the folder p of tests/contracts/ as a consumer and walks it; a
// symlink is followed when its target is a folder (the fs.FS of the CLI does not follow
// one out of the repository: os.Root), a symlink to a file is a file of the tests (rule
// test_layout says where it belongs).
func consumer(fsys fs.FS, m *project.Module, p string, d fs.DirEntry, walk fs.WalkDirFunc) error {
	c := project.Consumer{Name: d.Name(), Dir: p}
	if d.IsDir() {
		m.Consumers = append(m.Consumers, c)

		return nil // WalkDir enters it
	}
	target, err := fs.ReadLink(fsys, p)
	if err != nil {
		return err
	}
	info, err := fs.Stat(fsys, p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		c.Problem = "a symlink to " + target + ", which does not exist (a git submodule not checked out?)"
	case err != nil:
		if pe := (*fs.PathError)(nil); errors.As(err, &pe) {
			err = pe.Err // the reason, without the call and the path
		}
		c.Problem = "a symlink to " + target + " that cannot be followed (" + err.Error() + "): the folder of a " +
			"consumer is brought into the repository (a git submodule, a copy) and linked by a relative path"
	case !info.IsDir():
		m.Tests = append(m.Tests, p)

		return nil
	}
	m.Consumers = append(m.Consumers, c)
	if c.Problem != "" {
		return nil
	}

	return fs.WalkDir(fsys, p, func(q string, e fs.DirEntry, err error) error {
		if q == p {
			return err // the link itself: its entries follow
		}

		return walk(q, e, err)
	})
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

// readData reads the files of data/ with the rows of objects; other files there are the
// author's. A module with initial data has no migrations of its own: modhouse would
// record them in its journal and leave the rows out.
func readData(fsys fs.FS, m *project.Module) error {
	if !m.HasInitialData() {
		return nil
	}
	if len(m.Migrations) > 0 {
		return fmt.Errorf("%w: %s: objects: initial_data is for a module whose migrations another tool runs, and "+
			"this one has %s/", errInvalidManifest, m.Manifest, project.MigrationsDir)
	}
	m.Data = make(map[string]*project.DataFile)
	dir := path.Join(m.Dir, project.InitialDataDir)
	entries, err := fs.ReadDir(fsys, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		object, ok := strings.CutSuffix(e.Name(), project.DataExt)
		if !ok || e.IsDir() {
			continue
		}
		f := &project.DataFile{File: project.File{Path: path.Join(dir, e.Name())}}
		info, err := fs.Stat(fsys, f.Path)
		if err != nil {
			return err
		}
		f.Size = info.Size()
		if f.Size <= project.MaxDataBytes {
			if f.Content, err = fs.ReadFile(fsys, f.Path); err != nil {
				return err
			}
		}
		m.Data[object] = f
	}

	return nil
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
