package modtest

import (
	"context"
	"fmt"
	"strings"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// errColumns is the failure of a contract.
var errColumns = errcode.New("tests_failed", "columns differ from the contract")

// contract runs DESCRIBE of the object, or of the query of a parameterised view: it
// compiles, and every declared column exists with exactly its type
// (docs/spec/TESTS_FORMAT.md, "Contracts"): contract/<object>.
func (r *runner) contract(ctx context.Context, c contract) Case {
	k := Case{Name: "contract/" + c.Object}
	if err := r.describe(ctx, c); err != nil {
		k.Failure = err.Error()
	}

	return k
}

func (r *runner) describe(ctx context.Context, c contract) error {
	q := "DESCRIBE TABLE " + sqlfile.QuoteName(c.Object)
	if c.Query != "" {
		q = "DESCRIBE (" + c.Query + ")"
	}
	// A nested type on one line, as a contract writes it.
	rows, err := r.s.DB.QueryContext(ctx, q+" SETTINGS print_pretty_type_names = 0")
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
	if len(actual) == 0 {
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
