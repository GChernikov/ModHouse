package modtest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// HTTP is the ClickHouse HTTP interface for expected_json_file checks
// (connection.http_url in modhouse.yaml; basic auth with the connection user and
// password).
type HTTP struct {
	URL      string
	User     string
	Password string
	// Database defaults to the current database of Suite.DB.
	Database string
	// Client defaults to http.DefaultClient.
	Client *http.Client
}

// contract runs the checks of a contract: contract/<table>/<check>.
func (r *runner) contract(ctx context.Context, c contract) []Case {
	out := make([]Case, 0, len(c.Checks))
	for _, name := range c.Checks {
		k := Case{Name: "contract/" + c.Table + "/" + name}
		var err error
		switch name {
		case "compile":
			err = r.compile(ctx, c)
		case "columns":
			err = r.columns(ctx, c)
		default:
			err = fmt.Errorf("%w: unknown check %q in the contract of %s", ErrInvalidTest, name, c.Table)
		}
		if err != nil {
			k.Failure = err.Error()
		}
		out = append(out, k)
	}

	return out
}

func (r *runner) compile(ctx context.Context, c contract) error {
	q := c.CompileQuery
	if q == "" {
		q = "SELECT 1 FROM " + sqlfile.QuoteName(c.Table) + " LIMIT 0"
	}
	if _, err := r.s.DB.ExecContext(ctx, q); err != nil {
		return fmt.Errorf("compile check failed: %w", err)
	}

	return nil
}

func (r *runner) columns(ctx context.Context, c contract) error {
	rows, err := r.s.DB.QueryContext(ctx, "SELECT name, type FROM system.columns "+
		"WHERE database = currentDatabase() AND table = ? ORDER BY position", c.Table)
	if err != nil {
		return fmt.Errorf("read columns of %s: %w", c.Table, err)
	}
	defer rows.Close()
	actual := make(map[string]string)
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			return fmt.Errorf("read columns of %s: %w", c.Table, err)
		}
		actual[name] = typ
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read columns of %s: %w", c.Table, err)
	}
	var problems []string
	for _, col := range c.Columns {
		got, ok := actual[col.Name]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("column %q not found in %s", col.Name, c.Table))
		case got != col.Type:
			problems = append(problems, fmt.Sprintf("column %q in %s: type mismatch: got=%q expected=%q", col.Name,
				c.Table, got, col.Type))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w:\n%s", errColumns, strings.Join(problems, "\n"))
	}

	return nil
}

// scenario runs a scenario (docs/spec/TESTS_FORMAT.md, "Lifecycle"):
// scenario/<name>/<check>. A failure outside the checks is the case scenario/<name>.
func (r *runner) scenario(ctx context.Context, s scenario) []Case {
	if err := r.truncate(ctx); err != nil {
		return []Case{scenarioFailure(s, "pre-clean", err)}
	}
	if err := r.statements(ctx, s.Setup); err != nil {
		return []Case{scenarioFailure(s, "setup", err)}
	}
	out := r.scenarioChecks(ctx, s)
	// Cleanup runs also after a failure or a timeout.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := r.statements(cctx, s.Teardown); err != nil {
		out = append(out, scenarioFailure(s, "teardown", err))
	}
	if err := r.truncate(cctx); err != nil {
		out = append(out, scenarioFailure(s, "post-clean", err))
	}

	return out
}

// scenarioChecks loads the fixtures, runs after_fixtures and the checks.
func (r *runner) scenarioChecks(ctx context.Context, s scenario) []Case {
	for _, f := range s.Fixtures {
		if err := r.fixture(ctx, s, f); err != nil {
			return []Case{scenarioFailure(s, "fixture load", err)}
		}
	}
	if err := r.statements(ctx, s.AfterFixtures); err != nil {
		return []Case{scenarioFailure(s, "after_fixtures", err)}
	}
	out := make([]Case, 0, len(s.Checks))
	for _, c := range s.Checks {
		k := Case{Name: "scenario/" + s.Name + "/" + c.Name}
		if err := r.check(ctx, s, c); err != nil {
			k.Failure = err.Error()
		}
		out = append(out, k)
	}

	return out
}

func scenarioFailure(s scenario, step string, err error) Case {
	return Case{Name: "scenario/" + s.Name, Failure: step + " failed: " + err.Error()}
}

// truncate empties the non-empty MergeTree-family tables declared in schema/ of the
// modules; other tables (state tables, anything undeclared) are never touched.
func (r *runner) truncate(ctx context.Context) error {
	rows, err := r.s.DB.QueryContext(ctx, "SELECT name FROM system.tables WHERE database = currentDatabase() "+
		"AND total_rows > 0 AND engine LIKE '%MergeTree%' ORDER BY name")
	if err != nil {
		return fmt.Errorf("list non-empty tables: %w", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return fmt.Errorf("list non-empty tables: %w", err)
		}
		if _, ok := r.inv.Owners[n]; ok {
			names = append(names, n)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list non-empty tables: %w", err)
	}
	for _, n := range names {
		if _, err := r.s.DB.ExecContext(ctx, "TRUNCATE TABLE IF EXISTS "+sqlfile.QuoteName(n)); err != nil {
			return fmt.Errorf("truncate %s: %w", n, err)
		}
	}

	return nil
}

// statements executes each non-empty item as one statement.
func (r *runner) statements(ctx context.Context, stmts []string) error {
	for _, s := range stmts {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, err := r.s.DB.ExecContext(ctx, s); err != nil {
			preview := s
			if len(preview) > 80 {
				preview = preview[:80] + "..."
			}

			return fmt.Errorf("exec %q: %w", preview, err)
		}
	}

	return nil
}

func (r *runner) fixture(ctx context.Context, s scenario, f fixture) error {
	data, err := readRelative(r.s.FS, s.dir, f.File, ".jsonl")
	if err != nil {
		return fmt.Errorf("fixture %q: %w", f.Name, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if _, err := r.s.DB.ExecContext(ctx, "INSERT INTO "+f.Table+" FORMAT JSONEachRow\n"+string(data)); err != nil {
		return fmt.Errorf("fixture %q: insert into %s: %w", f.Name, f.Table, err)
	}

	return nil
}

// check runs a scenario check; the comparison mode is chosen by the first populated
// field: expected_json_file, expected_rows / expected_rows_file, expected.
func (r *runner) check(ctx context.Context, s scenario, c check) error {
	if strings.TrimSpace(c.QueryFile) != "" {
		data, err := readRelative(r.s.FS, s.dir, c.QueryFile, "")
		if err != nil {
			return fmt.Errorf("load query_file: %w", err)
		}
		c.Query = string(data)
	}
	switch {
	case strings.TrimSpace(c.ExpectedJSONFile) != "":
		data, err := readRelative(r.s.FS, s.dir, c.ExpectedJSONFile, ".json")
		if err != nil {
			return fmt.Errorf("load expected_json_file: %w", err)
		}
		var want []map[string]any
		if err := decodeJSON(data, &want); err != nil {
			return fmt.Errorf("load expected_json_file: %w", err)
		}
		got, err := r.queryJSON(ctx, c.Query)
		if err != nil {
			return fmt.Errorf("query failed: %w", err)
		}

		return compareJSONRows(got, want)
	case len(c.ExpectedRows) > 0 || strings.TrimSpace(c.ExpectedRowsFile) != "":
		want := c.ExpectedRows
		if len(want) == 0 {
			data, err := readRelative(r.s.FS, s.dir, c.ExpectedRowsFile, ".json")
			if err != nil {
				return fmt.Errorf("load expected_rows_file: %w", err)
			}
			if err := json.Unmarshal(data, &want); err != nil {
				return fmt.Errorf("load expected_rows_file: %w", err)
			}
		}
		got, err := r.queryRows(ctx, c.Query)
		if err != nil {
			return fmt.Errorf("query failed: %w", err)
		}

		return compareStringRows(got, want)
	default:
		var v any
		if err := r.s.DB.QueryRowContext(ctx, c.Query).Scan(&v); err != nil {
			return fmt.Errorf("query failed: %w", err)
		}
		if got := fmt.Sprint(v); got != c.Expected {
			return fmt.Errorf("%w: got=%q expected=%q", errUnexpected, got, c.Expected)
		}

		return nil
	}
}

// queryRows renders every value with fmt.Sprint.
func (r *runner) queryRows(ctx context.Context, q string) ([][]string, error) {
	rows, err := r.s.DB.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := [][]string{}
	for rows.Next() {
		values := make([]any, len(cols))
		targets := make([]any, len(cols))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		line := make([]string, len(cols))
		for i, v := range values {
			line[i] = fmt.Sprint(v)
		}
		out = append(out, line)
	}

	return out, rows.Err()
}

// errNoHTTP is the failure of an expected_json_file check without an HTTP interface.
var errNoHTTP = fmt.Errorf("%w: expected_json_file needs connection.http_url", ErrInvalidTest)

// httpTimeout bounds one JSON check query.
const httpTimeout = 5 * time.Minute

// queryJSON runs the query over HTTP with FORMAT JSONEachRow and decodes the rows,
// keeping numbers as json.Number (their exact textual form).
func (r *runner) queryJSON(ctx context.Context, q string) ([]map[string]any, error) {
	h := r.s.HTTP
	if h == nil || h.URL == "" {
		return nil, errNoHTTP
	}
	u, err := url.Parse(h.URL)
	if err != nil {
		return nil, fmt.Errorf("http_url: %w", err)
	}
	database := h.Database
	if database == "" {
		if database, err = ddl.CurrentDatabase(ctx, r.s.DB); err != nil {
			return nil, err
		}
	}
	params := u.Query()
	params.Set("database", database)
	params.Set("output_format_json_quote_64bit_integers", "0")
	u.RawQuery = params.Encode()
	body := strings.TrimRight(strings.TrimSpace(q), ";") + " FORMAT JSONEachRow"
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	if h.User != "" || h.Password != "" {
		req.SetBasicAuth(h.User, h.Password)
	}
	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))

		return nil, fmt.Errorf("%w: HTTP %d: %s", ErrHTTP, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	out := []map[string]any{}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 64<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var row map[string]any
		if err := decodeJSON(line, &row); err != nil {
			return nil, fmt.Errorf("decode JSON row %q: %w", line, err)
		}
		out = append(out, row)
	}

	return out, sc.Err()
}

// ErrHTTP is a non-200 response of the HTTP interface.
var ErrHTTP = errcode.New("tests_failed", "clickhouse HTTP interface")

func decodeJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	return dec.Decode(v)
}

// Failures of checks.
var (
	errMismatch   = errcode.New("tests_failed", "unexpected rows")
	errUnexpected = errcode.New("tests_failed", "unexpected result")
	errColumns    = errcode.New("tests_failed", "columns differ from the contract")
)

// compareJSONRows compares by position; only the fields of the expected objects are
// compared, with their JSON types (numbers by textual form).
func compareJSONRows(got, want []map[string]any) error {
	if len(got) != len(want) {
		return fmt.Errorf("%w: row count mismatch: got=%d expected=%d", errMismatch, len(got), len(want))
	}
	for i := range want {
		for field, w := range want[i] {
			g, ok := got[i][field]
			if !ok {
				return fmt.Errorf("%w: row %d: field %q missing in result", errMismatch, i, field)
			}
			if !reflect.DeepEqual(g, w) {
				return fmt.Errorf("%w: row %d field %q: got=%v (%T) expected=%v (%T)", errMismatch, i, field, g, g, w,
					w)
			}
		}
	}

	return nil
}

// compareStringRows compares row count, width and every value by position.
func compareStringRows(got, want [][]string) error {
	if len(got) != len(want) {
		return fmt.Errorf("%w: row count mismatch: got=%d expected=%d", errMismatch, len(got), len(want))
	}
	for i := range want {
		if len(got[i]) != len(want[i]) {
			return fmt.Errorf("%w: row %d width mismatch: got=%d expected=%d", errMismatch, i, len(got[i]),
				len(want[i]))
		}
		for j := range want[i] {
			if got[i][j] != want[i][j] {
				return fmt.Errorf("%w: row %d column %d mismatch: got=%q expected=%q", errMismatch, i, j, got[i][j],
					want[i][j])
			}
		}
	}

	return nil
}
