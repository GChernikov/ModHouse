package check

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/project"
)

// ruleContract is the model check of the columns of public objects
// (docs/research/DWH_LAYERS.md, "Model checks").
const ruleContract = "public_contract"

// column is a column of system.columns.
type column struct{ name, typ string }

// columns reads the columns of every table of the current database of db, by table.
func columns(ctx context.Context, db *sql.DB) (map[string][]column, error) {
	rows, err := db.QueryContext(ctx, `SELECT table, name, type FROM system.columns
WHERE database = currentDatabase() ORDER BY table, position`)
	if err != nil {
		return nil, fmt.Errorf("read columns: %w", err)
	}
	defer rows.Close()
	out := make(map[string][]column)
	for rows.Next() {
		var table string
		var c column
		if err := rows.Scan(&table, &c.name, &c.typ); err != nil {
			return nil, fmt.Errorf("read columns: %w", err)
		}
		out[table] = append(out[table], c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read columns: %w", err)
	}

	return out, nil
}

// contract is what public_contract compares: the public objects with their module, the
// columns at the base and now, the type changes allowed and the objects a new migration
// marks as broken on purpose.
type contract struct {
	public   map[string]string
	base     map[string][]column
	allow    []string
	breaking map[string]bool
	warning  bool // the level of the rule is warning: reported, not a failure
}

// problems returns, per module, the changes of public objects that break their readers.
func (c *contract) problems(head map[string][]column) map[string][]string {
	out := make(map[string][]string)
	add := func(name, text string) {
		out[c.public[name]] = append(out[c.public[name]], fmt.Sprintf("public object %s: %s; its readers break: "+
			"keep it, or mark the migration that does it (%s%s: <reason>)", name, text, breakingMark, name))
	}
	for _, name := range slices.Sorted(maps.Keys(c.public)) {
		before, ok := c.base[name]
		if !ok || c.breaking[name] {
			continue // new since the base, or broken on purpose
		}
		after, ok := head[name]
		if !ok {
			add(name, "dropped")

			continue
		}
		now := make(map[string]string, len(after))
		for _, col := range after {
			now[col.name] = col.typ
		}
		for _, col := range before {
			typ, ok := now[col.name]
			switch {
			case !ok:
				add(name, fmt.Sprintf("column %s (%s) is dropped or renamed", col.name, col.typ))
			case !c.compatible(col.typ, typ):
				add(name, fmt.Sprintf("column %s changes type %s → %s", col.name, col.typ, typ))
			}
		}
	}

	return out
}

// compatible reports whether readers of a column of type from read one of type to: the
// same type, made Nullable or LowCardinality (or no longer LowCardinality), or a change
// listed in rules.public_contract.allow ("from -> to", path.Match patterns).
func (c *contract) compatible(from, to string) bool {
	switch to {
	case from, "Nullable(" + from + ")", "LowCardinality(" + from + ")":
		return true
	}
	if from == "LowCardinality("+to+")" {
		return true
	}
	for _, a := range c.allow {
		f, t, ok := strings.Cut(a, "->")
		if !ok {
			continue
		}
		mf, _ := path.Match(strings.TrimSpace(f), from)
		mt, _ := path.Match(strings.TrimSpace(t), to)
		if mf && mt {
			return true
		}
	}

	return false
}

// breakingMark starts the line of a migration that breaks public objects on purpose:
// -- +modhouse breaking v_orders, v_customers: the reason.
const breakingMark = "-- +modhouse breaking "

// breaking returns the objects the migrations of head that base does not have mark as
// broken on purpose.
func breaking(head *project.Project, base fs.FS) (map[string]bool, error) {
	out := make(map[string]bool)
	for _, m := range head.Modules {
		for _, mig := range m.Migrations {
			if _, err := fs.Stat(base, mig.Path); err == nil {
				continue
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			sc := bufio.NewScanner(bytes.NewReader(mig.Content))
			for sc.Scan() {
				rest, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), breakingMark)
				if !ok {
					continue
				}
				objects, _, _ := strings.Cut(rest, ":")
				for o := range strings.SplitSeq(objects, ",") {
					out[strings.TrimSpace(o)] = true
				}
			}
		}
	}

	return out, nil
}

// newContract returns what public_contract needs from the Engine of head, nil when the
// rule is off or no object is public.
func newContract(head *engine.Engine, base fs.FS) (*contract, error) {
	if base == nil || !head.RuleEnabled(ruleContract) {
		return nil, nil //nolint:nilnil // nothing to check
	}
	public, err := head.PublicObjects()
	if err != nil || len(public) == 0 {
		return nil, err
	}
	p, err := head.Load()
	if err != nil {
		return nil, err
	}
	marked, err := breaking(p, base)
	if err != nil {
		return nil, err
	}
	c := &contract{public: public, breaking: marked, warning: head.RuleLevel(ruleContract) == engine.LevelWarning}
	if l, ok := head.RuleParams(ruleContract)["allow"].([]any); ok {
		for _, a := range l {
			if s, ok := a.(string); ok {
				c.allow = append(c.allow, s)
			}
		}
	}

	return c, nil
}
