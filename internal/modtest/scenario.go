package modtest

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// errSet refuses SET in a file of a test: over HTTP without a session it acts on its own
// request only.
var errSet = errcode.New("project_invalid",
	"SET acts on its own request only: put the setting into SETTINGS of the statement")

// scenario runs a scenario over HTTP (docs/spec/TESTS_FORMAT.md, "Scenarios"): the
// declared tables truncated, given/, expect/, teardown.sql, the tables truncated again.
// A query of expect/ is the case <s.Case>/<query>; a failure outside expect/ is the case
// s.Case. between, when not nil, runs after given/ (the migration of the test of a
// migration): its error stops the scenario and is returned, after the cleanup.
func (r *runner) scenario(ctx context.Context, s scenario, between func(context.Context) error) ([]Case, error) {
	fail := func(err error) Case { return Case{Name: s.Case, Failure: err.Error()} }
	var out []Case
	if err := r.truncate(ctx); err != nil {
		return []Case{fail(fmt.Errorf("truncate: %w", err))}, nil
	}
	var stop error
	if err := r.given(ctx, s); err != nil {
		out = append(out, fail(err))
	} else if stop = r.between(ctx, between); stop == nil {
		for _, e := range s.Expect {
			k := Case{Name: s.Case + "/" + e.Name}
			if err := r.expect(ctx, e); err != nil {
				k.Failure = err.Error()
			}
			out = append(out, k)
		}
	}
	// Cleanup runs also after a failure or a timeout.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if s.Teardown != "" {
		if err := r.exec(cctx, s.Teardown); err != nil {
			out = append(out, fail(err))
		}
	}
	if err := r.truncate(cctx); err != nil {
		out = append(out, fail(fmt.Errorf("truncate: %w", err)))
	}

	return out, stop
}

// given runs given/ in order: a .csv (CSVWithNames) or .jsonl (JSONEachRow) is the body
// of an INSERT into the table of its name, a .sql is executed.
func (r *runner) given(ctx context.Context, s scenario) error {
	for _, p := range s.Given {
		if path.Ext(p) == extSQL {
			if err := r.exec(ctx, p); err != nil {
				return err
			}

			continue
		}
		data, err := fs.ReadFile(r.s.FS, p)
		if err != nil {
			return err
		}
		format := "CSVWithNames"
		if path.Ext(p) == extJSONL {
			format = "JSONEachRow"
		}
		q := "INSERT INTO " + sqlfile.QuoteName(givenTable(p)) + " FORMAT " + format
		if _, err := r.s.HTTP.post(ctx, r.database, q, string(data)); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}

	return nil
}

// exec executes the statements of the file p, one request each.
func (r *runner) exec(ctx context.Context, p string) error {
	data, err := fs.ReadFile(r.s.FS, p)
	if err != nil {
		return err
	}
	src := string(data)
	for i, st := range sqlfile.Statements(src) {
		at := fmt.Sprintf("%s, statement %d (line %d)", p, i+1, st.Line)
		if sqlfile.IsSet(st) {
			return fmt.Errorf("%s: %w", at, errSet)
		}
		first, last := st.Tokens[0], st.Tokens[len(st.Tokens)-1]
		if _, err := r.s.HTTP.post(ctx, r.database, "", src[first.Off:last.End]); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
	}

	return nil
}

// expect runs a query of expect/ and compares its result as text with <name>.csv, or
// its error with <name>.error; with Suite.Update it runs the query twice and writes the
// .csv of a stable result.
func (r *runner) expect(ctx context.Context, e expectation) error {
	h := r.s.HTTP
	csvPath := strings.TrimSuffix(e.Path, extSQL) + extCSV
	got, err := h.text(ctx, r.database, e.Query)
	switch {
	case e.Error != "":
		return r.expectError(ctx, e, err)
	case err != nil:
		return fmt.Errorf("%w: %w", errResult, err)
	case r.s.Update:
		again, err := h.text(ctx, r.database, e.Query)
		if err != nil {
			return fmt.Errorf("%w: the second run: %w", errResult, err)
		}
		if again != got {
			return fmt.Errorf("%w: the result differs between two runs (an ORDER BY missing, or now(), "+
				"rand()?); - the first, + the second:\n%s", errResult, lineDiff(got, again))
		}
		if e.HasCSV && e.CSV == got {
			return nil
		}
		if err := r.s.Write(csvPath, []byte(got)); err != nil {
			return err
		}
		r.updated = append(r.updated, csvPath)

		return nil
	case !e.HasCSV:
		return fmt.Errorf("%w: no expected result: write %s or %s.error, or run modhouse test --update",
			errResult, path.Base(csvPath), e.Name)
	case got != e.CSV:
		return compareText(csvPath, e.CSV, got)
	}

	return nil
}

// expectError compares the error of a query with the name in <name>.error.
func (r *runner) expectError(ctx context.Context, e expectation, err error) error {
	if err == nil {
		return fmt.Errorf("%w: the query succeeded; %s.error expects %s", errResult, e.Name, e.Error)
	}
	n := errorNumber(err)
	if n == 0 {
		return fmt.Errorf("%w: %w", errResult, err)
	}
	name, nameErr := r.s.HTTP.errorName(ctx, r.database, n)
	if nameErr != nil {
		return nameErr
	}
	if name != e.Error {
		return fmt.Errorf("%w: error %s (code %d), %s.error expects %s: %w", errResult, name, n, e.Name, e.Error, err)
	}

	return nil
}

// errResult is a query of expect/ whose result is not the expected one.
var errResult = errcode.New("tests_failed", "unexpected result")

// compareText describes how the result got differs from the file want of path. Nothing
// is normalised; when only line ends, a byte order mark or the line end after the last
// row differ, the failure says so.
func compareText(path, want, got string) error {
	norm := strings.ReplaceAll(strings.TrimPrefix(want, "\ufeff"), "\r\n", "\n")
	if !strings.HasSuffix(norm, "\n") {
		norm += "\n"
	}
	if norm == got {
		return fmt.Errorf("%w: %s differs only by CRLF line ends, a byte order mark or the line end after "+
			"the last row: save it with LF line ends, without a BOM, ending with a line end", errResult, path)
	}

	return fmt.Errorf("%w: %s; - expected, + actual:\n%s", errResult, path, lineDiff(want, got))
}

// lineDiff is ddl.LineDiff of two results, without the empty line after the last line
// end.
func lineDiff(a, b string) string {
	return ddl.LineDiff(strings.TrimSuffix(a, "\n"), strings.TrimSuffix(b, "\n"))
}

// truncate empties the non-empty MergeTree-family tables declared in schema/ of the
// modules, over HTTP; other tables (state tables, anything undeclared) are never touched.
func (r *runner) truncate(ctx context.Context) error {
	out, err := r.s.HTTP.post(ctx, r.database, "", "SELECT name FROM system.tables "+
		"WHERE database = currentDatabase() AND total_rows > 0 AND engine LIKE '%MergeTree%' ORDER BY name "+
		"FORMAT TSVRaw")
	if err != nil {
		return err
	}
	for name := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if _, ok := r.inv.Owners[name]; !ok || name == "" {
			continue
		}
		q := "TRUNCATE TABLE IF EXISTS " + sqlfile.QuoteName(name)
		if _, err := r.s.HTTP.post(ctx, r.database, "", q); err != nil {
			return fmt.Errorf("truncate %s: %w", name, err)
		}
	}

	return nil
}
