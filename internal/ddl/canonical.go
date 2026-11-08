package ddl

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Format returns ddl as the server formats it (formatQuery) with ReadSettings: the
// formatter of one server gives the same text for the same object whatever version
// printed it, and it is a fixed point of that server's SHOW CREATE.
func Format(ctx context.Context, c Conn, ddl string) (string, error) {
	var out string
	if err := c.QueryRowContext(readContext(ctx), "SELECT formatQuery(?)", ddl).Scan(&out); err != nil {
		return "", fmt.Errorf("formatQuery: %w", err)
	}

	return out, nil
}

// Canonicalizer turns DDL into the canonical DDL of one database
// (docs/spec/TESTS_FORMAT.md, "Canonical DDL"): formatted by the server of Conn, then
// normalised for the database DB with the objects Objects.
type Canonicalizer struct {
	Conn    Conn
	DB      string
	Objects map[string]bool
}

// NewCanonicalizer reads the current database of c and its objects. The DDL is
// formatted by formatter (the server of c when nil), e.g. to compare two servers with the
// formatter of one.
func NewCanonicalizer(ctx context.Context, c, formatter Conn) (*Canonicalizer, error) {
	db, err := CurrentDatabase(ctx, c)
	if err != nil {
		return nil, err
	}
	tables, err := Tables(ctx, c)
	if err != nil {
		return nil, err
	}
	k := &Canonicalizer{Conn: formatter, DB: db, Objects: make(map[string]bool, len(tables))}
	if k.Conn == nil {
		k.Conn = c
	}
	for _, t := range tables {
		k.Objects[t.Name] = true
	}

	return k, nil
}

// Canonical returns the canonical DDL of ddl.
func (k *Canonicalizer) Canonical(ctx context.Context, ddl string) (string, error) {
	f, err := Format(ctx, k.Conn, ddl)
	if err != nil {
		return "", err
	}

	return Normalise(f, k.DB, k.Objects), nil
}

// Same reports whether two canonical DDLs of this database describe the same object:
// equal text, or text that differs only in parentheses with equal EXPLAIN AST on the
// server of the Canonicalizer. 26.x keeps parentheses as written ((if(…)), f((a))), 25.x
// drops redundant ones; the server's own parser tells which are redundant, its AST hides
// values of SETTINGS, so the rest of the text must be equal.
func (k *Canonicalizer) Same(ctx context.Context, a, b string) (bool, error) {
	if a == b {
		return true, nil
	}
	if !slices.Equal(unparenthesised(a), unparenthesised(b)) {
		return false, nil
	}
	astA, err := explainAST(ctx, k.Conn, a)
	if err != nil {
		return false, err
	}
	astB, err := explainAST(ctx, k.Conn, b)
	if err != nil {
		return false, err
	}

	return astA == astB, nil
}

// unparenthesised returns the texts of the tokens of ddl without parentheses and comments.
func unparenthesised(ddl string) []string {
	var out []string
	for _, t := range words(sqlfile.Lex(ddl)) {
		if !t.Is("(") && !t.Is(")") {
			out = append(out, t.Text)
		}
	}

	return out
}

func explainAST(ctx context.Context, c Conn, ddl string) (string, error) {
	rows, err := c.QueryContext(readContext(ctx), "EXPLAIN AST "+ddl)
	if err != nil {
		return "", fmt.Errorf("explain ast: %w", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return "", fmt.Errorf("explain ast: %w", err)
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("explain ast: %w", err)
	}

	return b.String(), nil
}

// Placeholders of the parts of the DDL that differ between equivalent environments.
const (
	DBPlaceholder       = "'<db>'"
	PathPlaceholder     = "'<path>'"
	ReplicaPlaceholder  = "'<replica>'"
	PasswordPlaceholder = "'[HIDDEN]'"
)

// Normalise rewrites, on the tokens of formatted DDL and keeping its layout, what
// differs between two databases with the same schema; db is the database the DDL was
// read from, objects its objects. The result is valid SQL and Normalise is idempotent
// (also after formatQuery):
//
//  1. db.name → name, only where name is an object of the database (a column
//     `db.name` of a Nested `db` is kept), also inside string literals 'db.name'
//     (dictGet) and in a parameterised-view call `db.name`(…), which 25.8+ prints as one
//     quoted name (25.5: db.name(…));
//  2. the SQL of a dictionary QUERY / INVALIDATE_QUERY literal: qualifications as in 1,
//     a string literal equal to db → '<db>', comments dropped, whitespace collapsed;
//  3. dictionary DB 'db' → DB '<db>', and the database argument 'db' of the Distributed,
//     Buffer and Merge engines → '<db>';
//  4. Keeper path and replica name (the two leading string arguments) of replicated
//     engines → '<path>', '<replica>'; other arguments (version, sign, …) stay;
//  5. PASSWORD '…' → PASSWORD '[HIDDEN]', as the server shows it;
//  6. DEFINER = <user> SQL SECURITY DEFINER, which the server adds with the creating
//     user (25.3+, materialized views).
func Normalise(ddl, db string, objects map[string]bool) string {
	toks := words(sqlfile.Lex(ddl))
	var edits []edit
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case qualifier(toks, i, db, objects):
			edits = append(edits, edit{t.Off, toks[i+2].Off, ""})
			i++
		case quotedCall(toks, i, db, objects):
			edits = append(edits, edit{t.Off, t.End, bareName(strings.TrimPrefix(t.Value, db+"."))})
		case t.Kind == sqlfile.String && strings.HasPrefix(t.Text, "'"):
			if s := normaliseString(toks, i, db, objects); s != t.Text {
				edits = append(edits, edit{t.Off, t.End, s})
			}
		case t.Is("DEFINER"):
			if e, n := definer(toks, i); n > 0 {
				edits = append(edits, e)
				i += n - 1
			}
		case t.Kind == sqlfile.Word && replicatedEngineRe.MatchString(t.Text) && i+1 < len(toks) && toks[i+1].Is("("):
			edits = append(edits, keeperArgs(toks, i+2)...)
		case t.Kind == sqlfile.Word && i+1 < len(toks) && toks[i+1].Is("("):
			if n, ok := dbArgEngines[t.Text]; ok {
				a := engineArg(toks, i+2, n)
				if a >= 0 && toks[a].Kind == sqlfile.String && decodeString(toks[a].Text) == db {
					edits = append(edits, edit{toks[a].Off, toks[a].End, DBPlaceholder})
				}
			}
		}
	}
	slices.SortFunc(edits, func(a, b edit) int { return cmp.Compare(a.off, b.off) })

	return apply(ddl, edits)
}

// RemoveDefiner removes DEFINER = <user> SQL SECURITY DEFINER (Normalise, 6).
func RemoveDefiner(ddl string) string {
	toks := words(sqlfile.Lex(ddl))
	var edits []edit
	for i := range toks {
		if e, n := definer(toks, i); n > 0 {
			edits = append(edits, e)
		}
	}

	return apply(ddl, edits)
}

// DatabaseLiterals returns the offsets of the string literals of ddl that name db in a
// position of a database (Normalise, 3): DB 'db' of a dictionary source, the database
// argument of the Distributed, Buffer and Merge engines. A literal equal to db elsewhere
// (a Kafka topic, a dictionary attribute) is not the database.
func DatabaseLiterals(ddl, db string) map[int]bool {
	toks := words(sqlfile.Lex(ddl))
	out := make(map[int]bool)
	for i, t := range toks {
		switch {
		case t.Kind == sqlfile.String && i > 0 && toks[i-1].Is("DB") && decodeString(t.Text) == db:
			out[t.Off] = true
		case t.Kind == sqlfile.Word && i+1 < len(toks) && toks[i+1].Is("("):
			if n, ok := dbArgEngines[t.Text]; ok {
				if a := engineArg(toks, i+2, n); a >= 0 && toks[a].Kind == sqlfile.String &&
					decodeString(toks[a].Text) == db {
					out[toks[a].Off] = true
				}
			}
		}
	}

	return out
}

// dbArgEngines are the engines with a database argument (its index), which the server
// stores as a string literal.
var dbArgEngines = map[string]int{"Distributed": 1, "Buffer": 0, "Merge": 0}

// engineArg returns the index of the token of argument n of the call whose arguments
// start at toks[i] when that argument is a single token, -1 otherwise.
func engineArg(toks []sqlfile.Token, i, n int) int {
	depth, arg, start := 0, 0, i
	for j := i; j < len(toks); j++ {
		switch {
		case toks[j].Is("("):
			depth++
		case toks[j].Is(")") && depth == 0, toks[j].Is(",") && depth == 0:
			if arg == n {
				if j == start+1 {
					return start
				}

				return -1
			}
			if toks[j].Is(")") {
				return -1
			}
			arg++
			start = j + 1
		case toks[j].Is(")"):
			depth--
		}
	}

	return -1
}

var replicatedEngineRe = regexp.MustCompile(`^Replicated\w*MergeTree$`)

type edit struct {
	off, end int
	text     string
}

// apply replaces the ranges of edits (in order, not overlapping).
func apply(s string, edits []edit) string {
	var (
		b    strings.Builder
		last int
	)
	for _, e := range edits {
		b.WriteString(s[last:e.off])
		b.WriteString(e.text)
		last = e.end
	}
	b.WriteString(s[last:])

	return b.String()
}

// words drops comments.
func words(toks []sqlfile.Token) []sqlfile.Token {
	out := toks[:0:0]
	for _, t := range toks {
		if t.Kind != sqlfile.Comment {
			out = append(out, t)
		}
	}

	return out
}

func isName(t sqlfile.Token) bool { return t.Kind == sqlfile.Word || t.Kind == sqlfile.Ident }

// qualifier reports whether toks[i:i+3] is db.name with name an object of the database.
func qualifier(toks []sqlfile.Token, i int, db string, objects map[string]bool) bool {
	if i+2 >= len(toks) || db == "" {
		return false
	}
	t, dot, name := toks[i], toks[i+1], toks[i+2]

	return isName(t) && t.Value == db && dot.Is(".") && dot.Off == t.End && name.Off == dot.End &&
		isName(name) && objects[name.Value]
}

// quotedCall reports whether toks[i] is `db.name` called as a function, name an object
// of the database: a parameterised-view call as 25.8+ prints it.
func quotedCall(toks []sqlfile.Token, i int, db string, objects map[string]bool) bool {
	t := toks[i]
	name, ok := strings.CutPrefix(t.Value, db+".")

	return ok && db != "" && t.Kind == sqlfile.Ident && objects[name] && i+1 < len(toks) &&
		toks[i+1].Is("(") && toks[i+1].Off == t.End
}

var bareNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// bareName writes name as formatQuery does: unquoted when it can be.
func bareName(name string) string {
	if bareNameRe.MatchString(name) {
		return name
	}

	return quoteName(name)
}

// normaliseString returns the normalised text of the string literal toks[i].
func normaliseString(toks []sqlfile.Token, i int, db string, objects map[string]bool) string {
	t := toks[i]
	v := decodeString(t.Text)
	var prev sqlfile.Token
	if i > 0 {
		prev = toks[i-1]
	}
	switch {
	case prev.Is("QUERY") || prev.Is("INVALIDATE_QUERY"):
		return encodeString(collapse(v, db, objects))
	case prev.Is("PASSWORD"):
		return PasswordPlaceholder
	case prev.Is("DB") && v == db:
		return DBPlaceholder
	}
	if name, ok := strings.CutPrefix(v, db+"."); ok && db != "" && objects[name] {
		return encodeString(name)
	}

	return t.Text
}

// collapse normalises the SQL of a dictionary query: qualifications with db of objects
// removed (and inside its string literals), a literal equal to db → '<db>' (the query
// runs on this server: such a literal names the database), comments dropped, every run
// of whitespace between tokens turned into one space.
func collapse(query, db string, objects map[string]bool) string {
	toks := sqlfile.Lex(query)
	var (
		b       strings.Builder
		prevEnd int
		gap     bool
	)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.Off > prevEnd || t.Kind == sqlfile.Comment {
			gap = true
		}
		if t.Kind == sqlfile.Comment {
			prevEnd = t.End

			continue
		}
		if qualifier(toks, i, db, objects) {
			prevEnd = toks[i+1].End
			i++

			continue
		}
		if gap && b.Len() > 0 {
			b.WriteByte(' ')
		}
		text := t.Text
		if t.Kind == sqlfile.String && strings.HasPrefix(t.Text, "'") {
			text = normaliseString(toks, i, db, objects)
			if db != "" && decodeString(t.Text) == db {
				text = DBPlaceholder // WHERE database = 'db' (system.parts of INVALIDATE_QUERY)
			}
		}
		b.WriteString(text)
		gap, prevEnd = false, t.End
	}

	return b.String()
}

// definer matches DEFINER = <user> SQL SECURITY DEFINER at toks[i]; the edit removes it
// with the whitespace before it; n is the number of tokens.
func definer(toks []sqlfile.Token, i int) (edit, int) {
	const n = 6
	if i+n > len(toks) || !toks[i].Is("DEFINER") || !toks[i+1].Is("=") ||
		!toks[i+3].Is("SQL") || !toks[i+4].Is("SECURITY") || !toks[i+5].Is("DEFINER") {
		return edit{}, 0
	}
	start := toks[i].Off
	if i > 0 {
		start = toks[i-1].End
	}

	return edit{start, toks[i+n-1].End, ""}, n
}

// keeperArgs replaces the Keeper path and replica name, the first two arguments of
// a replicated engine starting at toks[i], when both are string literals.
func keeperArgs(toks []sqlfile.Token, i int) []edit {
	if i+3 >= len(toks) {
		return nil
	}
	path, comma, replica, after := toks[i], toks[i+1], toks[i+2], toks[i+3]
	if path.Kind != sqlfile.String || !comma.Is(",") || replica.Kind != sqlfile.String ||
		(!after.Is(",") && !after.Is(")")) {
		return nil
	}

	return []edit{{path.Off, path.End, PathPlaceholder}, {replica.Off, replica.End, ReplicaPlaceholder}}
}

// decodeString returns the value of a single-quoted ClickHouse string literal.
func decodeString(lit string) string {
	lit = strings.TrimPrefix(lit, "'")
	lit = strings.TrimSuffix(lit, "'")
	var b strings.Builder
	for i := 0; i < len(lit); i++ {
		c := lit[i]
		switch {
		case c == '\'' && i+1 < len(lit) && lit[i+1] == '\'':
			b.WriteByte('\'')
			i++
		case c == '\\' && i+1 < len(lit):
			i++
			switch lit[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '0':
				b.WriteByte(0)
			default:
				b.WriteByte(lit[i])
			}
		default:
			b.WriteByte(c)
		}
	}

	return b.String()
}

// encodeString returns a single-quoted literal of s, escaped as the server prints it.
func encodeString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\t", `\t`, "\r", `\r`, "\x00", `\0`).
		Replace(s) + "'"
}
