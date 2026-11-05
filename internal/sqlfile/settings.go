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

// literal returns the value of a string literal or identifier token.
func literal(t Token) string {
	if t.Kind == String && strings.HasPrefix(t.Text, "'") {
		return unquote(t.Text, '\'')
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
