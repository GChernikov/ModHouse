package rules

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// migrationNames: files directly in migrations/ are named <version>_<description>.sql,
// the version up to 14 digits (YYYYMMDDHHMMSS for the migrations modhouse creates).
type migrationNames struct{}

func (migrationNames) Name() string { return "migration_names" }

func (migrationNames) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, mig := range m.Migrations {
			if !mig.Valid {
				out = append(out, Violation{
					Module: m.Name, Path: mig.Path,
					Message: fmt.Sprintf("invalid migration name %q: expected <version>_<description>.sql, "+
						"the version up to 14 digits (YYYYMMDDHHMMSS)",
						mig.Name()),
				})
			}
		}
	}

	return out
}

// uniqueVersions: migration versions are unique across all modules.
type uniqueVersions struct{}

func (uniqueVersions) Name() string { return "unique_versions" }

func (uniqueVersions) Check(c *Context) []Violation {
	type owner struct {
		module string
		mig    *project.Migration
	}
	byVersion := make(map[int64][]owner)
	for _, m := range c.Project.Modules {
		for _, mig := range m.Migrations {
			if mig.Valid {
				byVersion[mig.Version] = append(byVersion[mig.Version], owner{m.Name, mig})
			}
		}
	}
	var out []Violation
	for v, owners := range byVersion {
		if len(owners) < 2 {
			continue
		}
		for _, o := range owners {
			var others []string
			for _, x := range owners {
				if x.mig != o.mig {
					others = append(others, x.mig.Path)
				}
			}
			out = append(out, Violation{
				Module: o.module, Path: o.mig.Path,
				Message: fmt.Sprintf("migration version %d is also used by %s", v, strings.Join(others, ", ")),
			})
		}
	}

	return out
}

// migrationAliases: an alias (-- +modhouse alias <name>) is a single word, and no two
// migrations of the project share one: adopt matches each name the previous migrator
// applied with exactly one migration. A migration may have several (it squashes several
// migrations of the previous migrator).
type migrationAliases struct{}

func (migrationAliases) Name() string { return "migration_aliases" }

func (migrationAliases) Check(c *Context) []Violation {
	type owner struct{ module, path string }
	byAlias := make(map[string][]owner)
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, mig := range m.Migrations {
			bad := func(msg string) {
				out = append(out, Violation{Module: m.Name, Path: mig.Path, Message: msg})
			}
			seen := make(map[string]bool, len(mig.Aliases))
			for _, a := range mig.Aliases {
				switch {
				case len(strings.Fields(a)) != 1:
					bad(fmt.Sprintf("alias %q: expected one word, -- +modhouse alias <name>", a))
				case seen[a]:
					bad(fmt.Sprintf("alias %s is written twice", a))
				}
				seen[a] = true
			}
			for _, a := range slices.Sorted(maps.Keys(seen)) {
				byAlias[a] = append(byAlias[a], owner{m.Name, mig.Path})
			}
		}
	}
	for _, a := range slices.Sorted(maps.Keys(byAlias)) {
		owners := byAlias[a]
		if a == "" || len(owners) < 2 {
			continue
		}
		paths := make([]string, len(owners))
		for i, o := range owners {
			paths[i] = o.path
		}
		for i, o := range owners {
			others := slices.Concat(paths[:i], paths[i+1:])
			out = append(out, Violation{
				Module: o.module, Path: o.path,
				Message: fmt.Sprintf("alias %s is also used by %s", a, strings.Join(others, ", ")),
			})
		}
	}

	return out
}

// migrationOrder: migrations added since the base ref are newer than every migration
// of the same module at the base ref.
type migrationOrder struct{}

func (migrationOrder) Name() string { return "migration_order" }

func (migrationOrder) Check(c *Context) []Violation {
	if c.Base == nil {
		return nil
	}
	var out []Violation
	for _, m := range c.Project.Modules {
		base := c.Base.Module(m.Name)
		if base == nil {
			continue
		}
		var latest int64
		existing := make(map[int64]bool)
		for _, mig := range base.Migrations {
			if mig.Valid {
				existing[mig.Version] = true
				latest = max(latest, mig.Version)
			}
		}
		for _, mig := range m.Migrations {
			if !mig.Valid || existing[mig.Version] || mig.Version > latest {
				continue
			}
			out = append(out, Violation{
				Module: m.Name, Path: mig.Path,
				Message: fmt.Sprintf(
					"migration %d is older than %d, the latest migration of module %s at the base ref; "+
						"rename the file to a version above %d, e.g. the current UTC time", mig.Version, latest,
					m.Name, latest),
			})
		}
	}

	return out
}

// placeholderPlace: in a module with schema files, a placeholder of a CREATE or an ALTER
// stands where schema refresh writes it back by its place, whatever its value
// (sqlfile.Places): elsewhere refresh refuses it. The Down sections too: one contract
// for the DDL of a module. A module of migrations only is never refreshed.
type placeholderPlace struct{}

func (placeholderPlace) Name() string { return "placeholder_place" }

func (placeholderPlace) Check(c *Context) []Violation {
	isVar := func(ph envsub.Placeholder) bool { return ph.Name != c.DatabaseVar }
	var out []Violation
	for _, m := range c.Project.Modules {
		if len(m.SchemaFiles()) == 0 {
			continue
		}
		for _, f := range m.SQLFiles() {
			for _, st := range c.Statements(f) {
				for _, p := range sqlfile.Misplaced(st, isVar) {
					out = append(out, Violation{
						Module: m.Name, Path: f.Path, Line: p.Line,
						Message: fmt.Sprintf("${%s} stands where schema refresh cannot write it back: %s",
							p.Name, sqlfile.MisplacedHelp),
					})
				}
			}
		}
	}

	return out
}

// alterOfTemplatedObject: an object the new migrations change, with a placeholder in its
// history, is defined by one statement that schema refresh can write as its file: a full
// CREATE, renamed at most (docs/DESIGN.md, "Schema refresh"). The history is the schema
// of the base ref and the migrations added since, per module.
type alterOfTemplatedObject struct{}

func (alterOfTemplatedObject) Name() string { return "alter_of_templated_object" }

func (alterOfTemplatedObject) Check(c *Context) []Violation {
	if c.Base == nil {
		return nil
	}
	isVar := func(ph envsub.Placeholder) bool { return ph.Name != c.DatabaseVar }
	var out []Violation
	for _, m := range c.Project.Modules {
		base := c.Base.Module(m.Name)
		if base == nil {
			continue
		}
		scripts, before := refreshScripts(base, m)
		h := sqlfile.History(scripts).Origins
		for _, name := range slices.Sorted(maps.Keys(h)) {
			o := h[name]
			if o.Verbatim() || (o.Definition.Script < before && !slices.ContainsFunc(o.Changes,
				func(l sqlfile.Located) bool { return l.Script >= before })) {
				continue
			}
			_, l, why := o.Placed(scripts, isVar)
			if why == "" {
				continue
			}
			out = append(out, Violation{
				Module: m.Name, Path: scripts[l.Script].Path, Line: l.Line,
				Message: fmt.Sprintf("%s has a placeholder schema refresh cannot put back into its file: %s; "+
					"redefine it with a full CREATE in a migration", name, why),
			})
		}
	}

	return out
}

// refreshScripts are the scripts a schema refresh of module m from base runs: the
// schema files of base (the first before) and the migrations added since by version.
func refreshScripts(base, m *project.Module) ([]sqlfile.Script, int) {
	var scripts []sqlfile.Script
	for _, f := range base.Schema {
		scripts = append(scripts, sqlfile.Script{Module: m.Name, Path: f.Path, Raw: string(f.Content), Schema: true})
	}
	before := len(scripts)
	applied := make(map[int64]bool)
	for _, mig := range base.Migrations {
		applied[mig.Version] = true
	}
	migs := slices.Clone(m.Migrations)
	slices.SortFunc(migs, func(a, b *project.Migration) int { return cmp.Compare(a.Version, b.Version) })
	for _, mig := range migs {
		if !applied[mig.Version] {
			scripts = append(scripts, sqlfile.Script{Module: m.Name, Path: mig.Path, Raw: string(mig.Content)})
		}
	}
	return scripts, before
}

// materializeAfterAdd: an index or a projection added to a table by the migrations added
// since the base ref is also materialized by them. The server accepts
// ADD INDEX / ADD PROJECTION alone, but the new item covers only the parts written after
// it: queries over the existing data do not use it until the parts happen to merge.
// MATERIALIZE INDEX / PROJECTION is a mutation that rewrites the parts. A table whose
// object is allowed the rule in objects of module.yaml is left alone (a deliberate choice),
// and so is a table the same new migrations create: it has no parts from before.
type materializeAfterAdd struct{}

func (materializeAfterAdd) Name() string { return "materialize_after_add" }

func (r materializeAfterAdd) Check(c *Context) []Violation {
	if c.Base == nil {
		return nil
	}
	exempt := make(map[string]bool)
	for _, sf := range c.SchemaFiles() {
		if c.Effect(sf).Allows(r.Name()) {
			exempt[sf.File.Stem()] = true
		}
	}
	var out []Violation
	for _, m := range c.Project.Modules {
		base := c.Base.Module(m.Name)
		if base == nil {
			base = &project.Module{Name: m.Name}
		}
		scripts, before := refreshScripts(base, m)
		adds, materialized := addedItems(scripts[before:], exempt)
		for _, a := range adds {
			if materialized[a.alterItem] {
				continue
			}
			out = append(out, Violation{
				Module: m.Name, Path: a.path, Line: a.line,
				Message: fmt.Sprintf("ADD %s %s on %s without MATERIALIZE %s %s: the %s covers only the parts "+
					"written after it, and queries over the existing data do not use it until the parts merge; "+
					"add ALTER TABLE %s MATERIALIZE %s %s (a mutation that rewrites the parts: plan its duration "+
					"on a large table), or allow the rule for the table in objects of module.yaml",
					a.target, a.name, a.table, a.target, a.name, strings.ToLower(a.target), a.table, a.target, a.name),
			})
		}
	}

	return out
}

// alterItem is an index or a projection of a table.
type alterItem struct{ table, target, name string }

type addedItem struct {
	alterItem
	path string
	line int
}

// addedItems returns the indexes and projections the Up sections of the scripts add, and
// those they materialize, of tables not in exempt and not created by the scripts.
func addedItems(scripts []sqlfile.Script, exempt map[string]bool) ([]addedItem, map[alterItem]bool) {
	var adds []addedItem
	materialized := make(map[alterItem]bool)
	created := make(map[string]bool)
	for _, sc := range scripts {
		for _, st := range sqlfile.Statements(sc.Raw) {
			if cr, ok := sqlfile.ParseCreate(st); ok && st.Section == sqlfile.Up && cr.Kind == sqlfile.Table {
				created[cr.Name] = true
			}
		}
	}
	for _, sc := range scripts {
		for _, st := range sqlfile.Statements(sc.Raw) {
			a, ok := sqlfile.ParseAlter(st)
			if !ok || st.Section != sqlfile.Up || exempt[a.Name] || created[a.Name] {
				continue
			}
			for _, act := range a.Actions {
				it := alterItem{table: a.Name, target: act.Target, name: act.Name}
				switch {
				case act.Target == "COLUMN" || act.Name == "":
				case act.Verb == "ADD":
					adds = append(adds, addedItem{alterItem: it, path: sc.Path, line: act.Line})
				case act.Verb == "MATERIALIZE":
					materialized[it] = true
				}
			}
		}
	}

	return adds, materialized
}
