//go:build integration && corpus

package engine_test

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
	permanently := "" // a Replicated database refuses a plain DETACH (code 80)
	if env.IsReplicated() {
		permanently = " PERMANENTLY"
	}
	for _, name := range g.Names() {
		if o := g.Objects[name]; o.IsMV() && slices.ContainsFunc(o.FiresOn, isRoot) {
			execOK(t, control, "DETACH TABLE "+sqlfile.QuoteName(name)+permanently)
			detached = append(detached, name)
		}
	}
	f := &fixtures{g: g, types: make(map[string]bool), today: time.Now().UTC().Format(time.DateOnly) + " 00:00:00"}
	if os.Getenv("MODHOUSE_CORPUS_RANDOM_DATA") == "1" {
		f.seed = seed(t)
	}
	filled := 0
	for _, name := range g.Names() {
		if isRoot(name) && f.insert(t, dbs, name) {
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
		if chtest.Scalar[uint64](t, a, "SELECT count() FROM "+sqlfile.QuoteName(table)) > 0 {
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

// fixtures generates the rows of the roots. Every row takes one of dateAnchors as its
// slot: its dates are near that point of time and the other columns of the partition
// key take one of len(dateAnchors) generated values. Limiting partitions keeps
// inserts into replicated tables fast. Each write to a partition can create a part.
type fixtures struct {
	g     *ddl.Graph
	types map[string]bool // the types generateRandom can generate
	// seed is mixed into the seed of every table (the nightly run, MODHOUSE_CORPUS_RANDOM_DATA=1);
	// 0 takes the name of the table alone.
	seed uint64
	// today is the anchor of the rows a TTL keeps, the same for the whole run.
	today string
}

// dateAnchors are the points of time of the slots, aligned to 3 minutes (the narrowest
// partition of the corpus): the epoch, before 1970 (Date32 and DateTime64; the epoch
// for the others), a leap day, the end of a year (the 60 seconds of a slot cross into
// the next day, month and year), today (TODAY), the end of the range of DateTime.
var dateAnchors = []string{
	"1970-01-01 00:00:00", "1900-01-01 00:00:00", "2000-02-29 12:00:00", "2025-12-31 23:59:30", "TODAY",
	"2105-12-31 00:00:00",
}

// edgeSlots are the slots at the ends of the ranges of the types. A schema may refuse
// them (toUnixTimestamp of a date before 1970 overflows); their rows are inserted on
// their own, so that an MV that refuses them still gets the others.
var edgeSlots = []int{0, 1, 5}

// dateTypeRe is a column type of dates: the type of the dates and whether it is Nullable.
var dateTypeRe = regexp.MustCompile(`^(?:LowCardinality\()?(Nullable\()?(Date32|DateTime64|DateTime|Date)\b`)

// slotColumn is the generated column that picks the slot of a row.
const slotColumn = "_modhouse_slot"

// insert inserts the same generated rows into table of a and b (and the controls): the
// ordinary and DEFAULT columns of a type generateRandom supports (the others keep their
// defaults), dates by the slot of the row, the other columns of the partition key one
// of the values of the slots, the is_deleted column of a ReplacingMergeTree 0 or 1, a
// seed of the name of the table, two inserts of one thread (the blocks the MVs see are
// the same): the rows of the middle slots, then those of edgeSlots. An insert into a
// table with views is not atomic: the views before one that fails have written, and
// their order differs between the databases and changes on a restart (SERVER_FACTS.md);
// so an MV that cannot take the rows skips them (materialized_views_ignore_errors) and
// the others write in both. The setting does not hide a refusal of the table itself (a
// CHECK constraint, a value it cannot take: nothing is written): both databases must take
// the rows of the table or both refuse them. An MV that refuses them in one database only
// is not reported as such: the comparison of the data finds what it leaves different (its
// target), not the refusal, which goes unseen when nothing compared differs. An insert
// that exceeds the partition or part budget fails the test.
func (f *fixtures) insert(t *testing.T, dbs []*sql.DB, table string) bool {
	t.Helper()
	a, b := dbs[0], dbs[1]
	ctx := context.Background()
	h := fnv.New64a()
	h.Write([]byte(table))
	tableSeed := (h.Sum64() ^ f.seed) >> 1
	deleted := isDeletedColumn(t, a, table)
	var cols, exprs []string
	structure, generated := []string{slotColumn + " UInt8"}, []string{slotColumn}
	slot := fmt.Sprintf("%s %% %d + 1", slotColumn, len(dateAnchors))
	for _, c := range insertable(t, a, table) {
		if !f.generates(t, a, c.typ) {
			continue
		}
		name := sqlfile.QuoteName(c.name)
		cols = append(cols, name)
		switch m := dateTypeRe.FindStringSubmatch(c.typ); {
		case m != nil:
			offset := "UInt32"
			if m[1] != "" {
				offset = "Nullable(UInt32)"
			}
			structure, generated = append(structure, name+" "+offset), append(generated, name)
			exprs = append(exprs, fmt.Sprintf("CAST(toDateTime64(%s[%s], 3, 'UTC') + toIntervalMillisecond(%s %% 60000), %s)",
				f.anchors(m[2]), slot, name, sqlfile.QuoteString(c.typ)))
		case c.partition:
			values := fmt.Sprintf("(SELECT arrayMap(x -> x.1, groupArray(tuple(v))) FROM "+
				"(SELECT v FROM generateRandom(%s, %d, 10, 3) LIMIT %d))", sqlfile.QuoteString("v "+c.typ),
				tableSeed^uint64(len(cols)), len(dateAnchors))
			exprs = append(exprs, values+"["+slot+"]")
		default:
			structure, generated = append(structure, name+" "+c.typ), append(generated, name)
			e := name
			if c.name == deleted {
				e += " % 2"
			}
			exprs = append(exprs, e)
		}
	}
	if len(cols) == 0 {
		t.Logf("%s: no column generateRandom can fill", table)

		return false
	}
	edge := make([]string, len(edgeSlots))
	for i, e := range edgeSlots {
		edge[i] = strconv.Itoa(e)
	}
	inEdge := fmt.Sprintf("%s %% %d IN (%s)", slotColumn, len(dateAnchors), strings.Join(edge, ", "))
	run := func(rows, where string) bool {
		q := fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM (SELECT %s FROM generateRandom(%s, %d, 10, 3) LIMIT %d) "+
			"WHERE %s SETTINGS max_threads = 1, max_insert_threads = 1, max_partitions_per_insert_block = 0, "+
			"async_insert = 0, insert_deduplicate = 0, materialized_views_ignore_errors = 1",
			sqlfile.QuoteName(table), strings.Join(cols, ", "), strings.Join(exprs, ", "), strings.Join(generated, ", "),
			sqlfile.QuoteString(strings.Join(structure, ", ")), tableSeed, fixtureRows, where)
		_, errA := a.ExecContext(ctx, q)
		_, errB := b.ExecContext(ctx, q)
		for _, db := range dbs[2:] {
			_, _ = db.ExecContext(ctx, q) // a control: its outcome is compared, not its errors
		}
		switch {
		case errA != nil && errB != nil:
			t.Logf("%s: both databases refuse the rows of %s: %v", table, rows, errA)
		case errA != nil || errB != nil:
			t.Errorf("%s: the rows of %s are refused by one database only: schema's own tool: %v; "+
				"modhouse's fresh install: %v", table, rows, errA, errB)
		}

		return errA == nil
	}
	before := partsByPartition(t, a)
	ok := run("the middle slots", "NOT ("+inEdge+")")
	run(fmt.Sprintf("the edge slots %v", edgeSlots), inEdge)
	f.checkPartBudget(t, a, table, 2, before)

	return ok
}

// generates reports whether generateRandom generates the type.
func (f *fixtures) generates(t *testing.T, db *sql.DB, typ string) bool {
	t.Helper()
	ok, seen := f.types[typ]
	if !seen {
		_, err := db.ExecContext(context.Background(), "SELECT x FROM generateRandom("+
			sqlfile.QuoteString("x "+typ)+", 1, 10, 3) LIMIT 1 FORMAT Null")
		ok = err == nil
		f.types[typ] = ok
	}

	return ok
}

// anchors is the array of the slots for a type of dates: before 1970 only where the
// type has it.
func (f *fixtures) anchors(typ string) string {
	out := make([]string, len(dateAnchors))
	for i, v := range dateAnchors {
		switch {
		case v == "TODAY":
			v = f.today
		case strings.HasPrefix(v, "1900") && typ != "Date32" && typ != "DateTime64":
			v = dateAnchors[0]
		}
		out[i] = sqlfile.QuoteString(v)
	}

	return "[" + strings.Join(out, ", ") + "]"
}

// writeFanout counts distinct tables and writes from the root. A write into a
// shared MV target contributes to its own fanout for each path that reaches it.
func (f *fixtures) writeFanout(t *testing.T, root string) (int, int) {
	t.Helper()
	next := make(map[string][]string)
	for name, view := range f.g.Objects {
		if !view.IsMV() {
			continue
		}
		targets := view.WritesInto()
		if len(targets) == 0 {
			targets = []string{name} // the MV's inner table
		}
		for _, source := range view.FiresOn {
			next[source] = append(next[source], targets...)
		}
	}

	tables := make(map[string]bool)
	path := make(map[string]bool)
	var visit func(string) int
	visit = func(table string) int {
		if path[table] {
			t.Fatalf("materialized view write cycle from %s reaches %s again", root, table)
		}
		path[table], tables[table] = true, true
		writes := 1
		for _, target := range next[table] {
			writes += visit(target)
		}
		delete(path, table)

		return writes
	}
	writes := visit(root)

	return len(tables), writes
}

type fixturePartition struct {
	table, id string
}

// partsByPartition includes active and inactive parts. Merges are stopped during
// the data comparison, so an increase in a partition's part count means a write.
func partsByPartition(t *testing.T, db *sql.DB) map[fixturePartition]int {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "SELECT table, partition_id, count() FROM system.parts "+
		"WHERE database = currentDatabase() GROUP BY table, partition_id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := make(map[fixturePartition]int)
	for rows.Next() {
		var p fixturePartition
		var count uint64
		if err := rows.Scan(&p.table, &p.id, &count); err != nil {
			t.Fatal(err)
		}
		counts[p] = int(count)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return counts
}

// checkPartBudget fails the test when the inserts into table wrote to more partitions
// than its slots can reach or more parts than inserts can write: the inserts split the
// slots of one (fixtures.insert), so the partitions are those of one insert, and a
// partition both write into (a target partitioned by other columns) takes a part of each.
func (f *fixtures) checkPartBudget(t *testing.T, db *sql.DB, table string, inserts int, before map[fixturePartition]int) {
	t.Helper()
	partitions, parts := 0, 0
	for p, count := range partsByPartition(t, db) {
		if added := count - before[p]; added > 0 {
			partitions++
			parts += added
		}
	}
	tables, writes := f.writeFanout(t, table)
	// The slot at the end of a year can cross a partition boundary.
	slots := len(dateAnchors) + 1
	if maxPartitions := slots * tables; partitions > maxPartitions {
		t.Errorf("%s: wrote to %d table partitions, more than %d across %d tables", table, partitions, maxPartitions, tables)
	}
	if maxParts := inserts * slots * writes; parts > maxParts {
		t.Errorf("%s: wrote %d parts, more than %d across %d write paths", table, parts, maxParts, writes)
	}
}

// column is a column the fixtures fill.
type column struct {
	name, typ string
	partition bool // in the partition key
}

// insertable returns the ordinary and DEFAULT columns of table.
func insertable(t *testing.T, db *sql.DB, table string) []column {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "SELECT name, type, is_in_partition_key FROM system.columns "+
		"WHERE database = currentDatabase() AND table = ? AND default_kind IN ('', 'DEFAULT') ORDER BY position", table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []column
	for rows.Next() {
		var (
			c    column
			part uint8
		)
		if err := rows.Scan(&c.name, &c.typ, &part); err != nil {
			t.Fatal(err)
		}
		c.partition = part == 1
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

// fixturesIndependentOfViewOrder (a subtest of TestCorpus): two databases whose views on
// the root were created in another order (the schema's own tool and a fresh install do
// not create them in one order, and a restart of the server changes it) hold the same
// data after fixtures.insert, whatever the views refuse: an insert into a table with
// views is not atomic, the views before the one that fails write. bad refuses every row
// (a cast), edge only the rows of the edge slots (toUnixTimestamp of a date of 1900
// overflows): the root keeps every row once, good every row, bad none, edge exactly the
// rows of the middle slots, once each.
func fixturesIndependentOfViewOrder(t *testing.T, env chtest.Env) {
	t.Helper()
	good := env.SQL("CREATE MATERIALIZED VIEW good_mv@on TO good AS SELECT id, s FROM src")
	bad := env.SQL("CREATE MATERIALIZED VIEW bad_mv@on TO bad AS SELECT CAST(s, 'UInt64') AS n FROM src")
	edge := env.SQL("CREATE MATERIALIZED VIEW edge_mv@on TO edge AS SELECT id, toUnixTimestamp(d) AS ts FROM src")
	open := func(views ...string) *sql.DB {
		db := chtest.Database(t, env)
		for _, q := range append([]string{
			env.SQL("CREATE TABLE src@on (id UInt64, s String, d DateTime64(3, 'UTC')) ENGINE = @replicated(src) ORDER BY id"),
			env.SQL("CREATE TABLE good@on (id UInt64, s String) ENGINE = @replicated(good) ORDER BY id"),
			env.SQL("CREATE TABLE bad@on (n UInt64) ENGINE = @replicated(bad) ORDER BY n"),
			env.SQL("CREATE TABLE edge@on (id UInt64, ts UInt32) ENGINE = @replicated(edge) ORDER BY id"),
		}, views...) {
			execOK(t, db, q)
		}

		return db
	}
	a, b := open(good, bad, edge), open(edge, bad, good)
	g, err := ddl.ReadGraph(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixtures{g: g, types: make(map[string]bool), today: time.Now().UTC().Format(time.DateOnly) + " 00:00:00"}
	if !f.insert(t, []*sql.DB{a, b}, "src") {
		t.Error("src refused")
	}
	if d := dataDiff(t, a, b, []string{"src", "good", "bad", "edge"}); d != "" {
		t.Errorf("the order of the views changes the data:\n%s", d)
	}
	middle := chtest.Scalar[uint64](t, a, "SELECT count() FROM src WHERE d BETWEEN '1971-01-01' AND '2100-01-01'")
	for q, want := range map[string]uint64{
		"SELECT count() FROM src":        fixtureRows,
		"SELECT uniqExact(id) FROM src":  fixtureRows,
		"SELECT count() FROM good":       fixtureRows,
		"SELECT count() FROM bad":        0,
		"SELECT count() FROM edge":       middle,
		"SELECT uniqExact(id) FROM edge": middle,
		"SELECT count() FROM edge WHERE id NOT IN (SELECT id FROM src WHERE d BETWEEN '1971-01-01' AND '2100-01-01')": 0,
	} {
		if n := chtest.Scalar[uint64](t, a, q); n != want {
			t.Errorf("%s: %d, want %d", q, n, want)
		}
	}
	if middle == 0 || middle == fixtureRows {
		t.Errorf("%d of %d rows in the middle slots: the case does not split the rows", middle, fixtureRows)
	}
}
