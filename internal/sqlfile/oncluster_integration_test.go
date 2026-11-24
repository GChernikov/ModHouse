//go:build integration

package sqlfile_test

import (
	"slices"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The verbs that accept ON CLUSTER are what the server parses (formatQuery), on every
// version of the matrix; the lexer finds the clause in the statement and in the
// server's formatting of it (docs/research/GUESSES.md, row 32).
func TestOnClusterVerbs(t *testing.T) {
	env := chtest.LoadEnv(t)
	db := chtest.Open(t, env)
	accepted := map[string]string{
		"CREATE":   "CREATE TABLE t ON CLUSTER c (a UInt8) ENGINE = Memory",
		"ALTER":    "ALTER TABLE t ON CLUSTER c ADD COLUMN b UInt8",
		"DROP":     "DROP TABLE t ON CLUSTER c",
		"RENAME":   "RENAME TABLE a TO b ON CLUSTER c",
		"TRUNCATE": "TRUNCATE TABLE t ON CLUSTER c",
		"EXCHANGE": "EXCHANGE TABLES a AND b ON CLUSTER c",
		"ATTACH":   "ATTACH TABLE t ON CLUSTER c",
		"DETACH":   "DETACH TABLE t ON CLUSTER c",
		"OPTIMIZE": "OPTIMIZE TABLE t ON CLUSTER c FINAL",
		"DELETE":   "DELETE FROM t ON CLUSTER c WHERE a = 1",
		"UPDATE":   "UPDATE t ON CLUSTER c SET a = 1 WHERE 1",
		"UNDROP":   "UNDROP TABLE t ON CLUSTER c",
		"SYSTEM":   "SYSTEM SYNC REPLICA ON CLUSTER c t",
		"GRANT":    "GRANT ON CLUSTER c SELECT ON db.t TO u",
		"REVOKE":   "REVOKE ON CLUSTER c SELECT ON db.t FROM u",
		"KILL":     "KILL QUERY ON CLUSTER c WHERE 1",
		"BACKUP":   "BACKUP TABLE t ON CLUSTER c TO Disk('b', 'x')",
		"RESTORE":  "RESTORE TABLE t ON CLUSTER c FROM Disk('b', 'x')",
	}
	refused := []string{
		"INSERT INTO t ON CLUSTER c VALUES (1)",
		"SELECT 1 ON CLUSTER c",
		"SET ON CLUSTER c a = 1",
		"USE ON CLUSTER c db",
		"SHOW TABLES ON CLUSTER c",
		"DESCRIBE TABLE t ON CLUSTER c",
		"EXPLAIN ON CLUSTER c SELECT 1",
		"CHECK TABLE t ON CLUSTER c",
		"EXISTS TABLE t ON CLUSTER c",
		// The commands of a refreshable view, in either place of the clause.
		"SYSTEM REFRESH VIEW v ON CLUSTER c",
		"SYSTEM REFRESH VIEW ON CLUSTER c v",
		"SYSTEM WAIT VIEW ON CLUSTER c v",
		"SYSTEM STOP VIEW ON CLUSTER c v",
		"SYSTEM START VIEW ON CLUSTER c v",
		"SYSTEM CANCEL VIEW ON CLUSTER c v",
		"SYSTEM STOP VIEWS ON CLUSTER c",
	}
	format := func(q string) (string, error) {
		var out string
		err := db.QueryRowContext(t.Context(), "SELECT formatQuery(?)", q).Scan(&out)

		return out, err
	}
	for _, verb := range sqlfile.OnClusterVerbs {
		q, ok := accepted[verb]
		if !ok {
			t.Errorf("%s: no sample statement", verb)

			continue
		}
		out, err := format(q)
		if err != nil {
			t.Errorf("%s: the server refuses ON CLUSTER: %v", verb, err)

			continue
		}
		for _, text := range []string{q, out} {
			s := sqlfile.Statements(text)[0]
			if !sqlfile.AcceptsOnCluster(s) || !sqlfile.HasOnCluster(s) {
				t.Errorf("%s: the lexer misses ON CLUSTER in %q", verb, text)
			}
		}
	}
	for verb := range accepted {
		if !slices.Contains(sqlfile.OnClusterVerbs, verb) {
			t.Errorf("%s accepts ON CLUSTER but is not in OnClusterVerbs", verb)
		}
	}
	for _, q := range refused {
		if _, err := format(q); err == nil {
			t.Errorf("the server accepts %q: add its verb to OnClusterVerbs", q)
		}
		if sqlfile.AcceptsOnCluster(sqlfile.Statements(q)[0]) {
			t.Errorf("%q: verb in OnClusterVerbs", q)
		}
	}
}
