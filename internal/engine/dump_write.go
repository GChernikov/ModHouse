package engine

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/project"
)

// Write replaces schemaDir and the adjacent schema.lock inside root, the directory of
// the module, and removes the other SQL files (in no hidden folder); other files of the
// directory stay, and so does a file that has its content already. Everything a dump
// refuses is refused before the first file is written; the files are in Git.
func (d *Dump) Write(root *os.Root, schemaDir string) error {
	if err := checkDumpPaths(root, schemaDir, d.Files); err != nil {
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
	same := func(f DumpFile) bool {
		now, err := schema.ReadFile(f.Path)

		return err == nil && bytes.Equal(now, f.Content)
	}
	keep := make(map[string]bool)
	for _, f := range d.Files {
		keep[f.Path] = same(f)
	}
	if err := clearSchemaDir(schema, keep); err != nil {
		return err
	}
	for _, f := range d.Files {
		if same(f) {
			continue // also its permissions
		}
		if err := schema.MkdirAll(path.Dir(f.Path), 0o755); err != nil {
			return err
		}
		if err := schema.WriteFile(f.Path, f.Content, 0o644); err != nil {
			return err
		}
	}

	return root.WriteFile(project.LockFile, d.Lock.Marshal(), 0o644)
}

// clearSchemaDir removes the SQL files in no hidden folder, but those to keep, and the
// folders it leaves empty.
func clearSchemaDir(root *os.Root, keep map[string]bool) error {
	var dirs []string
	err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && p != "." && strings.HasPrefix(d.Name(), "."):
			return fs.SkipDir
		case d.IsDir():
			dirs = append(dirs, p)
		case path.Ext(p) == ".sql" && !keep[p]:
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
