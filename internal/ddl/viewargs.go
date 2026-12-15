package ddl

import (
	"strings"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// hiddenLiteral is what a server shows instead of a value it hides.
const hiddenLiteral = "'" + hidden + "'"

// viewArg is a named argument, name = value, of a call of a parameterised view in a
// DDL: Off and End delimit its value; Hidden, the value is '[HIDDEN]'.
type viewArg struct {
	View, Name string
	Off, End   int
	Hidden     bool
}

// viewArgs returns the arguments of the calls in ddl of the parameterised views params,
// objects of the database db (named unqualified or qualified with db), in the order of
// the text. 26.11+ hides their values in the DDL it shows (docs/research/SERVER_FACTS.md,
// "Arguments of parameterised views hidden").
func viewArgs(ddl, db string, params map[string]bool) []viewArg {
	if len(params) == 0 {
		return nil
	}
	toks := sqlfile.LexCode(ddl)
	var out []viewArg
	for i := 0; i+1 < len(toks); i++ {
		t := toks[i]
		name := t.Value
		if t.Kind == sqlfile.Ident && db != "" {
			// 25.8+ prints a qualified call as one identifier: `db.pv`(
			name = strings.TrimPrefix(name, db+".")
		}
		if !t.IsName() || !toks[i+1].Is("(") || !params[name] {
			continue
		}
		if i > 0 && toks[i-1].Is(".") && (i < 2 || db == "" || toks[i-2].Value != db) {
			continue // a view of another database
		}
		out = append(out, callArgs(toks, i+1, name)...)
	}

	return out
}

// callArgs returns the named arguments of the call whose "(" is toks[open].
func callArgs(toks []sqlfile.Token, open int, view string) []viewArg {
	var out []viewArg
	depth, start := 0, open+1
	for j := open; j < len(toks); j++ {
		switch {
		case toks[j].Is("(") || toks[j].Is("["):
			depth++
		case toks[j].Is(")") || toks[j].Is("]"):
			depth--
		}
		if depth == 0 || depth == 1 && toks[j].Is(",") {
			if a, ok := namedArg(toks[start:j], view); ok {
				out = append(out, a)
			}
			start = j + 1
		}
		if depth == 0 {
			break
		}
	}

	return out
}

// namedArg is the argument of toks, name = value; false when toks are no such argument.
func namedArg(toks []sqlfile.Token, view string) (viewArg, bool) {
	if len(toks) < 3 || !toks[0].IsName() || !toks[1].Is("=") {
		return viewArg{}, false
	}
	v := toks[2:]

	return viewArg{
		View: view, Name: toks[0].Value, Off: v[0].Off, End: v[len(v)-1].End,
		Hidden: len(v) == 1 && v[0].IsQuoted() && sqlfile.Unquote(v[0].Text) == hidden,
	}, true
}

// HideViewArgs returns ddl with the value of every argument of a call of the
// parameterised views params (objects of the database db) written '[HIDDEN]', as
// 26.11+ shows it: the form of a schema.lock entry on every release
// (docs/spec/SCHEMA_REFRESH.md, "schema.lock").
func HideViewArgs(ddl, db string, params map[string]bool) string {
	var (
		edits []edit
		end   int
	)
	for _, a := range viewArgs(ddl, db, params) {
		if a.Hidden || a.Off < end {
			continue // hidden already, or inside a value replaced already
		}
		edits = append(edits, edit{a.Off, a.End, hiddenLiteral})
		end = a.End
	}

	return apply(ddl, edits)
}

// hidesViewArg reports whether ddl shows an argument of a call of the parameterised
// views params hidden.
func hidesViewArg(ddl, db string, params map[string]bool) bool {
	for _, a := range viewArgs(ddl, db, params) {
		if a.Hidden {
			return true
		}
	}

	return false
}

// VisibleViewArguments returns the ordered, database-normalized arguments
// without exposing them in diagnostics. False means at least one argument is
// hidden by the server and cannot be proven from this catalog.
func VisibleViewArguments(ddl, db string, objects, params map[string]bool) ([]string, bool) {
	normalized, _ := Normalise(ddl, db, objects)
	var values []string
	for _, a := range viewArgs(normalized, "", params) {
		if a.Hidden {
			return nil, false
		}
		values = append(values, a.View, a.Name, normalized[a.Off:a.End])
	}
	return values, true
}

// IgnoreViewArgumentMasks removes only the canonical mask at recognized
// parameterized-view arguments. Callers must prove visible argument equality
// separately; this is not a comparison or a way to recover hidden values.
func IgnoreViewArgumentMasks(ddl string, params map[string]bool) string {
	var edits []edit
	for _, a := range viewArgs(ddl, "", params) {
		if a.Hidden {
			edits = append(edits, edit{a.Off, a.End, "'redacted'"})
		}
	}
	return apply(ddl, edits)
}

// WithViewArgValues returns sel with each hidden argument of a call of a parameterised
// view of g replaced by the default value of the type of its parameter (a value of the
// right type: the tables the query reads do not depend on it); false when a hidden named
// argument is left (a view of another database, an argument of no parameter).
func (g *Graph) WithViewArgValues(sel string) (string, bool) {
	params := make(map[string]bool)
	for name, o := range g.Objects {
		if len(o.Params) > 0 {
			params[name] = true
		}
	}
	var edits []edit
	for _, a := range viewArgs(sel, g.Database, params) {
		if !a.Hidden {
			continue
		}
		typ, ok := g.Objects[a.View].Params[a.Name]
		if !ok {
			return "", false
		}
		edits = append(edits, edit{a.Off, a.End, "defaultValueOfTypeName(" + sqlfile.QuoteString(typ) + ")"})
	}
	out := apply(sel, edits)
	toks := sqlfile.LexCode(out)
	for i := 1; i < len(toks); i++ {
		if toks[i-1].Is("=") && toks[i].IsQuoted() && sqlfile.Unquote(toks[i].Text) == hidden {
			return "", false
		}
	}

	return out, true
}
