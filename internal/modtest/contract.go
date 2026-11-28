package modtest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// errColumns is the failure of a contract.
var errColumns = errcode.New("tests_failed", "columns differ from the contract")

// errParam is the failure of a contract whose parameters cannot be given values.
var errParam = errcode.New("tests_failed", "parameter")

// identifierType is the type of a parameter that is a name: it has no default value.
const identifierType = "Identifier"

// contract runs DESCRIBE of the object, of the query of a parameterised view or of the
// query of a consumer: it compiles, and every declared column exists with exactly its
// type (docs/spec/TESTS_FORMAT.md, "Contracts", "Contracts of consumers").
func (r *runner) contract(ctx context.Context, c contract) Case {
	k := Case{Name: c.Case}
	switch {
	case c.Problem != "":
		k.Failure = "the folder of consumer " + c.Consumer + " cannot be read: " + c.Problem
	default:
		if err := r.describe(ctx, c); err != nil {
			k.Failure = err.Error()
		}
	}

	return k
}

func (r *runner) describe(ctx context.Context, c contract) error {
	q := "DESCRIBE TABLE " + sqlfile.QuoteName(c.Object)
	if c.Query != "" {
		q = "DESCRIBE (" + c.Query + ")"
		params, err := r.params(ctx, c)
		if err != nil {
			return err
		}
		if len(params) > 0 {
			ctx = clickhouse.Context(ctx, clickhouse.WithParameters(params))
		}
	}
	// A nested type on one line, as a contract writes it.
	rows, err := r.conn.QueryContext(ctx, q+" SETTINGS print_pretty_type_names = 0")
	if err != nil {
		return fmt.Errorf("DESCRIBE: %w", err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	actual := make(map[string]string)
	for rows.Next() {
		name, typ := "", ""
		dest := make([]any, len(cols))
		dest[0], dest[1] = &name, &typ
		for i := 2; i < len(dest); i++ {
			dest[i] = new(string)
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		actual[name] = typ
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// The connection is free again (one connection when reads are taken).
	if err := rows.Close(); err != nil {
		return err
	}
	r.logReads(ctx, c.Case, q)
	if len(actual) == 0 && c.Consumer == "" {
		return fmt.Errorf("%w: DESCRIBE gives no columns: a parameterised view needs tests/contracts/%s.sql, "+
			"a query with its parameters", errColumns, c.Object)
	}
	var problems []string
	for _, col := range c.Columns {
		got, ok := actual[col.Name]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("column %s not found", col.Name))
		case got != col.Type:
			problems = append(problems, fmt.Sprintf("column %s is %s, the contract says %s", col.Name, got, col.Type))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w:\n%s", errColumns, strings.Join(problems, "\n"))
	}

	return nil
}

// logReads describes q once more, marked so that what it reads is read back
// (Suite.Reads), with the analyzer: the old one logs no table of a DESCRIBE. A query the
// analyzer refuses is described as the profile has it. The verdict of the contract is
// the DESCRIBE as the profile has it, run before.
func (r *runner) logReads(ctx context.Context, name, q string) {
	if r.reads == nil {
		return
	}
	for _, analyzer := range []bool{true, false} {
		if r.describeMarked(r.reads.Context(ctx, name, analyzer), q) == nil {
			r.described = true

			return
		}
	}
}

// describeMarked runs q and reads its rows: they are not needed, only the query log.
func (r *runner) describeMarked(ctx context.Context, q string) error {
	rows, err := r.conn.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		// see above
	}

	return rows.Err()
}

// params returns the values of the parameters of the query ({name:Type}): those of
// <name>.params, the default value of its type for the others, as the server gives it.
// A name (Identifier) has no default; a value of .params the query does not use is a
// typo.
func (r *runner) params(ctx context.Context, c contract) (clickhouse.Parameters, error) {
	used := sqlfile.QueryParams(c.Query)
	out := make(clickhouse.Parameters, len(used))
	for _, p := range used {
		if v, ok := c.Params[p.Name]; ok {
			out[p.Name] = v

			continue
		}
		if p.Type == identifierType {
			return nil, fmt.Errorf("%w {%s:%s} has no default value: give it in the .params file (name,value)",
				errParam, p.Name, p.Type)
		}
		var v string
		err := r.conn.QueryRowContext(ctx, `SELECT ifNull(toString(defaultValueOfTypeName(?)), '\\N')`, p.Type).Scan(&v)
		if err != nil {
			return nil, fmt.Errorf("the default value of parameter {%s:%s}: %w", p.Name, p.Type, err)
		}
		out[p.Name] = v
	}
	for _, name := range slices.Sorted(maps.Keys(c.Params)) {
		if _, ok := out[name]; !ok {
			return nil, fmt.Errorf("%w %s of the .params file is not used by the query", errParam, name)
		}
	}

	return out, nil
}
