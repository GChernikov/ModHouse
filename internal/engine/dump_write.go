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

	"github.com/gchernikov/modhouse/internal/project"
)

// Write writes schemaDir and the adjacent schema.lock inside root. A full dump
// removes old SQL files. A partial dump keeps them and merges the lock.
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
	if err := writeSchemaFiles(schema, d.Files); err != nil {
		return err
	}

	return root.WriteFile(project.LockFile, lock.Marshal(), 0o644)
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

func mergeLock(root *os.Root, l *SchemaLock) (*SchemaLock, error) {
	data, err := root.ReadFile(project.LockFile)
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	old, err := project.ParseLock(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", project.LockFile, err)
	}
	maps.Copy(old.Objects, l.Objects)
	old.ServerVersion = l.ServerVersion

	return old, nil
}
