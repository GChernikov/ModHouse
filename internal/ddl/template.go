package ddl

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// TemplateError is a placeholder of the statement that defined an object that cannot be
// carried into its schema.lock entry: the server shows its value where the statement
// does not write it.
type TemplateError struct {
	Variable string
	Reason   string
}

func (e *TemplateError) Error() string { return "${" + e.Variable + "}: " + e.Reason }

// Code is the code of the error (errcode).
func (*TemplateError) Code() string { return "project_invalid" }

// Template writes the placeholders of def, the statement that defined an object
// (placeholders not expanded), into entry, the canonical DDL of its schema.lock entry
// (LockDDL), by position (docs/DESIGN.md, "Schema refresh"): def is canonicalised by k
// with a distinct marker for each string literal with a placeholder that isVar accepts
// and each setting written name = ${VAR} (Mark; only formatted, never installed), and
// aligned with entry by the longest common subsequence of tokens (Marked.Place). Equal
// values are told apart by where they are. A literal the server does not show (PASSWORD
// '[HIDDEN]', ON CLUSTER) needs no placeholder; neither does a placeholder outside
// literals and settings.
func Template(ctx context.Context, k *Canonicalizer, entry, def string, lookup envsub.Lookup,
	isVar func(envsub.Placeholder) bool,
) (string, error) {
	return TemplateAll(ctx, k, entry, []string{def}, lookup, isVar)
}

// TemplateAll is Template for the statements of the history of an object in the order
// they ran: the statement that defined it, then the ALTERs that changed its definition
// (docs/DESIGN.md, "Schema refresh"). Each is canonicalised with its markers (an ALTER
// as the server formats an ALTER) and aligned with target, which may be the canonical
// DDL of the lock entry or the file dumped from the server; where two place a
// placeholder on one token of target, the later one wrote the slot last and wins. The
// semantics of ALTER are not recomputed: a slot is where the server shows its value, at
// the place the statement writes it. A value of a placeholder the server shows where no
// statement writes it is refused (*TemplateError).
func TemplateAll(ctx context.Context, k *Canonicalizer, target string, stmts []string, lookup envsub.Lookup,
	isVar func(envsub.Placeholder) bool,
) (string, error) {
	var (
		marked    []Marked
		canonical []string
	)
	for _, st := range stmts {
		m, err := Mark(st, lookup, isVar, k.DB, k.Objects)
		if err != nil {
			return "", err
		}
		if len(m.marks) == 0 {
			continue
		}
		c, err := k.Canonical(ctx, m.SQL)
		if err != nil {
			return "", err
		}
		marked, canonical = append(marked, m), append(canonical, LockDDL(c, nil))
	}

	return place(target, marked, canonical)
}

// Place writes the placeholders of m into entry; canonical is the canonical DDL of m.SQL
// (escaped as in LockDDL). TemplateAll of one statement.
func (m Marked) Place(entry, canonical string) (string, error) {
	return place(entry, []Marked{m}, []string{canonical})
}

// place writes the placeholders of the marked statements, in the order they ran, into
// target; canonical[i] is the canonical DDL of marked[i].SQL (TemplateAll).
func place(target string, marked []Marked, canonical []string) (string, error) {
	b := sqlfile.LexCode(target)
	claims := make(map[int]mark)
	matched := make([]bool, len(b))
	var all []mark
	for i, m := range marked {
		for j, mk := range m.claims(canonical[i], b, matched) {
			if mk.text == "" {
				delete(claims, j) // a later statement writes the value itself

				continue
			}
			claims[j] = mk
		}
		for _, mk := range m.marks {
			all = append(all, mk)
		}
	}
	var edits []edit
	for j := range b {
		if mk, ok := claims[j]; ok {
			edits = append(edits, edit{b[j].Off, b[j].End, mk.text})

			continue
		}
		if matched[j] {
			continue // a token the statement writes as it is
		}
		for _, mk := range all {
			if shows(mk, b, j) && (mk.setting == "" || setting(b, j) == mk.setting) {
				return "", &TemplateError{Variable: mk.name, Reason: fmt.Sprintf(
					"the server shows its value %s where the statement does not write it; "+
						"give the variable a distinct value where schema refresh runs", b[j].Text)}
			}
		}
	}

	return apply(target, edits), nil
}

// shows reports whether the token b[j] shows the value of the mark.
func shows(mk mark, b []sqlfile.Token, j int) bool {
	if mk.setting != "" {
		return b[j].Kind == sqlfile.Number && b[j].Text == mk.value
	}

	return b[j].IsQuoted() && sqlfile.Unquote(b[j].Text) == mk.value
}

// claims aligns canonical, the canonical DDL of m.SQL (escaped as in LockDDL), with the
// tokens b of a target and returns the marks matched, by index in b, and an empty mark
// for a value (a literal, a number) the statement writes as it is; matched records
// every token of b matched.
func (m Marked) claims(canonical string, b []sqlfile.Token, matched []bool) map[int]mark {
	a := alterCommands(sqlfile.LexCode(canonical))
	match := align(len(a), len(b), func(i, j int) bool {
		if mk, ok := m.marks[a[i].Text]; ok {
			return shows(mk, b, j)
		}

		return a[i].Text == b[j].Text
	})
	out := make(map[int]mark)
	for i, j := range match {
		if j < 0 {
			continue
		}
		matched[j] = true
		if mk, ok := m.marks[a[i].Text]; ok {
			out[j] = mk
		} else if b[j].IsQuoted() || b[j].Kind == sqlfile.Number {
			out[j] = mark{}
		}
	}

	return out
}

// Marked is a defining statement with a marker for each placeholder whose value the
// server shows, every other placeholder expanded.
type Marked struct {
	SQL   string
	marks map[string]mark // by the text of the marker
}

type mark struct {
	text    string // what def writes: the literal, or ${VAR} of a setting
	name    string // its first variable
	value   string // the value the server shows: the normalised literal, or the number
	setting string // the setting of a number
}

// markerBase starts the numbers of the markers of settings: no setting has such a value.
const markerBase = 9137000000000000

// Mark returns def with the markers of Template, for database db and its objects (a
// literal is compared as Normalise writes it, e.g. the SQL of a dictionary
// query).
func Mark(def string, lookup envsub.Lookup, isVar func(envsub.Placeholder) bool, db string,
	objects map[string]bool,
) (Marked, error) {
	m := Marked{marks: map[string]mark{}}
	var edits []edit
	toks := sqlfile.LexCode(def)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		var (
			mk     mark
			marker string
			end    = t.End
		)
		variable, n := sqlfile.PlaceholderAt(toks, i)
		switch {
		case t.IsQuoted():
			v, name, err := markedLiteral(toks, i, lookup, isVar, db, objects)
			if err != nil {
				return Marked{}, err
			}
			if name == "" {
				continue
			}
			mk = mark{text: t.Text, name: name, value: v}
			marker = sqlfile.QuoteString(fmt.Sprintf("modhouse_placeholder_%d", len(m.marks)))
		case n > 0 && setting(toks, i) != "":
			ph := envsub.Placeholder{Name: variable, Valid: true}
			v, ok := lookup(ph.Name)
			if !ok || !isVar(ph) {
				continue
			}
			mk = mark{text: "${" + ph.Name + "}", name: ph.Name, value: v, setting: setting(toks, i)}
			marker = strconv.Itoa(markerBase + len(m.marks))
			end = toks[i+n-1].End
			i += n - 1
		default:
			continue
		}
		m.marks[marker] = mk
		edits = append(edits, edit{t.Off, end, marker})
	}
	sql, err := sqlfile.Expand(apply(def, edits), lookup)
	if err != nil {
		return Marked{}, err //nolint:wrapcheck // names the variable
	}
	m.SQL = sql

	return m, nil
}

// markedLiteral returns the value of the string literal toks[i] of def as the canonical DDL
// shows it (escaped as in LockDDL) and its first variable that isVar accepts; "" for a
// literal without one or that the server does not show (a password).
func markedLiteral(toks []sqlfile.Token, i int, lookup envsub.Lookup, isVar func(envsub.Placeholder) bool, db string,
	objects map[string]bool,
) (string, string, error) {
	phs := envsub.Scan(toks[i].Text)
	j := slices.IndexFunc(phs, isVar)
	if j < 0 {
		return "", "", nil
	}
	v, err := sqlfile.Expand(toks[i].Text, lookup)
	if err != nil {
		return "", "", err //nolint:wrapcheck // names the variable
	}
	expanded := slices.Clone(toks)
	expanded[i].Text = v
	n := normaliseString(expanded, i, db, objects)
	if n == PasswordPlaceholder {
		return "", "", nil // the entry keeps what the server shows
	}

	return LockDDL(sqlfile.Unquote(n), nil), phs[j].Name, nil
}

// alterCommands returns the tokens of the commands of an ALTER TABLE, without its header
// (ALTER TABLE name [ON CLUSTER c]), the parentheses the server puts around each command
// and the commas between them (ALTER TABLE t (ADD COLUMN …), (MODIFY COMMENT 'x')): only
// the commands are written in the DDL of the table, and a parenthesis aligned with one
// of the DDL would weigh as much as a placeholder. Other statements are returned as
// they are.
func alterCommands(a []sqlfile.Token) []sqlfile.Token {
	if len(a) < 3 || !a[0].Is("ALTER") || !a[1].Is("TABLE") {
		return a
	}
	i := 3 // after ALTER TABLE name
	if i+2 < len(a) && a[i].Is("ON") && a[i+1].Is("CLUSTER") {
		i += 3
	}
	if i >= len(a) || !a[i].Is("(") {
		return a[i:] // the commands written without parentheses
	}
	out := make([]sqlfile.Token, 0, len(a)-i)
	depth := 0
	for _, t := range a[i:] {
		switch {
		case t.Is("("):
			depth++
			if depth == 1 {
				continue
			}
		case t.Is(")"):
			depth--
			if depth == 0 {
				continue
			}
		case depth == 0:
			continue // the commas between the commands
		}
		out = append(out, t)
	}

	return out
}

// align returns for every element of a sequence of n the index of the element of a
// sequence of m it is matched with in a longest common subsequence (-1: none); eq
// tells the elements that match. Myers' algorithm: O((n+m)·d) for d differences, the
// few tokens SHOW CREATE adds or drops.
func align(n, m int, eq func(i, j int) bool) []int {
	// trace[d] is v before step d, for the diagonals -d-1 … d+1; v[k] is the furthest
	// x on diagonal k = x-y.
	var trace [][]int
	v := map[int]int{}
	for d := 0; d <= n+m; d++ {
		w := make([]int, 2*d+3)
		for k := -d - 1; k <= d+1; k++ {
			w[k+d+1] = v[k]
		}
		trace = append(trace, w)
		for k := -d; k <= d; k += 2 {
			x := v[k-1] + 1
			if k == -d || (k != d && v[k-1] < v[k+1]) {
				x = v[k+1]
			}
			y := x - k
			for x < n && y < m && eq(x, y) {
				x, y = x+1, y+1
			}
			v[k] = x
			if x >= n && y >= m {
				return backtrack(trace, n, m)
			}
		}
	}

	return nil // not reached: d = n+m reaches the end
}

// backtrack returns the matches of the path that align found, from its end.
func backtrack(trace [][]int, n, m int) []int {
	match := make([]int, n)
	for i := range match {
		match[i] = -1
	}
	at := func(d, k int) int { return trace[d][k+d+1] }
	x, y := n, m
	for d := len(trace) - 1; d > 0; d-- {
		k := x - y
		prev := k - 1
		if k == -d || (k != d && at(d, k-1) < at(d, k+1)) {
			prev = k + 1
		}
		px := at(d, prev)
		py := px - prev
		for x > px && y > py {
			x, y = x-1, y-1
			match[x] = y
		}
		x, y = px, py
	}
	for x > 0 && y > 0 {
		x, y = x-1, y-1
		match[x] = y
	}

	return match
}

// setting returns the name of the setting whose value starts at toks[i] (name = value),
// "" when there is none.
func setting(toks []sqlfile.Token, i int) string {
	if i < 2 || !toks[i-1].Is("=") || toks[i-2].Kind != sqlfile.Word {
		return ""
	}

	return toks[i-2].Text
}
