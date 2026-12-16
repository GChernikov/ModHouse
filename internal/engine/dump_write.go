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

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
)

// ErrDumpBusy is returned when project.DumpDir exists: another dump writes the module,
// or one was killed.
var ErrDumpBusy = errcode.New("project_invalid", project.DumpDir+" exists: another dump is writing this module, "+
	"or one was interrupted. If none is running and it has no folder old (the previous files: move them back "+
	"first), delete it")

// The files of a dump before and after it, in project.DumpDir.
const (
	stagedSchema = project.DumpDir + "/new/" + project.SchemaDir
	stagedLock   = project.DumpDir + "/new/" + project.LockFile
	oldLock      = project.DumpOld + "/" + project.LockFile
)

// Write replaces schemaDir and the adjacent schema.lock inside root, the directory of
// the module. A full dump removes the other SQL files (in no hidden folder), a partial
// one keeps them and merges the lock; other files of the directory stay. Everything is
// first written next to them (project.DumpDir), then renamed into place, schema.lock
// last: on an error the previous files are back, and a process killed between the
// renames leaves them in project.DumpOld, which every command refuses until they are
// restored (loader.ErrInterruptedDump). DumpDir belongs to the writer that created it:
// another one is refused and deletes nothing.
func (d *Dump) Write(root *os.Root, schemaDir string) error {
	if err := checkDumpPaths(root, schemaDir, d.Files); err != nil {
		return err
	}
	if err := root.Mkdir(project.DumpDir, 0o755); errors.Is(err, fs.ErrExist) {
		return ErrDumpBusy
	} else if err != nil {
		return err
	}
	if err := d.stage(root, schemaDir); err != nil {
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

// stage writes the schema directory as the dump leaves it, and its lock, into
// project.DumpDir: the files of schemaDir a full dump does not replace, then those of d.
func (d *Dump) stage(root *os.Root, schemaDir string) error {
	lock := d.Lock
	if d.Partial {
		merged, err := mergeLock(root, d.Lock)
		if err != nil {
			return err
		}
		lock = merged
	}
	if err := root.MkdirAll(stagedSchema, 0o755); err != nil {
		return err
	}
	dst, err := root.OpenRoot(stagedSchema)
	if err != nil {
		return err
	}
	defer dst.Close()
	stale := func(p string) bool { return !d.Partial && isSchemaFile(p) }
	if err := keepFiles(root, dst, schemaDir, stale); err != nil {
		return err
	}
	for _, f := range d.Files {
		if err := dst.MkdirAll(path.Dir(f.Path), 0o755); err != nil {
			return err
		}
		if err := dst.WriteFile(f.Path, f.Content, 0o644); err != nil {
			return err
		}
	}

	return root.WriteFile(stagedLock, lock.Marshal(), 0o644)
}

// isSchemaFile reports whether a full dump replaces the file at p of the schema directory:
// a .sql in no hidden folder.
func isSchemaFile(p string) bool {
	folders := p[:strings.LastIndex(p, "/")+1]

	return path.Ext(p) == ".sql" && !strings.Contains("/"+folders, "/.")
}

// keepFiles copies the files of dir that are not stale into dst.
func keepFiles(root, dst *os.Root, dir string, stale func(string) bool) error {
	src, err := root.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer src.Close()

	return fs.WalkDir(src.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || stale(p) {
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
		{schemaDir, project.DumpOld + "/" + project.SchemaDir},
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
