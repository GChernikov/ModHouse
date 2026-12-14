package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
)

// Write replaces schemaDir, the adjacent schema.lock and the rows of the tables with
// initial data inside root. A full dump removes old SQL files and the rows the old lock
// has, a partial one keeps them and merges the lock; other files of the directories stay.
// Everything is first written next to them (project.DumpDir), then renamed into place,
// schema.lock last: on an error the previous files are back, and a process killed between
// the renames leaves them in DumpDir, which every command refuses until they are restored
// (loader.ErrInterruptedDump). DumpDir belongs to the writer that created it: another one
// is refused and deletes nothing. Several renames are no transaction: do not read the
// module while a dump writes it.
func (d *Dump) Write(root *os.Root, schemaDir string) error {
	if err := checkDumpPaths(root, schemaDir, d.Files); err != nil {
		return err
	}
	if err := root.Mkdir(project.DumpDir, 0o755); errors.Is(err, fs.ErrExist) {
		return errDumpBusy
	} else if err != nil {
		return err
	}
	lock := d.Lock
	if d.Partial {
		merged, err := mergeLock(root, d.Lock)
		if err != nil {
			return errors.Join(err, root.RemoveAll(project.DumpDir))
		}
		lock = merged
	}
	dirs, err := d.stage(root, schemaDir, lock.Marshal())
	if err != nil {
		return errors.Join(err, root.RemoveAll(project.DumpDir))
	}
	if err := swapDump(root, dirs, root.Rename); err != nil {
		return err
	}
	// Done: what a killed removal leaves must not look like the previous files.
	if err := root.Rename(project.DumpOld, project.DumpDir+"/done"); err != nil {
		return err
	}

	return root.RemoveAll(project.DumpDir)
}

// errDumpBusy is returned when project.DumpDir exists: another dump writes the module, or
// one was killed.
var errDumpBusy = errcode.New("project_invalid", project.DumpDir+" exists: another dump is writing this module, or "+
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

// stageData stages the rows the dump gives: the files of the author next to them stay,
// the rows of the old lock go. An empty directory is none.
func (d *Dump) stageData(root *os.Root, old []string) error {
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
		for _, f := range d.InitialData {
			if err := staged.WriteFile(f.Object+project.DataExt, f.Content, 0o644); err != nil {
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

// stage writes the directories and the lock the dump gives into project.DumpDir and
// returns the directories to replace: that of the schema and, when the module has or had
// initial data, that of the rows.
func (d *Dump) stage(root *os.Root, schemaDir string, lock []byte) ([]string, error) {
	err := stageDir(root, schemaDir, stagedSchema, func(staged *os.Root) error {
		if !d.Partial {
			if err := clearSchemaDir(staged); err != nil {
				return err
			}
		}

		return writeSchemaFiles(staged, d.Files)
	})
	if err != nil {
		return nil, err
	}
	dirs := []string{schemaDir}
	old, err := lockedRows(root)
	if err != nil {
		return nil, err
	}
	if len(old)+len(d.InitialData) > 0 {
		dirs = append(dirs, project.InitialDataDir)
		if err := d.stageData(root, old); err != nil {
			return nil, err
		}
	}

	return dirs, root.WriteFile(stagedLock, lock, 0o644)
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

// swapDump renames the previous files away and the staged ones into place; on an error
// it renames back what it did, newest first. The lock goes first and comes last: between
// the renames a module has none, which no command takes for a whole one. dirs are the
// directory of the schema and, when the dump touches it, that of the rows.
func swapDump(root *os.Root, dirs []string, rename func(from, to string) error) error {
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

func checkDumpPaths(root *os.Root, schemaDir string, files []DumpFile) error {
	for _, name := range []string{schemaDir, project.LockFile} {
		if err := notLink(root, name); err != nil {
			return err
		}
	}
	for _, file := range files {
		if file.Path == "." || !fs.ValidPath(file.Path) {
			return fmt.Errorf("%w: invalid dump file path %q", fs.ErrInvalid, file.Path)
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

func writeSchemaFiles(schema *os.Root, files []DumpFile) error {
	for _, f := range files {
		p := filepath.FromSlash(f.Path)
		if err := schema.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := schema.WriteFile(p, f.Content, 0o644); err != nil {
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

// errPartialDump is returned when the output directory of a partial dump (--out) has a lock
// of other migrations than the module.
var errPartialDump = errcode.New(codeDumpRefused, "partial dump refused")

func mergeLock(root *os.Root, l *SchemaLock) (*SchemaLock, error) {
	data, err := root.ReadFile(project.LockFile)
	switch {
	case errors.Is(err, fs.ErrNotExist) && l.Migration == 0:
		return l, nil
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("%w: a part of migration %d has no %s to merge into: dump the whole module",
			errPartialDump, l.Migration, project.LockFile)
	case err != nil:
		return nil, err
	}
	old, err := project.ParseLock(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", project.LockFile, err)
	}
	if old.Migration != l.Migration {
		return nil, fmt.Errorf("%w: migration %d cannot be merged into %s at %d: dump the whole module",
			errPartialDump, l.Migration, project.LockFile, old.Migration)
	}
	if old.HasData() {
		return nil, fmt.Errorf("%w: %s has initial data, which belongs to the whole schema: dump the whole module",
			errPartialDump, project.LockFile)
	}
	maps.Copy(old.Objects, l.Objects)
	old.ServerVersion = l.ServerVersion

	return old, nil
}
