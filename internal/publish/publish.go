// Package publish puts the generated files of a module in place (docs/spec/CLI.md,
// "schema dump"): the schema files, the rows of the tables with initial data and
// schema.lock, all of them or, after an error, none.
package publish

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
)

// Files are the generated files of a module.
type Files struct {
	Schema map[string][]byte // by path inside the schema directory
	Data   map[string][]byte // the rows of the tables with initial data, by path inside data/
	Lock   *project.Lock
	// Merge is set for a part of the schema: the other files stay, and it gives the lock
	// to write instead of Lock. It is called when no other writer can change the module.
	Merge func(module *os.Root) (*project.Lock, error)
}

// Write replaces schemaDir, the adjacent schema.lock and the rows of the tables with
// initial data inside root, the directory of the module. It removes the other SQL files
// and the rows the old lock has, unless f is a part; other files of the directories stay.
// Everything is first written next to them (project.DumpDir), then renamed into place,
// schema.lock last: on an error the previous files are back, and a process killed between
// the renames leaves them in DumpDir, which every command refuses until they are restored
// (loader.ErrInterruptedDump). DumpDir belongs to the writer that created it: another one
// is refused and deletes nothing. Several renames are no transaction: do not read the
// module while it is written.
func Write(root *os.Root, schemaDir string, f *Files) error {
	if err := f.check(root, schemaDir); err != nil {
		return err
	}
	if err := root.Mkdir(project.DumpDir, 0o755); errors.Is(err, fs.ErrExist) {
		return ErrBusy
	} else if err != nil {
		return err
	}
	folders, err := f.stage(root, schemaDir)
	if err != nil {
		return errors.Join(err, root.RemoveAll(project.DumpDir))
	}
	if err := swap(root, folders, root.Rename); err != nil {
		return err
	}
	// Done: what a killed removal leaves must not look like the previous files.
	if err := root.Rename(project.DumpOld, project.DumpDir+"/done"); err != nil {
		return err
	}

	return root.RemoveAll(project.DumpDir)
}

// ErrBusy is returned when project.DumpDir exists: another dump writes the module, or
// one was killed.
var ErrBusy = errcode.New("project_invalid", project.DumpDir+" exists: another dump is writing this module, or "+
	"one was interrupted. If none is running and it has no folder old (the previous files: move them back first), "+
	"delete it")

// The files of a dump before and after it, in project.DumpDir.
const (
	stagedSchema = project.DumpDir + "/new/" + project.SchemaDir
	stagedData   = project.DumpDir + "/new/" + project.InitialDataDir
	stagedLock   = project.DumpDir + "/new/" + project.LockFile
	oldLock      = project.DumpOld + "/" + project.LockFile
)

// folder is a directory of the module as a dump leaves it: its files, and those of the
// author next to them.
type folder struct {
	dir, staged string
	files       map[string][]byte      // by path inside the directory
	stale       func(path string) bool // a file of an earlier dump
}

// stage writes the directories and the lock f gives into project.DumpDir and returns
// them: that of the schema and, when the module has or had initial data, that of the rows.
func (f *Files) stage(root *os.Root, schemaDir string) ([]folder, error) {
	lock := f.Lock
	if f.Merge != nil {
		merged, err := f.Merge(root)
		if err != nil {
			return nil, err
		}
		lock = merged
	}
	folders := []folder{{
		schemaDir, stagedSchema, f.Schema, func(p string) bool { return f.Merge == nil && isSchemaFile(p) },
	}}
	old, err := lockedRows(root)
	if err != nil {
		return nil, err
	}
	if len(old)+len(f.Data) > 0 {
		if err := notLink(root, project.InitialDataDir); err != nil {
			return nil, err
		}
		folders = append(folders, folder{
			project.InitialDataDir, stagedData, f.Data, func(p string) bool { return old[p] },
		})
	}
	for _, t := range folders {
		if err := t.stage(root); err != nil {
			return nil, err
		}
	}

	return folders, root.WriteFile(stagedLock, lock.Marshal(), 0o644)
}

// lockedRows are the files in data/ with the rows the existing lock has. A lock that
// cannot be read has none this dump knows of.
func lockedRows(root *os.Root) (map[string]bool, error) {
	data, err := root.ReadFile(project.LockFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil //nolint:nilnil // no lock, no rows
	}
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool)
	if lock, err := project.ParseLock(data); err == nil { // else the dump regenerates it
		for name, o := range lock.Objects {
			if o.InitialData != nil {
				out[name+project.DataExt] = true
			}
		}
	}

	return out, nil
}

// isSchemaFile reports whether a full dump replaces the file at p of the schema directory:
// a .sql in no hidden folder.
func isSchemaFile(p string) bool {
	folders := p[:strings.LastIndex(p, "/")+1]

	return path.Ext(p) == ".sql" && !strings.Contains("/"+folders, "/.")
}

// stage makes t.staged: the files of t.dir but the stale ones, then those of t over them.
// Directories without a file are left out, data/ itself too.
func (t folder) stage(root *os.Root) error {
	if err := root.MkdirAll(t.staged, 0o755); err != nil {
		return err
	}
	dst, err := root.OpenRoot(t.staged)
	if err != nil {
		return err
	}
	defer dst.Close()
	if err := t.keep(root, dst); err != nil {
		return err
	}
	for name, content := range t.files {
		if err := dst.MkdirAll(path.Dir(name), 0o755); err != nil {
			return err
		}
		if err := dst.WriteFile(name, content, 0o644); err != nil {
			return err
		}
	}
	if left, err := fs.ReadDir(dst.FS(), "."); err != nil || len(left) > 0 || t.staged != stagedData {
		return err
	}

	return root.Remove(t.staged)
}

// keep copies the files of t.dir that are not stale into dst.
func (t folder) keep(root, dst *os.Root) error {
	src, err := root.OpenRoot(t.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer src.Close()

	return fs.WalkDir(src.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || t.stale(p) {
			return err
		}
		if err := dst.MkdirAll(path.Dir(p), 0o755); err != nil {
			return err
		}
		if e.Type()&fs.ModeSymlink != 0 {
			target, err := src.Readlink(p)
			if err != nil {
				return err
			}

			return dst.Symlink(target, p)
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		data, err := src.ReadFile(p)
		if err != nil {
			return err
		}

		return dst.WriteFile(p, data, info.Mode().Perm())
	})
}

// swap renames the previous files away and the staged ones into place; on an error
// it renames back what it did, newest first. The lock goes first and comes last: between
// the renames a module has none, which no command takes for a whole one.
func swap(root *os.Root, folders []folder, rename func(from, to string) error) error {
	if err := root.Mkdir(project.DumpOld, 0o755); err != nil {
		return err
	}
	steps := [][2]string{{project.LockFile, oldLock}}
	for _, t := range folders {
		steps = append(steps, [2]string{t.dir, project.DumpOld + "/" + path.Base(t.staged)})
	}
	for _, t := range folders {
		steps = append(steps, [2]string{t.staged, t.dir})
	}
	var done [][2]string
	for _, step := range append(steps, [2]string{stagedLock, project.LockFile}) {
		err := rename(step[0], step[1])
		if errors.Is(err, fs.ErrNotExist) && (strings.HasPrefix(step[1], project.DumpOld) || step[0] == stagedData) {
			continue // the first dump of the module; no rows any more
		}
		if err == nil {
			done = append(done, step)

			continue
		}
		for _, s := range slices.Backward(done) {
			if back := root.Rename(s[1], s[0]); back != nil {
				return errors.Join(err, fmt.Errorf("the previous files stay in %s: %w", project.DumpOld, back))
			}
		}

		return errors.Join(err, root.RemoveAll(project.DumpDir))
	}

	return nil
}

// check refuses paths outside the schema directory and output that is a symbolic link.
func (f *Files) check(root *os.Root, schemaDir string) error {
	for _, name := range []string{schemaDir, project.LockFile} {
		if err := notLink(root, name); err != nil {
			return err
		}
	}
	for name := range f.Schema {
		if name == "." || !fs.ValidPath(name) {
			return fmt.Errorf("%w: invalid dump file path %q", fs.ErrInvalid, name)
		}
	}

	return nil
}

// notLink refuses to write through a symbolic link.
func notLink(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case info.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("%w: dump output %s is a symbolic link", fs.ErrInvalid, name)
	}

	return nil
}
