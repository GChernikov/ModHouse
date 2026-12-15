//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// gooseModule is the migrator of TestExternalMigrator: the released command, as its users
// install it. It is no dependency of modhouse, which knows nothing of its journal.
const gooseModule = "github.com/pressly/goose/v3/cmd/goose@v3.29.0"

// gooseMigrations are the migrations of the project of TestExternalMigrator. The first
// three are in the dump; of the tail, 4 writes a row and 5 changes a table.
var gooseMigrations = []struct{ name, sql string }{
	{"00001_orders.sql", "CREATE TABLE orders (id UInt64, amount UInt64) ENGINE = MergeTree ORDER BY id;"},
	{"00002_totals.sql", `CREATE TABLE totals (day Date, amount UInt64) ENGINE = SummingMergeTree ORDER BY day;
CREATE MATERIALIZED VIEW orders_mv TO totals AS SELECT today() AS day, amount FROM orders;
INSERT INTO orders (id, amount) VALUES (1, 10);`},
	{"00003_status.sql", `ALTER TABLE orders ADD COLUMN status String DEFAULT 'new';
CREATE TABLE rates (day Date, rate Decimal(18, 6)) ENGINE = URL('${RATES_URL}', 'CSV');
CREATE DICTIONARY orders_dict (id UInt64, status String) PRIMARY KEY id
SOURCE(CLICKHOUSE(USER '${CH_USER}' PASSWORD '${CH_PASSWORD}' DB '${CH_DB}' TABLE 'orders'))
LIFETIME(0) LAYOUT(FLAT());`},
	{"00004_paid.sql", "INSERT INTO orders (id, amount, status) VALUES (4, 40, 'paid');"},
	{"00005_note.sql", "ALTER TABLE orders ADD COLUMN note String;"},
}

// gooseProject is a project whose migrations goose runs, with the module of modhouse
// next to them.
type gooseProject struct {
	t          *testing.T
	env        chtest.Env
	dir, tools string
}

func newGooseProject(t *testing.T) *gooseProject {
	t.Helper()
	p := &gooseProject{t: t, env: chtest.LoadEnv(t), dir: t.TempDir(), tools: t.TempDir()}
	if p.env.Topology != "single" {
		t.Skip("the journal goose creates does not replicate")
	}
	install := exec.CommandContext(t.Context(), "go", "install", gooseModule)
	install.Dir = p.tools // no module: nothing of this one changes
	install.Env = append(os.Environ(), "GOBIN="+p.tools, "GOFLAGS=")
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install goose: %v\n%s", err, out)
	}
	exe, err := filepath.Abs(binary(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(p.tools, "modhouse")); err != nil {
		t.Fatal(err)
	}
	p.write("modhouse.yaml", `vars:
  CH_DB: "${CH_DB}"
  ORDERS_DICT_SOURCE_PASSWORD: "${CH_PASSWORD}"
  RATES_URL: "${RATES_URL}"
dump:
  database_var: CH_DB
`)
	p.write("modules/shop/module.yaml", "objects:\n  goose_db_version: {initial_data: true}\n")
	p.release(3)

	return p
}

func (p *gooseProject) write(path, content string) {
	p.t.Helper()
	chtest.WriteFiles(p.t, p.dir, map[string]string{path: content})
}

// release adds the first n migrations to the repository.
func (p *gooseProject) release(n int) {
	p.t.Helper()
	for _, m := range gooseMigrations[:n] {
		p.write("migrations/"+m.name, "-- +goose Up\n-- +goose ENVSUB ON\n"+m.sql+"\n")
	}
}

// Commands of a deployment, for sh on a database.
const (
	gooseUp       = `goose -dir migrations clickhouse "$DSN" up`
	schemaDump    = `modhouse --dsn "$DSN" schema dump --module shop`
	schemaInstall = `modhouse --dsn "$DSN" --format json schema install --module shop`
)

// sh runs a command for a database, in the directory of the project, with the address of
// rates of the environment.
func (p *gooseProject) sh(db chtest.Env, rates, command string) (string, error) {
	p.t.Helper()
	u, err := url.Parse(db.DSN)
	if err != nil {
		p.t.Fatal(err)
	}
	password, _ := u.User.Password()
	cmd := exec.CommandContext(context.Background(), "sh", "-ec", command)
	cmd.Dir = p.dir
	cmd.Env = []string{
		"DSN=" + db.DSN, "CH_DB=" + db.Database(), "CH_USER=" + u.User.Username(), "CH_PASSWORD=" + password,
		"RATES_URL=" + rates, "HOME=" + p.tools, "PATH=" + p.tools + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	if dir, ok := os.LookupEnv("GOCOVERDIR"); ok {
		cmd.Env = append(cmd.Env, "GOCOVERDIR="+dir)
	}
	begin := time.Now()
	out, err := cmd.CombinedOutput()
	p.t.Logf("%s on %s: %s", command, db.Database(), time.Since(begin).Round(time.Millisecond))

	return string(out), err
}

func (p *gooseProject) ok(db chtest.Env, rates, command string) string {
	p.t.Helper()
	out, err := p.sh(db, rates, command)
	if err != nil {
		p.t.Fatalf("%s: %v\n%s", command, err, out)
	}

	return out
}

// files are the files of the module of modhouse.
func (p *gooseProject) files() map[string]string {
	p.t.Helper()

	return p.env.Files(p.t, filepath.Join(p.dir, "modules"))
}

const (
	journalRows = "SELECT toString(tuple(*)) AS r FROM goose_db_version ORDER BY r"
	// journalFacts leave out when a migration ran, which differs between two databases.
	journalFacts = "SELECT toString((version_id, is_applied)) AS r FROM goose_db_version ORDER BY r"
	orderRows    = "SELECT toString((id, amount, status)) AS r FROM orders ORDER BY r"
	// catalog is the schema as the server tells it, read without modhouse; a UUID, which
	// some configurations show, is of one database.
	catalog = "SELECT r FROM (SELECT concat(name, ' ', engine, ' ', replaceRegexpOne(replaceAll(" +
		"create_table_query, currentDatabase(), 'DB'), ' UUID \\'[0-9a-f-]+\\'', '')) AS r " +
		"FROM system.tables WHERE database = currentDatabase() " +
		"UNION ALL SELECT concat(table, '.', name, ' ', toString(position), ' ', type, ' ', default_expression) " +
		"FROM system.columns WHERE database = currentDatabase()) ORDER BY r"
)

// TestExternalMigrator: a database bootstrapped from a dump is, for the migrator that made
// the source, one where it ran the migrations of the dump itself: its journal comes as
// initial data, it repeats none of them and runs the newer ones, and the result is that of
// all the migrations from scratch. No baseline by hand, no adapter for the migrator.
func TestExternalMigrator(t *testing.T) {
	t.Parallel()
	p := newGooseProject(t)
	const rates, otherRates = "http://rates.example/a.csv", "http://rates.example/b.csv"

	// The reference database, dumped after three migrations.
	a, aDB := chtest.NewDatabase(t, p.env)
	p.ok(a, rates, gooseUp)
	source := chtest.Strings(t, aDB, journalRows)
	sourceCatalog, sourceOrders := chtest.Strings(t, aDB, catalog), chtest.Strings(t, aDB, orderRows)
	p.ok(a, rates, schemaDump)
	files := p.files()
	if n := strings.Count(files["shop/data/goose_db_version.jsonl"], "\n"); n != 4 || len(source) != 4 {
		t.Fatalf("the dump has %d rows of the journal, the database %d, want 4", n, len(source))
	}
	p.ok(a, rates, schemaDump)
	if again := p.files(); !maps.Equal(again, files) {
		t.Fatalf("a second dump of the same database differs:\n%v\n%v", again, files)
	}

	// A new database: the schema and the journal, nothing of modhouse.
	b, bDB := chtest.NewDatabase(t, p.env)
	var doc struct {
		OK      bool   `json:"ok"`
		Command string `json:"command"`
		Result  struct {
			Outcome string `json:"outcome"`
		} `json:"result"`
	}
	out := p.ok(b, rates, schemaInstall+" 2>/dev/null")
	if err := json.Unmarshal([]byte(out), &doc); err != nil || !doc.OK || doc.Result.Outcome != "installed" {
		t.Fatalf("schema install: %v %s", err, out)
	}
	same(t, "the journal", chtest.Strings(t, bDB, journalRows), source)
	same(t, "the catalog", chtest.Strings(t, bDB, catalog), sourceCatalog)
	p.diff(a, b)

	// The migrator finds its three migrations applied, then runs the two new ones.
	out = p.ok(b, rates, gooseUp)
	if !strings.Contains(out, "no migrations to run. current version: 3") {
		t.Errorf("goose on the new database:\n%s", out)
	}
	same(t, "the journal after a run with nothing to do", chtest.Strings(t, bDB, journalRows), source)
	same(t, "orders: migration 2 ran again", chtest.Strings(t, bDB, orderRows), nil)
	p.release(5)
	p.ok(b, rates, gooseUp)
	same(t, "orders after the tail", chtest.Strings(t, bDB, orderRows), []string{"(4,40,'paid')"})
	if n := chtest.Scalar[uint64](t, bDB, "SELECT sum(amount) FROM totals"); n != 40 {
		t.Errorf("the view of the bootstrapped schema wrote %d, want 40", n)
	}
	// A server that loads dictionaries at CREATE has loaded the empty table.
	if _, err := bDB.ExecContext(t.Context(), "SYSTEM RELOAD DICTIONARY orders_dict"); err != nil {
		t.Fatal(err)
	}
	if s := chtest.Scalar[string](t, bDB, "SELECT dictGet(orders_dict, 'status', toUInt64(4))"); s != "paid" {
		t.Errorf("the dictionary reads %q: not the new database", s)
	}

	// The same as all five from scratch.
	c, cDB := chtest.NewDatabase(t, p.env)
	p.ok(c, rates, gooseUp)
	p.diff(c, b)
	same(t, "the catalog against a full run", chtest.Strings(t, bDB, catalog), chtest.Strings(t, cDB, catalog))
	same(t, "the journal against a full run", chtest.Strings(t, bDB, journalFacts), chtest.Strings(t, cDB, journalFacts))

	// Another environment from the same files: its name, its values.
	d, dDB := chtest.NewDatabase(t, p.env)
	p.ok(d, otherRates, schemaInstall+" && "+gooseUp)
	ddl := strings.Join(chtest.Strings(t, dDB, catalog), "\n")
	if !strings.Contains(ddl, otherRates) || strings.Contains(ddl, rates) || strings.Contains(ddl, a.Database()) {
		t.Errorf("the second environment has values of the first:\n%s", ddl)
	}
	same(t, "the journal of the second environment", chtest.Strings(t, dDB, journalFacts),
		chtest.Strings(t, cDB, journalFacts))

	// All of it read the source only.
	same(t, "the journal of the source", chtest.Strings(t, aDB, journalRows), source)
	same(t, "the catalog of the source", chtest.Strings(t, aDB, catalog), sourceCatalog)
	same(t, "orders of the source", chtest.Strings(t, aDB, orderRows), sourceOrders)
}

// TestExternalMigratorRefused: when the bootstrap does not succeed the migrator is not
// started, and a database it left half done is not taken for an empty one.
func TestExternalMigratorRefused(t *testing.T) {
	t.Parallel()
	p := newGooseProject(t)
	const rates = "http://rates.example/a.csv"
	a, _ := chtest.NewDatabase(t, p.env)
	p.ok(a, rates, gooseUp)
	p.ok(a, rates, schemaDump)
	p.release(5)
	whole := p.files()
	const deploy = schemaInstall + " && " + gooseUp

	const data = "shop/data/goose_db_version.jsonl"
	for name, c := range map[string]struct {
		path, content, code string
		started             bool
	}{
		"a damaged file": {data, strings.Replace(whole[data], `"version_id":"3"`, `"version_id":"2"`, 1), "artifact_refused", false},
		"a missing file": {data, "", "artifact_refused", false},
		"a refused statement": {
			"shop/schema/orders_mv.sql", strings.ReplaceAll(whole["shop/schema/orders_mv.sql"], "amount", "missing"),
			"sql_failed", true,
		},
	} {
		p.write("modules/"+c.path, c.content)
		if c.content == "" {
			if err := os.Remove(filepath.Join(p.dir, "modules", c.path)); err != nil {
				t.Fatal(err)
			}
		}
		b, bDB := chtest.NewDatabase(t, p.env)
		out, err := p.sh(b, rates, deploy)
		if err == nil || !strings.Contains(out, `"code": "`+c.code+`"`) || strings.Contains(out, `"installed"`) {
			t.Errorf("%s: %v, want %s\n%s", name, err, c.code, out)
		}
		tables := chtest.Strings(t, bDB, "SELECT name FROM system.tables WHERE database = currentDatabase()")
		if c.started != (len(tables) > 0) {
			t.Errorf("%s: the database has %v", name, tables)
		}
		if slices.Contains(tables, "goose_db_version") &&
			chtest.Scalar[uint64](t, bDB, "SELECT count() FROM goose_db_version") != 0 {
			t.Errorf("%s: goose ran", name)
		}
		p.write("modules/"+c.path, whole[c.path])
		out, err = p.sh(b, rates, deploy)
		if refused := err != nil && strings.Contains(out, `"code": "target_not_empty"`); refused != c.started {
			t.Errorf("%s: the next bootstrap: %v\n%s", name, err, out)
		}
	}
}

// diff requires modhouse diff to find the two databases alike.
func (p *gooseProject) diff(a, b chtest.Env) {
	p.t.Helper()
	p.ok(b, "http://unused.example", `modhouse diff --source "`+a.DSN+`" --target "$DSN"`)
}

func same(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
