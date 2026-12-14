package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
)

// Write replaces schemaDir and the adjacent schema.lock inside root. A full dump removes
// old SQL files, a partial one keeps them and merges the lock; other files of the
// directory stay. Everything is first written next to them (project.DumpDir), then
// renamed into place, schema.lock last: on an error the previous files are back, and a
// process killed between the renames leaves them in DumpDir, which every command
// refuses until they are restored (loader.ErrInterruptedDump). DumpDir belongs to the
// writer that created it: another one is refused and deletes nothing. Several renames are
// no transaction: do not read the module while a dump writes it.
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
	if err := d.stage(root, schemaDir, lock.Marshal()); err != nil {
		return errors.Join(err, root.RemoveAll(project.DumpDir))
	}
	if err := swapDump(root, schemaDir, root.Rename); err != nil {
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
	stagedSchema = project.DumpDir + "/new/schema"
	stagedLock   = project.DumpDir + "/new/" + project.LockFile
	oldSchema    = project.DumpOld + "/schema"
	oldLock      = project.DumpOld + "/" + project.LockFile
)

// stage writes the directory and the lock the dump gives into project.DumpDir.
func (d *Dump) stage(root *os.Root, schemaDir string, lock []byte) error {
	if err := root.MkdirAll(stagedSchema, 0o755); err != nil {
		return err
	}
	staged, err := root.OpenRoot(stagedSchema)
	if err != nil {
		return err
	}
	defer staged.Close()
	if err := copySchemaDir(root, schemaDir, staged); err != nil {
		return err
	}
	if !d.Partial {
		if err := clearSchemaDir(staged); err != nil {
			return err
		}
	}
	if err := writeSchemaFiles(staged, d.Files); err != nil {
		return err
	}

	return root.WriteFile(stagedLock, lock, 0o644)
}

// copySchemaDir copies the schema directory, when there is one, into dst.
func copySchemaDir(root *os.Root, dir string, dst *os.Root) error {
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
// the renames a module has none, which no command takes for a whole one.
func swapDump(root *os.Root, schemaDir string, rename func(from, to string) error) error {
	if err := root.Mkdir(project.DumpOld, 0o755); err != nil {
		return err
	}
	var done [][2]string
	for _, step := range [][2]string{
		{project.LockFile, oldLock},
		{schemaDir, oldSchema},
		{stagedSchema, schemaDir},
		{stagedLock, project.LockFile},
	} {
		err := rename(step[0], step[1])
		if errors.Is(err, fs.ErrNotExist) && strings.HasPrefix(step[1], project.DumpOld) {
			continue // the first dump of the module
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
	maps.Copy(old.Objects, l.Objects)
	old.ServerVersion = l.ServerVersion

	return old, nil
}
