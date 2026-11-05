package ddl

import (
	"context"
	"database/sql"
	"errors"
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
// Only existing objects of the current database are kept (this drops built-in table
// functions and names of other databases).
//
// system.tables.dependencies_table is not used: it lists the materialized views that
// read from an object, not what the object reads.
type Dependencies struct {
	// On lists, per object, the objects of the current database it depends on, sorted.
	On map[string][]string
	// Errors are the objects whose query ClickHouse could not explain.
	Errors map[string]error
	// Unexplained are the objects whose query this server cannot put through EXPLAIN
	// QUERY TREE at all (NOT_IMPLEMENTED: the query turns the analyzer off, which 25.x
	// does not override), with the reason. On still has their MV target and loading
	// dependencies.
	Unexplained map[string]string
}

// codeNotImplemented is ClickHouse's NOT_IMPLEMENTED.
const codeNotImplemented = 48

var (
	// queryParam is a parameter of a parameterised view: {name:Type}.
	queryParam   = regexp.MustCompile(`\{(\w+):([^{}]+)\}`)
	explainTable = regexp.MustCompile(`^\s*TABLE id: \d+, (?:alias: [^,]*, )?table_name: (.+)$`)
	// explainTableFunction may be a call of a parameterised view (26.x).
	explainTableFunction = regexp.MustCompile(`^\s*TABLE_FUNCTION id: \d+, (?:alias: [^,]*, )?` +
		`table_function_name: ([^,\s]+)`)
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

	exists := make(map[string]bool, len(objects))
	for _, o := range objects {
		exists[o.name] = true
	}
	d := &Dependencies{
		On: make(map[string][]string), Errors: make(map[string]error), Unexplained: make(map[string]string),
	}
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
			var ex *clickhouse.Exception
			switch {
			case errors.As(err, &ex) && ex.Code == codeNotImplemented:
				d.Unexplained[o.name] = err.Error()
			case err != nil:
				d.Errors[o.name] = err
			}
			on = append(on, refs...)
		}
		on = slices.DeleteFunc(on, func(n string) bool { return !exists[n] || n == o.name })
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
	rows, err := c.QueryContext(readContext(ctx), `SELECT name, engine, as_select, create_table_query,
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

// paramValues are the expressions tried, in order, as the values of the parameters of
// a parameterised view: the default of the type, then now() cast to the type (a view
// may compute with its parameters, e.g. pass {from:UInt64} - 86400 to a UInt32
// parameter of another view).
var paramValues = []string{"defaultValueOfTypeName(?)", "accurateCastOrDefault(now(), ?)"}

// explainRefs returns the objects of database db referred to by the query tree of a
// SELECT. Parameters of a parameterised view get values from paramValues.
func explainRefs(ctx context.Context, c Conn, query, db string) ([]string, error) {
	params := queryParam.FindAllStringSubmatch(query, -1)
	var err error
	for i, expr := range paramValues {
		if i > 0 && len(params) == 0 {
			break
		}
		var values clickhouse.Parameters
		if values, err = paramSet(ctx, c, params, expr); err != nil {
			return nil, err
		}
		var lines []string
		if lines, err = explain(ctx, c, query, values); err == nil {
			return treeRefs(lines, db), nil
		}
	}

	return nil, err
}

// paramSet computes the value of every parameter {name:Type} with expr (? = Type).
func paramSet(ctx context.Context, c Conn, params [][]string, expr string) (clickhouse.Parameters, error) {
	out := clickhouse.Parameters{}
	for _, m := range params {
		if _, ok := out[m[1]]; ok {
			continue
		}
		var v sql.NullString
		if err := c.QueryRowContext(ctx, "SELECT toString("+expr+")", m[2]).Scan(&v); err != nil {
			return nil, fmt.Errorf("value of parameter %s %s: %w", m[1], m[2], err)
		}
		out[m[1]] = v.String
		if !v.Valid {
			out[m[1]] = `\N`
		}
	}

	return out, nil
}

func explain(ctx context.Context, c Conn, query string, params clickhouse.Parameters) ([]string, error) {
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

	return lines, nil
}

// treeRefs extracts the objects of database db from EXPLAIN QUERY TREE output: table
// nodes, table functions (a call of a parameterised view is a TABLE node up to 25.x
// and a table function in 26.x; built-in ones are dropped by the caller, which keeps
// existing objects only), and the first constant argument of dictionary(),
// dictGet* / dictHas / dictIsIn and joinGet*.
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
		if m := explainTableFunction.FindStringSubmatch(l); len(m) > 1 && m[1] != "dictionary" {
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
