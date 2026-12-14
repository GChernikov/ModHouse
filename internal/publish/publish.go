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
	"path/filepath"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
)

// Files are the generated files of a module.
type Files struct {
	Schema map[string][]byte // by path inside the schema directory
	Data   map[string][]byte // the rows of the tables with initial data, by object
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
	dirs, err := f.stage(root, schemaDir)
	if err != nil {
		return errors.Join(err, root.RemoveAll(project.DumpDir))
	}
	if err := swap(root, dirs, root.Rename); err != nil {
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

// lockedRows are the objects whose rows the existing lock has: a dump replaces their
// files. A lock that cannot be read has none this dump knows of.
func lockedRows(root *os.Root) ([]string, error) {
	data, err := root.ReadFile(project.LockFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	lock, err := project.ParseLock(data)
	if err != nil {
		return nil, nil //nolint:nilerr // the dump regenerates it
	}
	var out []string
	for name, o := range lock.Objects {
		if o.InitialData != nil {
			out = append(out, name)
		}
	}

	return out, nil
}

// stageData stages the rows f gives: the files of the author next to them stay,
// the rows of the old lock go. An empty directory is none.
func (f *Files) stageData(root *os.Root, old []string) error {
	if err := notLink(root, project.InitialDataDir); err != nil {
		return err
	}
	empty := false
	err := stageDir(root, project.InitialDataDir, stagedData, func(staged *os.Root) error {
		for _, object := range old {
			if err := staged.Remove(object + project.DataExt); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		for object, rows := range f.Data {
			if err := staged.WriteFile(object+project.DataExt, rows, 0o644); err != nil {
				return err
			}
		}
		left, err := fs.ReadDir(staged.FS(), ".")
		empty = len(left) == 0

		return err
	})
	if err != nil || !empty {
		return err
	}

	return root.Remove(stagedData)
}

// stage writes the directories and the lock f gives into project.DumpDir and
// returns the directories to replace: that of the schema and, when the module has or had
// initial data, that of the rows.
func (f *Files) stage(root *os.Root, schemaDir string) ([]string, error) {
	lock := f.Lock
	if f.Merge != nil {
		merged, err := f.Merge(root)
		if err != nil {
			return nil, err
		}
		lock = merged
	}
	err := stageDir(root, schemaDir, stagedSchema, func(staged *os.Root) error {
		if f.Merge == nil {
			if err := clearSchemaDir(staged); err != nil {
				return err
			}
		}

		return writeSchemaFiles(staged, f.Schema)
	})
	if err != nil {
		return nil, err
	}
	dirs := []string{schemaDir}
	old, err := lockedRows(root)
	if err != nil {
		return nil, err
	}
	if len(old)+len(f.Data) > 0 {
		dirs = append(dirs, project.InitialDataDir)
		if err := f.stageData(root, old); err != nil {
			return nil, err
		}
	}

	return dirs, root.WriteFile(stagedLock, lock.Marshal(), 0o644)
}

// stageDir copies the directory dir of the module to staged and changes the copy.
func stageDir(root *os.Root, dir, staged string, change func(*os.Root) error) error {
	if err := root.MkdirAll(staged, 0o755); err != nil {
		return err
	}
	dst, err := root.OpenRoot(staged)
	if err != nil {
		return err
	}
	defer dst.Close()
	if err := copyDir(root, dir, dst); err != nil {
		return err
	}

	return change(dst)
}

// copyDir copies a directory, when there is one, into dst.
func copyDir(root *os.Root, dir string, dst *os.Root) error {
	src, err := root.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer src.Close()

	return fs.WalkDir(src.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case e.IsDir():
			return dst.MkdirAll(p, 0o755)
		case e.Type()&fs.ModeSymlink != 0:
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
// the renames a module has none, which no command takes for a whole one. dirs are the
// directory of the schema and, when the dump touches it, that of the rows.
func swap(root *os.Root, dirs []string, rename func(from, to string) error) error {
	if err := root.Mkdir(project.DumpOld, 0o755); err != nil {
		return err
	}
	steps := [][2]string{{project.LockFile, oldLock}}
	staged := []string{stagedSchema, stagedData}
	for i, dir := range dirs {
		steps = append(steps, [2]string{dir, project.DumpOld + "/" + path.Base(staged[i])})
	}
	for i, dir := range dirs {
		steps = append(steps, [2]string{staged[i], dir})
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

func writeSchemaFiles(schema *os.Root, files map[string][]byte) error {
	for name, content := range files {
		p := filepath.FromSlash(name)
		if err := schema.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := schema.WriteFile(p, content, 0o644); err != nil {
			return err
		}
	}

	return nil
}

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
		case filepath.Ext(p) == ".sql":
			return root.Remove(p)
		}

		return nil
	})
	if err != nil {
		return err
	}
	for _, d := range slices.Backward(dirs) {
		if d == "." {
			continue
		}
		if entries, err := fs.ReadDir(root.FS(), d); err == nil && len(entries) == 0 {
			if err := root.Remove(d); err != nil {
				return err
			}
		}
	}

	return nil
}
