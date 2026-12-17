package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/project"
)

// Write replaces schemaDir and the adjacent schema.lock inside root, the directory of
// the module. A full dump removes the other SQL files (in no hidden folder), a partial
// one keeps them and merges the lock; other files of the directory stay. Everything a
// dump refuses is refused before the first file is written; the files are in Git.
func (d *Dump) Write(root *os.Root, schemaDir string) error {
	if err := checkDumpPaths(root, schemaDir, d.Files); err != nil {
		return err
	}
	lock := d.Lock
	if d.Partial {
		merged, err := mergeLock(root, d.Lock)
		if err != nil {
			return err
		}
		lock = merged
	}
	if err := d.checkInitialDataPaths(root, schemaDir); err != nil {
		return err
	}
	if err := root.MkdirAll(schemaDir, 0o755); err != nil {
		return err
	}
	schema, err := root.OpenRoot(schemaDir)
	if err != nil {
		return err
	}
	defer schema.Close()
	if !d.Partial {
		if err := clearSchemaDir(schema); err != nil {
			return err
		}
	}
	for _, f := range d.Files {
		if err := schema.MkdirAll(path.Dir(f.Path), 0o755); err != nil {
			return err
		}
		if err := schema.WriteFile(f.Path, f.Content, 0o644); err != nil {
			return err
		}
	}

	if err := d.writeInitialData(root); err != nil {
		return err
	}
	return root.WriteFile(project.LockFile, lock.Marshal(), 0o644)
}

// clearSchemaDir removes the SQL files in no hidden folder, and the folders it leaves
// empty.
func clearSchemaDir(root *os.Root) error {
	var dirs []string
	err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && p != "." && strings.HasPrefix(d.Name(), "."):
			return fs.SkipDir
		case d.IsDir():
			dirs = append(dirs, p)
		case path.Ext(p) == ".sql":
			return root.Remove(p)
		}

		return nil
	})
	if err != nil {
		return err
	}
	for _, d := range slices.Backward(dirs) {
		if entries, err := fs.ReadDir(root.FS(), d); d != "." && err == nil && len(entries) == 0 {
			if err := root.Remove(d); err != nil {
				return err
			}
		}
	}

	return nil
}

// checkDumpPaths refuses paths outside the schema directory and output that is a
// symbolic link.
func checkDumpPaths(root *os.Root, schemaDir string, files []DumpFile) error {
	for _, name := range []string{schemaDir, project.LockFile} {
		info, err := root.Lstat(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("%w: dump output %s is a symbolic link", fs.ErrInvalid, name)
		}
	}
	for _, file := range files {
		if file.Path == "." || !fs.ValidPath(file.Path) {
			return fmt.Errorf("%w: invalid dump file path %q", fs.ErrInvalid, file.Path)
		}
	}

	return nil
}

// mergeLock merges the lock of a partial dump into the schema.lock of root, which must
// have the same migrations (dumpBoundary checks those of the module; another directory,
// --out, has its own).
func mergeLock(root *os.Root, l *SchemaLock) (*SchemaLock, error) {
	data, err := root.ReadFile(project.LockFile)
	if errors.Is(err, fs.ErrNotExist) && l.Migration == 0 {
		return l, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, refuseDump("a partial dump (--objects) at migration %d has no schema.lock to merge into: dump the "+
			"whole module", l.Migration)
	}
	if err != nil {
		return nil, err
	}
	old, err := project.ParseLock(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", project.LockFile, err)
	}
	if old.Migration != l.Migration {
		return nil, refuseDump("the database is at migration %d, the schema.lock a partial dump (--objects) merges "+
			"into at %d: dump the whole module", l.Migration, old.Migration)
	}
	maps.Copy(old.Objects, l.Objects)
	old.ServerVersion = l.ServerVersion

	return old, nil
}

// writeInitialData replaces the generated SQL of a live full dump, including stale
// artifacts of tables removed from the allowlist. No data directory is needed otherwise.
func (d *Dump) writeInitialData(root *os.Root) error {
	if !d.live || d.Partial {
		return nil
	}
	files := d.InitialData
	if len(files) > 0 {
		if err := root.MkdirAll(project.InitialDataDir, 0o755); err != nil {
			return err
		}
	}
	data, err := root.OpenRoot(project.InitialDataDir)
	if errors.Is(err, fs.ErrNotExist) && len(files) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	defer data.Close()
	if err := clearSchemaDir(data); err != nil {
		return err
	}
	for _, f := range files {
		if err := data.WriteFile(f.Path, f.Content, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (d *Dump) checkInitialDataPaths(root *os.Root, schemaDir string) error {
	if !d.live {
		return nil
	}
	if schemaDir == project.InitialDataDir {
		return refuseDump("schema output must not be initial_data/")
	}
	if err := checkDumpPaths(root, project.InitialDataDir, d.InitialData); err != nil {
		return err
	}
	info, err := root.Lstat(project.InitialDataDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !info.IsDir():
		return refuseDump("initial_data output is not a directory")
	}
	// If the allowlist was removed, a partial live dump still must not leave
	// the old baseline looking current.
	if d.Partial {
		entries, err := fs.ReadDir(root.FS(), project.InitialDataDir)
		if err != nil {
			return err
		}
		if len(entries) > 0 {
			return refuseDump("initial_data exists; use a full dump to update or remove it")
		}
	}
	return nil
}
