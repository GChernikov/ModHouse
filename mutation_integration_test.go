//go:build integration

package modhouse_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"math/rand/v2"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"unicode"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Mutation tests on the source (docs/ROADMAP.md, H9): the same schema written or
// installed differently gives the same schema.lock.

// seed returns the random seed of a mutation test: MODHOUSE_TEST_SEED, or a new one,
// logged to reproduce a failure.
func seed(t *testing.T) uint64 {
	t.Helper()
	s, err := strconv.ParseUint(os.Getenv("MODHOUSE_TEST_SEED"), 10, 64)
	if err != nil {
		s = rand.Uint64()
	}
	t.Logf("MODHOUSE_TEST_SEED=%d", s)

	return s
}

var placeholderRe = regexp.MustCompile(`\$\{[A-Z][A-Z0-9_]*\}`)

// mutateCase returns fsys with the words of every SQL file in random case where the
// server's formatter does not see the difference (keywords; not identifiers, functions
// or types, which are case-sensitive): formatQuery of the statement, placeholders
// replaced by a word, is the same with each changed word and with all of them.
func mutateCase(t *testing.T, db *sql.DB, fsys fstest.MapFS, rnd *rand.Rand) (fstest.MapFS, int) {
	t.Helper()
	ctx := context.Background()
	// format returns formatQuery of src, "" when the server does not parse it (a word
	// in another case that is not a keyword, e.g. tUPLe(a UInt8)).
	format := func(src string) string {
		var out string
		if err := db.QueryRowContext(ctx, "SELECT formatQuery(?)", placeholderRe.ReplaceAllString(src, "x_var")).
			Scan(&out); err != nil {
			return ""
		}

		return out
	}
	out := fstest.MapFS{}
	changed := 0
	for p, f := range fsys {
		out[p] = f
		if !strings.HasSuffix(p, ".sql") || !strings.Contains(p, "/schema/") {
			continue
		}
		src := string(f.Data)
		want := format(src)
		if want == "" {
			t.Fatalf("formatQuery fails on %s", p)
		}
		inPlaceholder := make([]bool, len(src))
		for _, m := range placeholderRe.FindAllStringIndex(src, -1) {
			for i := m[0]; i < m[1]; i++ {
				inPlaceholder[i] = true
			}
		}
		var b strings.Builder
		prev := 0
		for _, tok := range sqlfile.Lex(src) {
			if tok.Kind != sqlfile.Word || inPlaceholder[tok.Off] {
				continue
			}
			w := randomCase(tok.Text, rnd)
			if w == tok.Text || format(src[:tok.Off]+w+src[tok.End:]) != want {
				continue
			}
			b.WriteString(src[prev:tok.Off])
			b.WriteString(w)
			prev = tok.End
			changed++
		}
		b.WriteString(src[prev:])
		if format(b.String()) != want {
			t.Fatalf("%s: the words in random case together change the statement:\n%s", p, b.String())
		}
		out[p] = file(b.String())
	}

	return out, changed
}

// randomCase changes the case of each letter of w with probability 1/2.
func randomCase(w string, rnd *rand.Rand) string {
	r := []rune(w)
	for i, c := range r {
		if rnd.IntN(2) == 0 {
			if unicode.IsUpper(c) {
				r[i] = unicode.ToLower(c)
			} else {
				r[i] = unicode.ToUpper(c)
			}
		}
	}

	return string(r)
}

// lockOf runs schema refresh of module z in a new scratch database.
func lockOf(t *testing.T, env chtest.Env, fsys fstest.MapFS) *modhouse.Dump {
	t.Helper()
	d, err := one(shopEngine(t, env, chtest.Database(t, env), fsys).RefreshSchemas(context.Background(), nil, "z"))
	if err != nil {
		t.Fatal(err)
	}

	return d
}

func sameLock(t *testing.T, got, want *modhouse.Dump) {
	t.Helper()
	for name, w := range want.Lock.Objects {
		if g := got.Lock.Objects[name]; !reflect.DeepEqual(g, w) {
			t.Errorf("schema.lock entry of %s:\n got %+v\nwant %+v", name, g, w)
		}
	}
	if len(got.Lock.Objects) != len(want.Lock.Objects) {
		t.Errorf("%d objects in schema.lock, want %d", len(got.Lock.Objects), len(want.Lock.Objects))
	}
}

// Keywords in random case (IF NOT EXISTS, ON CLUSTER, ENGINE, AS, SOURCE, …): the
// files validate, refresh writes the same schema.lock, install takes its order from it
// and adopt accepts it.
func TestMutatedKeywordCase(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	rnd := rand.New(rand.NewPCG(seed(t), 0))
	fsys := zooFS(env)
	want := lockOf(t, env, fsys)

	mutated, changed := mutateCase(t, chtest.Open(t, env), fsys, rnd)
	t.Logf("%d words in another case", changed)
	if changed < 50 {
		t.Fatalf("only %d words changed", changed)
	}
	sameLock(t, lockOf(t, env, mutated), want)

	mutated["z/schema.lock"] = file(string(want.Lock.Marshal()))
	db := chtest.Database(t, env)
	eng := shopEngine(t, env, db, mutated)
	if _, err := eng.Install(context.Background()); err != nil {
		t.Fatalf("install of the mutated files with the lock: %v", err)
	}
	if err := eng.CheckSchemaLock(context.Background()); err != nil {
		t.Fatalf("adopt check of the mutated files: %v", err)
	}
}

// A database named like a table, a column, a table alias, a literal of the schema or a
// keyword: the lock written in a scratch database is accepted there (adopt), and dump
// of it writes the files it writes of a database with a random name (a.id of the alias
// a is kept: id is not an object of the database).
func TestDatabaseNamedLikeSchemaWords(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() {
		t.Skip("the name of the database does not depend on the topology (single topology; cluster DDL is slow)")
	}
	fsys := zooFS(env)
	fsys["z/schema/v_alias.sql"] = file("CREATE OR REPLACE VIEW v_alias AS SELECT a.id, a.s FROM types AS a")
	want := lockOf(t, env, fsys)
	locked := withDump(fsys, want)
	dump := func(t *testing.T, db *sql.DB) map[string]string {
		t.Helper()
		ctx := context.Background()
		eng := shopEngine(t, env, db, locked)
		if _, err := eng.Install(ctx); err != nil {
			t.Fatalf("install: %v", err)
		}
		if err := eng.CheckSchemaLock(ctx); err != nil {
			t.Fatalf("adopt check: %v", err)
		}
		d, err := eng.Dump(ctx, "z")
		if err != nil {
			t.Fatalf("dump: %v", err)
		}
		out := make(map[string]string)
		for _, f := range d.Files {
			out[f.Path] = string(f.Content)
		}

		return out
	}
	ref := dump(t, chtest.Database(t, env))
	// types and out: tables; id, s: columns; a: a table alias; zoo: the Kafka topic and
	// group; order, select: keywords.
	for _, name := range []string{"types", "out", "id", "s", "a", "zoo", "order", "select"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, db := chtest.NamedDatabase(t, env, name)
			for p, got := range dump(t, db) {
				if got != ref[p] {
					t.Errorf("dump of %s:\n%s\nwant\n%s", p, got, ref[p])
				}
			}
		})
	}
}

// Values of a variable: empty, equal to a column, with a quote and a backslash, inside
// a literal and inside a literal of a dictionary query. Refresh writes the same files
// and lock for each, install and adopt accept them, and the server stores the value.
// A value equal to the value of another variable of the object does not tell which
// placeholder the lock gets: refused.
func TestVarValues(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() {
		t.Skip("the values of variables do not depend on the topology (single topology; cluster DDL is slow)")
	}
	ctx := context.Background()
	on := ""
	if env.IsCluster() {
		on = " ON CLUSTER '{cluster}'"
	}
	fsys := zooFS(env)
	fsys["z/schema/v_mark.sql"] = file("CREATE OR REPLACE VIEW v_mark" + on + " AS SELECT id FROM types " +
		"WHERE s != '${MARK}' AND s != '${OTHER}'")
	fsys["z/schema/dict_mark.sql"] = file("CREATE DICTIONARY IF NOT EXISTS dict_mark" + on + " (id UInt64, s String) " +
		"PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${CH_PASSWORD}' " +
		"QUERY 'SELECT id, s FROM ${CH_DB}.types WHERE s != \\'${MARK}\\'')) LIFETIME(0) LAYOUT(HASHED())")
	engine := func(db *sql.DB, fsys fstest.MapFS, mark string) *modhouse.Engine {
		return shopEngine(t, env, db, fsys, modhouse.WithVars(modhouse.Vars{
			"CH_DB": dbName(t, db), "CH_PASSWORD": "modhouse", "KAFKA_BROKERS": "kafka:9092", "MARK": mark, "OTHER": "x",
		}))
	}
	var first *modhouse.Dump
	_, err := one(engine(chtest.Database(t, env), fsys, "x").RefreshSchemas(ctx, nil, "z"))
	var pe *modhouse.ProvenanceError
	if !errors.As(err, &pe) || len(pe.Problems) != 1 || pe.Problems[0].Object != "v_mark" {
		t.Fatalf("MARK equal to OTHER: want a ProvenanceError of v_mark, got %v", err)
	}
	for _, mark := range []string{"", "s", `it's \ ok`, `''\'`} {
		d, err := one(engine(chtest.Database(t, env), fsys, mark).RefreshSchemas(ctx, nil, "z"))
		if err != nil {
			t.Fatalf("refresh with MARK=%q: %v", mark, err)
		}
		if first == nil {
			first = d
		} else {
			sameLock(t, d, first)
			for i, f := range d.Files {
				if !bytes.Equal(f.Content, first.Files[i].Content) {
					t.Errorf("MARK=%q: %s:\n%s\nwant\n%s", mark, f.Path, f.Content, first.Files[i].Content)
				}
			}
		}

		db := chtest.Database(t, env)
		eng := engine(db, withDump(fsys, first), mark)
		if _, err := eng.Install(ctx); err != nil {
			t.Fatalf("install with MARK=%q: %v", mark, err)
		}
		if err := eng.CheckSchemaLock(ctx); err != nil {
			t.Errorf("adopt check with MARK=%q: %v", mark, err)
		}
		var n uint64
		if err := db.QueryRowContext(ctx, "SELECT count() FROM v_mark").Scan(&n); err != nil {
			t.Fatalf("MARK=%q: %v", mark, err)
		}
		var as string // the quoting of names is the profile's (config eager: "s")
		if err := db.QueryRowContext(ctx, "SELECT as_select FROM system.tables WHERE database = currentDatabase() "+
			"AND name = 'v_mark'").Scan(&as); err != nil || !strings.Contains(as, "!= '"+
			strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(mark)+"'") {
			t.Errorf("MARK=%q: v_mark stores %s %v", mark, as, err)
		}
	}
	for _, f := range first.Files {
		if f.Path == "v_mark.sql" && !strings.Contains(string(f.Content), "'${MARK}'") {
			t.Errorf("v_mark.sql:\n%s", f.Content)
		}
		if f.Path == "dict_mark.sql" && !strings.Contains(string(f.Content), `\'${MARK}\'`) {
			t.Errorf("dict_mark.sql:\n%s", f.Content)
		}
	}
}
