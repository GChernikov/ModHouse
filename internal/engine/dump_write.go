package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"

	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/publish"
)

// Write puts the files of the dump into schemaDir of the module root and next to it
// (publish.Write). A partial dump keeps the other files and merges the lock.
func (d *Dump) Write(root *os.Root, schemaDir string) error {
	files := &publish.Files{Schema: make(map[string][]byte), Data: make(map[string][]byte), Lock: d.Lock}
	for _, f := range d.Files {
		files.Schema[f.Path] = f.Content
	}
	for _, f := range d.InitialData {
		files.Data[f.Object+project.DataExt] = f.Content
	}
	if d.Partial {
		files.Merge = func(module *os.Root) (*project.Lock, error) { return mergeLock(module, d.Lock) }
	}

	return publish.Write(root, schemaDir, files)
}

// mergeLock puts the objects of a partial dump into the lock next to the output directory
// (--out may have one of other migrations than the module).
func mergeLock(root *os.Root, l *SchemaLock) (*SchemaLock, error) {
	data, err := root.ReadFile(project.LockFile)
	switch {
	case errors.Is(err, fs.ErrNotExist) && l.Migration == 0:
		return l, nil
	case errors.Is(err, fs.ErrNotExist):
		return nil, refuseDump("a part of migration %d has no %s to merge into: dump the whole module", l.Migration,
			project.LockFile)
	case err != nil:
		return nil, err
	}
	old, err := project.ParseLock(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", project.LockFile, err)
	}
	if old.Migration != l.Migration {
		return nil, refuseDump("a part of migration %d cannot be merged into %s at %d: dump the whole module",
			l.Migration, project.LockFile, old.Migration)
	}
	if old.HasData() {
		return nil, refuseDump("%s has initial data, which belongs to the whole schema: dump the whole module",
			project.LockFile)
	}
	maps.Copy(old.Objects, l.Objects)
	old.ServerVersion = l.ServerVersion

	return old, nil
}
