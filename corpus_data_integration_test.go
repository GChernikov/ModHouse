//go:build integration && corpus

package modhouse_test

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The data step of the corpus (docs/ROADMAP.md, H13b): the database of a schema's own
// tool (A) and modhouse's fresh install (B) get the same generated rows and must then hold
// the same data in every table. Equal DDL should make it so; this is the check of that
// claim that does not go through the comparison of DDL.

// fixtureRows is the number of rows generated per root table.
const fixtureRows = 500

// corpusDataDiffs are the differences of data a schema of the corpus is known to have,
// by schema and table, with the reason. Empty is the aim.
var corpusDataDiffs = map[string]map[string]string{
	"plausible": {"schema_migrations": "the dump inserts the journal of Plausible's own migrator; a fresh install " +
		"runs no INSERT of a migration"},
}

// sameData inserts the same rows into the roots of a and b (the tables nothing writes
// into), brings the derived objects up to date and compares every object that holds
// data. control is another fresh install whose views on the roots are detached: it gets
// the same rows and must differ from a, or the comparison could not fail.
func sameData(t *testing.T, env chtest.Env, schema string, a, b, control *sql.DB) {
	t.Helper()
	ctx := context.Background()
	g, err := ddl.ReadGraph(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	dbs := []*sql.DB{a, b, control}
	for _, db := range dbs {
		stopMerges(t, env, db, g)
	}
	written := make(map[string]bool)
	for _, o := range g.Objects {
		for _, w := range o.WritesInto() {
			written[w] = true
		}
	}
	isRoot := func(name string) bool { return storesInserts(g.Objects[name].Engine) && !written[name] }
	var detached []string
	for _, name := range g.Names() {
		if o := g.Objects[name]; o.IsMV() && slices.ContainsFunc(o.FiresOn, isRoot) {
			execOK(t, control, "DETACH TABLE "+sqlfile.QuoteName(name))
			detached = append(detached, name)
		}
	}
	types := make(map[string]bool)
	filled := 0
	for _, name := range g.Names() {
		if isRoot(name) && insertFixtures(t, dbs, name, types) {
			filled++
		}
	}
	for _, db := range dbs {
		refreshDerived(t, db, g)
	}
	var tables []string
	for _, name := range g.Names() {
		if holdsData(g.Objects[name]) {
			tables = append(tables, name)
		}
	}
	known := corpusDataDiffs[schema]
	nonEmpty, controlDiffers := 0, false
	for _, table := range tables {
		if count(t, a, sqlfile.QuoteName(table)) > 0 {
			nonEmpty++
		}
		if len(detached) > 0 && !controlDiffers {
			controlDiffers = dataDiff(t, a, control, []string{table}) != ""
		}
		d := dataDiff(t, a, b, []string{table})
		switch why, ok := known[table]; {
		case d != "" && ok:
			t.Logf("known difference of %s (%s):\n%s", table, why, d)
		case d != "":
			t.Errorf("the database of the schema's own tool and modhouse's fresh install hold different data:\n%s", d)
		case ok:
			t.Errorf("%s is listed as a known difference (%s) but holds the same data", table, why)
		}
	}
	t.Logf("data: %d roots filled, %d objects compared, %d of them with rows", filled, len(tables), nonEmpty)
	switch {
	case len(detached) == 0:
		t.Log("data control: no view fires on a root")
	case !controlDiffers:
		t.Errorf("data control: with %s detached the data is the same, so the comparison cannot fail",
			strings.Join(detached, ", "))
	}
}

// storesInserts reports whether a table of the engine keeps what is inserted into it and
// is filled here: not a view, a dictionary, a stream (no broker), nor a table that
// forwards (Distributed, Buffer: its destination is filled itself).
func storesInserts(engine string) bool {
	return strings.HasSuffix(engine, "MergeTree") || slices.Contains([]string{"Memory", "Log", "TinyLog", "StripeLog"}, engine)
}

// holdsData reports whether the data of an object is compared: tables that store, the
// views of an MV without TO (its inner table), dictionaries.
func holdsData(o *ddl.Object) bool {
	switch {
	case o.IsDictionary():
		return true
	case o.IsMV() || o.IsRMV():
		return len(o.WritesInto()) == 0
	default:
		return storesInserts(o.Engine)
	}
}

// stopMerges stops the merges and TTL merges of every table of db: the rows of a merge
// depend on when it runs (TTL deletes, the generated dates are anywhere in the range);
// FINAL merges at read time. On a cluster on every replica: the replica that assigns a
// merge (a TTL drop of a part) may be the other one, and the drop replicates.
func stopMerges(t *testing.T, env chtest.Env, db *sql.DB, g *ddl.Graph) {
	t.Helper()
	on := ""
	if env.IsCluster() {
		on = "ON CLUSTER '{cluster}' " + sqlfile.QuoteName(dbName(t, db)) + "."
	}
	for _, name := range g.Names() {
		if !strings.HasSuffix(g.Objects[name].Engine, "MergeTree") {
			continue
		}
		execOK(t, db, "SYSTEM STOP MERGES "+on+sqlfile.QuoteName(name))
		execOK(t, db, "SYSTEM STOP TTL MERGES "+on+sqlfile.QuoteName(name))
	}
}

// insertFixtures inserts the same generated rows into table of a and b: the ordinary and
// DEFAULT columns of a type generateRandom supports (the others keep their defaults), the
// is_deleted column of a ReplacingMergeTree 0 or 1, a seed of the name of the table, one
// insert of one thread (the blocks the MVs see are the same). Both databases must take
// the rows or both refuse them (a CHECK constraint, an MV that cannot cast them: the rows
// written before the refusal stay in both).
func insertFixtures(t *testing.T, dbs []*sql.DB, table string, types map[string]bool) bool {
	t.Helper()
	a, b := dbs[0], dbs[1]
	ctx := context.Background()
	deleted := isDeletedColumn(t, a, table)
	var cols, structure, exprs []string
	for _, c := range insertable(t, a, table) {
		name, typ := c[0], c[1]
		ok, seen := types[typ]
		if !seen {
			_, err := a.ExecContext(ctx, "SELECT x FROM generateRandom("+sqlfile.QuoteString("x "+typ)+", 1, 10, 3) "+
				"LIMIT 1 FORMAT Null")
			ok, types[typ] = err == nil, err == nil
		}
		if ok {
			cols = append(cols, sqlfile.QuoteName(name))
			structure = append(structure, sqlfile.QuoteName(name)+" "+typ)
			e := sqlfile.QuoteName(name)
			if name == deleted {
				e += " % 2"
			}
			exprs = append(exprs, e)
		}
	}
	if len(cols) == 0 {
		t.Logf("%s: no column generateRandom can fill", table)

		return false
	}
	h := fnv.New64a()
	h.Write([]byte(table))
	q := fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM generateRandom(%s, %d, 10, 3) LIMIT %d "+
		"SETTINGS max_insert_threads = 1, max_partitions_per_insert_block = 0, async_insert = 0", sqlfile.QuoteName(table),
		strings.Join(cols, ", "), strings.Join(exprs, ", "), sqlfile.QuoteString(strings.Join(structure, ", ")),
		h.Sum64()>>1, fixtureRows)
	_, errA := a.ExecContext(ctx, q)
	_, errB := b.ExecContext(ctx, q)
	for _, db := range dbs[2:] {
		_, _ = db.ExecContext(ctx, q) // a control: its outcome is compared, not its errors
	}
	switch {
	case errA != nil && errB != nil:
		t.Logf("%s: both databases refuse the generated rows: %v", table, errA)
	case errA != nil || errB != nil:
		t.Errorf("%s: the generated rows are refused by one database only: schema's own tool: %v; "+
			"modhouse's fresh install: %v", table, errA, errB)
	}

	return errA == nil
}

// insertable returns the name and type of the ordinary and DEFAULT columns of table.
func insertable(t *testing.T, db *sql.DB, table string) [][2]string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "SELECT name, type FROM system.columns "+
		"WHERE database = currentDatabase() AND table = ? AND default_kind IN ('', 'DEFAULT') ORDER BY position", table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var c [2]string
		if err := rows.Scan(&c[0], &c[1]); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return out
}

// isDeletedColumn returns the is_deleted column of a ReplacingMergeTree table (its
// second argument after the replication path and replica), "" for another table.
func isDeletedColumn(t *testing.T, db *sql.DB, table string) string {
	t.Helper()
	var full string
	if err := db.QueryRowContext(context.Background(), "SELECT engine_full FROM system.tables "+
		"WHERE database = currentDatabase() AND name = ?", table).Scan(&full); err != nil {
		t.Fatal(err)
	}
	m := replacingArgsRe.FindStringSubmatch(full)
	if m == nil {
		return ""
	}
	var args []string
	for a := range strings.SplitSeq(m[1], ",") {
		if a = strings.TrimSpace(a); a != "" && !strings.HasPrefix(a, "'") {
			args = append(args, a)
		}
	}
	if len(args) != 2 {
		return ""
	}

	return strings.Trim(args[1], "`")
}

var replacingArgsRe = regexp.MustCompile(`ReplacingMergeTree\(([^)]*)\)`)

// refreshDerived reloads the dictionaries of db and refreshes its RMVs, then reloads the
// dictionaries again (an RMV may read a dictionary, a dictionary an RMV's target).
func refreshDerived(t *testing.T, db *sql.DB, g *ddl.Graph) {
	t.Helper()
	reload := func() {
		for _, name := range g.Names() {
			if g.Objects[name].IsDictionary() {
				execOK(t, db, "SYSTEM RELOAD DICTIONARY "+sqlfile.QuoteName(name))
			}
		}
	}
	reload()
	for _, name := range g.Names() {
		if g.Objects[name].IsRMV() {
			execOK(t, db, "SYSTEM REFRESH VIEW "+sqlfile.QuoteName(name))
			execOK(t, db, "SYSTEM WAIT VIEW "+sqlfile.QuoteName(name))
		}
	}
	reload()
}

// cut returns the number of migrations of the base of the consistency check from the
// middle of a history of n (H13b): half of them, or with MODHOUSE_CORPUS_RANDOM_CUT=1 (the
// nightly run) a random number from 1 to n-1, repeated with the logged MODHOUSE_TEST_SEED.
func cut(t *testing.T, n int) int {
	t.Helper()
	if os.Getenv("MODHOUSE_CORPUS_RANDOM_CUT") != "1" {
		return n / 2
	}

	return 1 + int(seed(t)%uint64(n-1))
}
