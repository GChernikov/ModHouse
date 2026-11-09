package ddl

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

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
	m, err := Mark(def, lookup, isVar, k.DB, k.Objects)
	if err != nil || len(m.marks) == 0 {
		return entry, err
	}
	c, err := k.Canonical(ctx, m.SQL)
	if err != nil {
		return "", err
	}

	return m.Place(entry, LockDDL(c, nil))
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
	toks := words(sqlfile.Lex(def))
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		var (
			mk     mark
			marker string
			end    = t.End
		)
		switch {
		case t.Kind == sqlfile.String && strings.HasPrefix(t.Text, "'"):
			v, name, err := stringValue(toks, i, lookup, isVar, db, objects)
			if err != nil {
				return Marked{}, err
			}
			if name == "" {
				continue
			}
			mk = mark{text: t.Text, name: name, value: v}
			marker = sqlfile.QuoteString(fmt.Sprintf("modhouse_placeholder_%d", len(m.marks)))
		case setting(toks, i) != "" && t.Is("$") && i+3 < len(toks) && toks[i+1].Is("{") && toks[i+3].Is("}"):
			ph := envsub.Placeholder{Name: toks[i+2].Text, Valid: true}
			v, ok := lookup(ph.Name)
			if !ok || !isVar(ph) {
				continue
			}
			mk = mark{text: "${" + ph.Name + "}", name: ph.Name, value: v, setting: setting(toks, i)}
			marker = strconv.Itoa(markerBase + len(m.marks))
			end = toks[i+3].End
			i += 3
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

// stringValue returns the value of the string literal toks[i] of def as the canonical DDL
// shows it (escaped as in LockDDL) and its first variable that isVar accepts; "" for a
// literal without one or that the server does not show (a password).
func stringValue(toks []sqlfile.Token, i int, lookup envsub.Lookup, isVar func(envsub.Placeholder) bool, db string,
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

// Place writes the placeholders into entry; canonical is the canonical DDL of m.SQL
// (escaped as in LockDDL). A literal of entry with the value of a placeholder that no
// token of the statement matches is refused (*TemplateError): the server shows the value
// where the statement does not write it, and the placeholder could be in either place.
func (m Marked) Place(entry, canonical string) (string, error) {
	a, b := words(sqlfile.Lex(canonical)), words(sqlfile.Lex(entry))
	shows := func(mk mark, j int) bool {
		if mk.setting != "" {
			return b[j].Kind == sqlfile.Number && b[j].Text == mk.value
		}

		return b[j].Kind == sqlfile.String && strings.HasPrefix(b[j].Text, "'") &&
			sqlfile.Unquote(b[j].Text) == mk.value
	}
	match := align(len(a), len(b), func(i, j int) bool {
		if mk, ok := m.marks[a[i].Text]; ok {
			return shows(mk, j)
		}

		return a[i].Text == b[j].Text
	})
	matched := make([]bool, len(b))
	var edits []edit
	for i, j := range match {
		if j < 0 {
			continue
		}
		matched[j] = true
		if mk, ok := m.marks[a[i].Text]; ok {
			edits = append(edits, edit{b[j].Off, b[j].End, mk.text})
		}
	}
	for j := range b {
		for _, mk := range m.marks {
			if !matched[j] && shows(mk, j) && (mk.setting == "" || setting(b, j) == mk.setting) {
				return "", &TemplateError{Variable: mk.name, Reason: fmt.Sprintf(
					"the server shows its value %s where the statement does not write it; "+
						"give the variable a distinct value where schema refresh runs", b[j].Text)}
			}
		}
	}

	return apply(entry, edits), nil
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
