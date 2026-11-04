package ddl

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// Dependencies are the objects of the current database that each object reads or
// writes, as resolved by ClickHouse (docs/spec/TESTS_FORMAT.md, "Layer dependencies"):
//
//   - views and materialized views (incl. refreshable): the tables, views and
//     dictionaries of the query tree of their SELECT (EXPLAIN QUERY TREE of
//     system.tables.as_select: table nodes, dictionary() and the dictionary / Join table
//     of dictGet* / dictHas / joinGet*);
//   - materialized views: the TO target, from the canonical create_table_query;
//   - dictionaries: system.tables.loading_dependencies_table.
//
// system.tables.dependencies_table is not used: it lists the materialized views that
// read from an object, not what the object reads.
type Dependencies struct {
	// On lists, per object, the objects of the current database it depends on, sorted.
	On map[string][]string
	// Errors are the objects whose query ClickHouse could not explain.
	Errors map[string]error
}

var (
	// queryParam is a parameter of a parameterised view: {name:Type}.
	queryParam      = regexp.MustCompile(`\{(\w+):([^{}]+)\}`)
	explainTable    = regexp.MustCompile(`^\s*TABLE id: \d+, (?:alias: [^,]*, )?table_name: (.+)$`)
	explainFunction = regexp.MustCompile(`^\s*(?:FUNCTION id: \d+, function_name|TABLE_FUNCTION id: \d+, ` +
		`(?:alias: [^,]*, )?table_function_name): (\w+)`)
	explainConstant = regexp.MustCompile(
		`^\s*CONSTANT id: \d+, constant_value: \\?'(.*?)\\?', constant_value_type: String`)
)

// identRe is a possibly qualified, possibly back-quoted identifier.
const identRe = "(?:`(?:[^`]|``)*`|[\\w$]+)(?:\\.(?:`(?:[^`]|``)*`|[\\w$]+))?"

// ReadDependencies reads the dependencies of the objects of the current database.
func ReadDependencies(ctx context.Context, c Conn) (*Dependencies, error) {
	db, err := CurrentDatabase(ctx, c)
	if err != nil {
		return nil, err
	}
	objects, err := dependencySources(ctx, c)
	if err != nil {
		return nil, err
	}

	d := &Dependencies{On: make(map[string][]string), Errors: make(map[string]error)}
	for _, o := range objects {
		on := o.loading
		switch o.engine {
		case "View", "MaterializedView":
			if t := mvTargetRef(o.create); t != "" {
				on = append(on, local(t, db))
			}
			if o.query == "" {
				break
			}
			refs, err := explainRefs(ctx, c, o.query, db)
			if err != nil {
				d.Errors[o.name] = err

				break
			}
			on = append(on, refs...)
		}
		on = slices.DeleteFunc(on, func(n string) bool { return n == "" || n == o.name })
		if len(on) > 0 {
			slices.Sort(on)
			d.On[o.name] = slices.Compact(on)
		}
	}

	return d, nil
}

// depObject is an object of system.tables with the columns dependencies come from.
type depObject struct {
	name, engine, query, create string
	loading                     []string
}

func dependencySources(ctx context.Context, c Conn) ([]depObject, error) {
	rows, err := c.QueryContext(ctx, `SELECT name, engine, as_select, create_table_query,
    arrayFilter((t, d) -> d = database, loading_dependencies_table, loading_dependencies_database)
FROM system.tables
WHERE database = currentDatabase() AND NOT is_temporary AND NOT startsWith(name, '.')
ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("read dependencies: %w", err)
	}
	defer rows.Close()
	var out []depObject
	for rows.Next() {
		var o depObject
		if err := rows.Scan(&o.name, &o.engine, &o.query, &o.create, &o.loading); err != nil {
			return nil, fmt.Errorf("read dependencies: %w", err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read dependencies: %w", err)
	}

	return out, nil
}

// unquoteIdent turns `db`.`na“me` into db.na`me.
func unquoteIdent(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '`' {
			b.WriteByte(s[i])

			continue
		}
		for i++; i < len(s); i++ {
			if s[i] == '`' {
				if i+1 < len(s) && s[i+1] == '`' {
					b.WriteByte('`')
					i++

					continue
				}

				break
			}
			b.WriteByte(s[i])
		}
	}

	return b.String()
}

// local returns the name of an object of database db referred to as "db.name" or
// "name" (current database), or "" for an object of another database.
func local(ref, db string) string {
	if rest, ok := strings.CutPrefix(ref, db+"."); ok {
		return rest
	}
	if strings.Contains(ref, ".") {
		return ""
	}

	return ref
}

// explainRefs returns the objects of database db referred to by the query tree of a
// SELECT. Parameters of a parameterised view get the default value of their type.
func explainRefs(ctx context.Context, c Conn, query, db string) ([]string, error) {
	params := clickhouse.Parameters{}
	for _, m := range queryParam.FindAllStringSubmatch(query, -1) {
		if _, ok := params[m[1]]; ok {
			continue
		}
		var v sql.NullString
		if err := c.QueryRowContext(ctx, "SELECT toString(defaultValueOfTypeName(?))", m[2]).Scan(&v); err != nil {
			return nil, fmt.Errorf("default value of parameter %s %s: %w", m[1], m[2], err)
		}
		params[m[1]] = v.String
		if !v.Valid {
			params[m[1]] = `\N`
		}
	}
	rows, err := c.QueryContext(clickhouse.Context(ctx, clickhouse.WithParameters(params)), "EXPLAIN QUERY TREE "+query)
	if err != nil {
		return nil, fmt.Errorf("explain query tree: %w", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return nil, fmt.Errorf("explain query tree: %w", err)
		}
		lines = append(lines, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("explain query tree: %w", err)
	}

	return treeRefs(lines, db), nil
}

// treeRefs extracts the objects of database db from EXPLAIN QUERY TREE output: table
// nodes, and the first constant argument of dictionary(), dictGet* / dictHas /
// dictIsIn and joinGet*.
func treeRefs(lines []string, db string) []string {
	var out []string
	pending := -1 // indentation of a function whose first constant names an object
	for _, l := range lines {
		indent := len(l) - len(strings.TrimLeft(l, " "))
		if pending >= 0 && indent <= pending {
			pending = -1
		}
		if m := explainTable.FindStringSubmatch(l); m != nil {
			out = append(out, local(m[1], db))

			continue
		}
		if m := explainFunction.FindStringSubmatch(l); m != nil {
			if namesObject(m[1]) {
				pending = indent
			}

			continue
		}
		if m := explainConstant.FindStringSubmatch(l); m != nil && pending >= 0 {
			out = append(out, local(strings.ReplaceAll(m[1], `\'`, "'"), db))
			pending = -1
		}
	}

	return out
}

// namesObject reports whether the first argument of a function names a dictionary or
// a Join table.
func namesObject(fn string) bool {
	return fn == "dictionary" || strings.HasPrefix(fn, "dictGet") || strings.HasPrefix(fn, "dictHas") ||
		strings.HasPrefix(fn, "dictIsIn") || strings.HasPrefix(fn, "joinGet")
}
