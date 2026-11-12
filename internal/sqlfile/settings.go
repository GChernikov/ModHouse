package sqlfile

import (
	"errors"
	"strings"
)

// ErrSet describes why a SET statement is refused.
var ErrSet = errors.New("SET is not supported: statements are sent one by one through a connection pool, " +
	"so the setting would not reliably reach the following statements and could leak into later queries; " +
	"use the SETTINGS clause of the statement or topology.settings")

// IsSet reports whether the statement is a SET (of settings, a role, ...).
func IsSet(s Statement) bool { return s.Keyword(0) == "SET" }

// MacroStrings returns the string literals of the statement in which the server
// expands macros ({name}): the cluster of `ON CLUSTER` and the arguments of
// `ENGINE = Name(...)`, e.g. the Keeper path and replica name of a Replicated table or
// the cluster of a Distributed one.
func MacroStrings(s Statement) []string {
	var out []string
	for i := 0; i < len(s.Tokens); i++ {
		t := s.Tokens[i]
		switch {
		case t.Is("ON") && i+2 < len(s.Tokens) && s.Tokens[i+1].Is("CLUSTER"):
			out = append(out, literal(s.Tokens[i+2]))
			i += 2
		case t.Is("ENGINE"):
			j := i + 1
			if j < len(s.Tokens) && s.Tokens[j].Is("=") {
				j++
			}
			if j+1 >= len(s.Tokens) || s.Tokens[j].Kind != Word || !s.Tokens[j+1].Is("(") {
				continue
			}
			depth := 0
			for j++; j < len(s.Tokens); j++ {
				switch u := s.Tokens[j]; {
				case u.Is("("):
					depth++
				case u.Is(")"):
					depth--
				case u.Kind == String:
					out = append(out, literal(u))
				}
				if depth == 0 {
					break
				}
			}
			i = j
		}
	}

	return out
}

// ReplicatedArgs returns the Keeper path and replica name arguments of the
// Replicated*MergeTree engine of a statement as written (`'path', 'replica'`), "" when
// they are left out (the server fills in default_replica_path and
// default_replica_name), and false when the statement has no such engine or writes
// them as expressions.
func ReplicatedArgs(s Statement) (string, bool) {
	toks := s.Tokens
	for i, t := range toks {
		if t.Kind != Word || !strings.HasPrefix(t.Text, "Replicated") || !strings.HasSuffix(t.Text, "MergeTree") ||
			!afterEngine(toks, i) {
			continue
		}
		if i+2 >= len(toks) || !toks[i+1].Is("(") || toks[i+2].Kind != String {
			return "", true
		}
		path, replica, ok := KeeperArgs(toks, i+1)
		if !ok {
			return "", false
		}

		return toks[path].Text + ", " + toks[replica].Text, true
	}

	return "", false
}

// KeeperArgs returns the indexes of the Keeper path and replica name of a replicated
// engine whose arguments open at toks[open], and true when they are its first two
// arguments and both are string literals.
func KeeperArgs(toks []Token, open int) (int, int, bool) {
	if open+4 >= len(toks) || !toks[open].Is("(") {
		return 0, 0, false
	}
	p, comma, r, after := toks[open+1], toks[open+2], toks[open+3], toks[open+4]
	if p.Kind != String || !comma.Is(",") || r.Kind != String || (!after.Is(",") && !after.Is(")")) {
		return 0, 0, false
	}

	return open + 1, open + 3, true
}

// afterEngine reports whether toks[i] follows `ENGINE` or `ENGINE =`.
func afterEngine(toks []Token, i int) bool {
	switch {
	case i > 0 && toks[i-1].Is("ENGINE"):
		return true
	case i > 1 && toks[i-1].Is("="):
		return toks[i-2].Is("ENGINE")
	default:
		return false
	}
}

// literal returns the value of a string literal or identifier token.
func literal(t Token) string {
	if t.Kind == String {
		return stringValue(t)
	}

	return t.Value
}

// Insert describes `INSERT INTO [TABLE] [db.]name ...`.
type Insert struct {
	Database string
	Name     string
}

// ParseInsert recognizes an INSERT into a named table (not into a table function).
func ParseInsert(s Statement) (Insert, bool) {
	if s.Keyword(0) != "INSERT" || s.Keyword(1) != "INTO" {
		return Insert{}, false
	}
	i := 2
	if s.Keyword(i) == kwTable {
		i++
	}
	if s.Keyword(i) == "FUNCTION" {
		return Insert{}, false
	}
	db, name, ok := objectName(s, i)
	if !ok {
		return Insert{}, false
	}

	return Insert{Database: db, Name: name}, true
}
