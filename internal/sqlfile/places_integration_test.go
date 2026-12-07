//go:build integration

package sqlfile_test

import (
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// marker is the literal whose place the server and the lexer must agree on.
const marker = "modhouse_marker"

// TestPlacesAgreeWithTheServer: the part of a statement where the lexer finds a literal
// (sqlfile.Places) is the part the parser of the server puts it in (EXPLAIN AST): the
// n-th argument of the engine, the TTL, the SOURCE of a dictionary, a column, a query,
// on every version of the matrix (docs/research/GUESSES.md). The server hides the
// settings of a statement (EXPLAIN AST prints an empty Set), so a setting is checked by
// the lexer alone (TestPlaces).
func TestPlacesAgreeWithTheServer(t *testing.T) {
	env := chtest.LoadEnv(t)
	db := chtest.Open(t, env)
	m := "'" + marker + "'"
	for _, c := range []struct {
		sql, server, lexer string
	}{
		{
			"CREATE TABLE t (id UInt64) ENGINE = Distributed(" + m + ", currentDatabase(), 'src', rand())",
			"engine.0", "engine.0",
		},
		{"CREATE TABLE t (id UInt64) ENGINE = Distributed('c', 'db', " + m + ")", "engine.2", ""},
		{"CREATE TABLE t (id UInt64) ENGINE = MySQL('h:3306', 'db', 't', " + m + ", 'pw')", "engine.3", "engine.3"},
		// Some releases and configurations hide a password even in EXPLAIN AST (26.8), others
		// do not (25.5, config eager).
		{"CREATE TABLE t (id UInt64) ENGINE = MySQL('h:3306', 'db', 't', 'u', " + m + ")", "engine.4|hidden", "engine.4"},
		{
			"CREATE TABLE t (id UInt64) ENGINE = ReplicatedMergeTree(" + m + ", '{replica}') ORDER BY id",
			"engine.0", "engine.0",
		},
		{"CREATE TABLE t (d Date, s String) ENGINE = MergeTree ORDER BY d TTL d + INTERVAL 1 DAY DELETE WHERE s = " + m +
			" SETTINGS index_granularity = 8192", "ttl", "ttl"},
		{"CREATE TABLE t (d Date, c String DEFAULT " + m + ") ENGINE = MergeTree ORDER BY d", "column", ""},
		{
			"CREATE TABLE t (d Date TTL d + toIntervalDay(length(" + m + "))) ENGINE = MergeTree ORDER BY d",
			"column", "",
		},
		{"CREATE TABLE t (d Date) ENGINE = MergeTree ORDER BY d COMMENT " + m, "other", ""},
		{"CREATE TABLE t ENGINE = MergeTree ORDER BY id AS SELECT 1 AS id, " + m + " AS s", "select", ""},
		{"CREATE VIEW v AS SELECT " + m + " AS s", "select", ""},
		{"CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST " + m + " USER 'u' TABLE 't')) " +
			"LIFETIME(0) LAYOUT(FLAT())", "source", "source.host"},
		{"CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'u' TABLE " + m + ")) " +
			"LIFETIME(0) LAYOUT(FLAT())", "source", ""},
		{"ALTER TABLE t MODIFY TTL d + INTERVAL 1 DAY DELETE WHERE s = " + m, "ttl", "ttl"},
		{"ALTER TABLE t MODIFY COLUMN c String DEFAULT " + m, "column", ""},
		{
			"CREATE TABLE k (s String) ENGINE = Kafka SETTINGS kafka_broker_list = " + m, "hidden",
			"setting.kafka_broker_list",
		},
	} {
		if got := serverPlace(t, db, c.sql); !slices.Contains(strings.Split(c.server, "|"), got) {
			t.Errorf("the server puts the literal in %s, want %s: %s", got, c.server, c.sql)
		}
		if got := lexerPlace(t,c.sql); got != c.lexer {
			t.Errorf("the lexer finds the literal in %q, want %q: %s", got, c.lexer, c.sql)
		}
	}
}

// lexerPlace returns the address of the place of the marker, "" when it is in none.
func lexerPlace(t *testing.T,src string) string {
	t.Helper()
	at := strings.Index(src, "'"+marker+"'")
	in,err:=sqlfile.InspectAST(sqlfile.Statements(src)[0],src)
	if err!=nil{t.Fatal(err)}
	for _, p := range in.Places {
		if at >= p.Off && at < p.End {
			return p.Address
		}
	}

	return ""
}

// serverPlace returns the part of the statement where EXPLAIN AST puts the marker: the
// first of its ancestors that tells (ttl, column, select, source, engine.<n>), other,
// hidden when the server prints no such literal.
func serverPlace(t *testing.T, db *sql.DB, src string) string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "EXPLAIN AST "+src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	defer func() { _ = rows.Close() }()
	var lines []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, l)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }
	at := -1
	for i, l := range lines {
		if strings.Contains(l, marker) {
			at = i
		}
	}
	if at < 0 {
		return "hidden"
	}
	// The ancestors, nearest first, with the index of the line of each.
	var path []int
	for i, depth := at-1, indent(lines[at]); i >= 0; i-- {
		if d := indent(lines[i]); d < depth {
			path, depth = append(path, i), d
		}
	}
	node := func(i int) string { return strings.TrimSpace(lines[i]) }
	for n, i := range path {
		switch name := node(i); {
		case strings.HasPrefix(name, "TTLElement"):
			return "ttl"
		case strings.HasPrefix(name, "ColumnDeclaration"):
			return "column"
		case strings.HasPrefix(name, "SelectQuery"):
			return "select"
		case strings.HasPrefix(name, "FunctionWithKeyValueArguments"):
			return "source"
		case n == 0 && strings.HasPrefix(name, "ExpressionList") && len(path) > 2 &&
			strings.HasPrefix(node(path[1]), "Function ") && strings.HasPrefix(node(path[2]), "Storage definition"):
			arg := 0
			for j := i + 1; j < at; j++ {
				if indent(lines[j]) == indent(lines[at]) {
					arg++
				}
			}

			return "engine." + strconv.Itoa(arg)
		}
	}

	return "other"
}

// TestEngineArgs: the arguments of an engine that sqlfile takes as the resources of an
// environment (sqlfile.EngineArgs) are those the server documents under such a name
// (system.table_engines.syntax, 26.8+): a cluster, an address, a user, a password, a
// Keeper path, a replica; never a database, a table or a format. An engine documented by
// its settings only (Kafka) is checked by TestPlaces.
func TestEngineArgs(t *testing.T) {
	env := chtest.LoadEnv(t)
	db := chtest.Open(t, env)
	role := regexp.MustCompile(`(?i)cluster|url|uri|host|user|password|secret|access_key|path|replica`)
	for _, engine := range append(sqlfile.Engines(), "ReplicatedMergeTree") {
		var syntax string
		err := db.QueryRowContext(t.Context(), "SELECT syntax FROM system.table_engines WHERE name = ?", engine).
			Scan(&syntax)
		switch {
		case err != nil && strings.Contains(err.Error(), "syntax"):
			t.Skipf("system.table_engines has no syntax on this version: %v", err)
		case errors.Is(err, sql.ErrNoRows) || err == nil && syntax == "":
			t.Logf("%s: not documented by this server", engine)

			continue
		case err != nil:
			t.Fatal(err)
		}
		args := documentedArgs(syntax, engine)
		if len(args) == 0 {
			t.Logf("%s: documented without positional arguments: %s", engine, syntax)

			continue
		}
		for _, n := range sqlfile.EngineArgs(engine) {
			if n >= len(args) || !role.MatchString(args[n]) {
				t.Errorf("%s: argument %d is no resource of an environment in %s", engine, n, syntax)
			}
		}
	}
}

// documentedArgs returns the names of the arguments of `ENGINE = Name(args)` in the
// syntax the server documents, optional brackets dropped.
func documentedArgs(syntax, engine string) []string {
	open := strings.Index(syntax, engine+"(")
	if open < 0 {
		return nil
	}
	rest := syntax[open+len(engine)+1:]
	depth, end := 1, -1
	for i, r := range rest {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 {
			end = i

			break
		}
	}
	if end <= 0 {
		return nil
	}
	body := strings.NewReplacer("[", "", "]", "").Replace(rest[:end])
	var out []string
	for a := range strings.SplitSeq(body, ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}

	return out
}
