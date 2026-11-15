package rules

import (
	"slices"
	"strconv"
	"strings"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The facts below are read from the canonical DDL of schema.lock: the statement the
// server prints for the object (SHOW CREATE), not the source a user wrote. They are
// clauses the server names in it (TTL, SETTINGS, COMMENT), never references: the
// references of an object come from the server (schema.lock after / unconfirmed).

// topLevel returns the tokens of a statement with their depth of parentheses.
func topLevel(ddl string) ([]sqlfile.Token, []int) {
	toks := sqlfile.LexCode(ddl)
	depth := make([]int, len(toks))
	d := 0
	for i, t := range toks {
		if t.Is(")") {
			d--
		}
		depth[i] = d
		if t.Is("(") {
			d++
		}
	}

	return toks, depth
}

// ttl reports whether the table has a TTL (outside its columns) and the first interval
// of it in seconds (0 when none is written as toInterval<Unit>(N)).
func ttl(ddl string) (bool, int64) {
	toks, depth := topLevel(ddl)
	for i, t := range toks {
		if depth[i] != 0 || !t.Is("TTL") {
			continue
		}
		for j := i + 1; j+3 < len(toks); j++ {
			if depth[j] == 0 && (toks[j].Is("SETTINGS") || toks[j].Is("COMMENT")) {
				break
			}
			unit, ok := strings.CutPrefix(toks[j].Text, "toInterval")
			if ok && toks[j+1].Is("(") && toks[j+2].Kind == sqlfile.Number && toks[j+3].Is(")") {
				n, err := strconv.ParseInt(toks[j+2].Text, 10, 64)
				if s, known := unitSeconds[strings.ToLower(unit)]; err == nil && known {
					return true, n * s
				}
			}
		}

		return true, 0
	}

	return false, 0
}

var unitSeconds = map[string]int64{
	"second": 1, "minute": 60, "hour": 3600, "day": 86400, "week": 7 * 86400, "month": 30 * 86400,
	"quarter": 90 * 86400, "year": 365 * 86400,
}

// parseInterval reads an interval such as "7 DAY" or "1 month" into seconds.
func parseInterval(s string) (int64, bool) {
	f := strings.Fields(s)
	if len(f) != 2 {
		return 0, false
	}
	n, err := strconv.ParseInt(f[0], 10, 64)
	unit, ok := unitSeconds[strings.TrimSuffix(strings.ToLower(f[1]), "s")]

	return n * unit, err == nil && ok
}

// setting returns the value of a setting of the engine (SETTINGS name = value).
func setting(ddl, name string) (string, bool) {
	toks, depth := topLevel(ddl)
	for i := 0; i+2 < len(toks); i++ {
		if depth[i] == 0 && toks[i].IsName() && toks[i].Value == name && toks[i+1].Is("=") {
			v := toks[i+2]
			if v.Kind == sqlfile.String {
				return strings.Trim(v.Text, "'"), true
			}

			return v.Text, true
		}
	}

	return "", false
}

// comments reports whether the object has a COMMENT and returns its columns without one.
func comments(ddl string) (bool, []string) {
	toks, depth := topLevel(ddl)
	commented := false
	open := -1
	for i, t := range toks {
		if depth[i] != 0 {
			continue
		}
		switch {
		case t.Is("COMMENT") && i+1 < len(toks) && toks[i+1].Kind == sqlfile.String:
			commented = true
		case open < 0 && t.Is("(") && !headerDone(toks, depth, i):
			open = i
		}
	}
	if open < 0 {
		return commented, nil
	}
	var out []string
	start := open + 1
	for i := open + 1; i < len(toks) && depth[i] > 0; i++ {
		last := i+1 >= len(toks) || depth[i+1] == 0
		if (depth[i] != 1 || !toks[i].Is(",")) && !last {
			continue
		}
		end := i
		if last && !toks[i].Is(",") {
			end = i + 1
		}
		if col, ok := column(toks[start:end], depth[start:end]); ok {
			out = append(out, col)
		}
		start = i + 1
	}

	return commented, out
}

// headerDone reports whether a parenthesis at i comes after the definition starts (AS,
// ENGINE, the source of a dictionary, REFRESH): not the list of columns.
func headerDone(toks []sqlfile.Token, depth []int, i int) bool {
	for j := range i {
		if depth[j] == 0 && (toks[j].Is("AS") || toks[j].Is("ENGINE") || toks[j].Is("PRIMARY") ||
			toks[j].Is("SOURCE") || toks[j].Is("REFRESH") || toks[j].Is("EMPTY")) {
			return true
		}
	}

	return false
}

// column returns the name of an element of a list of columns that has no COMMENT
// (ok false for a commented column, an index, a projection or a constraint).
func column(toks []sqlfile.Token, depth []int) (string, bool) {
	if len(toks) == 0 || !toks[0].IsName() {
		return "", false
	}
	if slices.ContainsFunc([]string{"INDEX", "PROJECTION", "CONSTRAINT", "PRIMARY"}, toks[0].Is) {
		return "", false
	}
	for i := 1; i+1 < len(toks); i++ {
		if depth[i] == 1 && toks[i].Is("COMMENT") && toks[i+1].Kind == sqlfile.String {
			return "", false
		}
	}

	return toks[0].Value, true
}
