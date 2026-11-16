package project

import (
	"cmp"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// VersionLayout is the time layout of a migration version (a UTC timestamp).
const VersionLayout = "20060102150405"

var (
	ErrInvalidDescription = errors.New("invalid migration description")
	ErrVersionTaken       = errors.New("the version is taken")
	ErrNotMigration       = errors.New("not a migration of the project")
)

// NewMigration returns the file of a new migration of m: the version of now (UTC), the
// path in the fs.FS of the project and a header.
func (p *Project) NewMigration(m *Module, description string, now time.Time) (*File, error) {
	if description == "" || strings.ContainsAny(description, `/\`) ||
		strings.ContainsFunc(description, func(r rune) bool { return r <= ' ' }) {
		return nil, fmt.Errorf("%w %q: no path separators or whitespace", ErrInvalidDescription, description)
	}
	version := now.UTC().Format(VersionLayout)
	for _, other := range p.Modules {
		for _, mig := range other.Migrations {
			if strconv.FormatInt(mig.Version, 10) == version {
				return nil, fmt.Errorf("%w: %s in module %s; try again in a second", ErrVersionTaken, version,
					other.Name)
			}
		}
	}
	header := fmt.Sprintf("-- %s: %s\n-- Statements must be idempotent (IF [NOT] EXISTS). "+
		"Add a goose Down section to allow rollback.\n\n", m.Name, description)

	return &File{Path: path.Join(m.Dir, MigrationsDir, version+"_"+description+".sql"), Content: []byte(header)}, nil
}

// Rename is a migration file to rename, by paths in the fs.FS of the project.
type Rename struct{ From, To string }

// Rebase gives the migrations at paths (in the fs.FS) consecutive versions from
// max(now, newest other migration + 1s), in their current order.
func (p *Project) Rebase(paths []string, now time.Time) ([]Rename, error) {
	byPath := make(map[string]*Migration)
	for _, m := range p.Modules {
		for _, mig := range m.Migrations {
			byPath[mig.Path] = mig
		}
	}
	var selected []*Migration
	seen := make(map[*Migration]bool)
	for _, f := range paths {
		mig, ok := byPath[f]
		if !ok || !mig.Valid {
			return nil, fmt.Errorf("%w: %s", ErrNotMigration, f)
		}
		if !seen[mig] {
			selected = append(selected, mig)
			seen[mig] = true
		}
	}
	slices.SortFunc(selected, func(x, y *Migration) int {
		return cmp.Or(cmp.Compare(x.Version, y.Version), cmp.Compare(x.Path, y.Path))
	})

	next := now.UTC().Truncate(time.Second)
	var newest int64
	for _, mig := range byPath {
		if mig.Valid && !seen[mig] {
			newest = max(newest, mig.Version)
		}
	}
	// A version shorter than a timestamp (a ported migration) is older than any.
	if newest >= 1e13 {
		t, err := time.Parse(VersionLayout, strconv.FormatInt(newest, 10))
		if err != nil {
			return nil, err
		}
		if !next.After(t) {
			next = t.Add(time.Second)
		}
	}
	out := make([]Rename, len(selected))
	for i, mig := range selected {
		name := next.Format(VersionLayout) + "_" + mig.Description + ".sql"
		out[i] = Rename{From: mig.Path, To: path.Join(path.Dir(mig.Path), name)}
		next = next.Add(time.Second)
	}

	return out, nil
}
