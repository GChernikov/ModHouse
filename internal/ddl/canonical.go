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

// Format returns ddl as the server formats it for a person (formatQuery, multi-line)
// with readSettings: the form of schema files and of the diffs modhouse shows.
func Format(ctx context.Context, c Conn, ddl string) (string, error) {
	return format(ctx, c, "formatQuery", ddl)
}

// formatLine returns ddl as the server formats it on one line (formatQuerySingleLine)
// with readSettings: the only form whose format → parse → format the server asserts
// (docs/research/SERVER_FACTS.md, "What the source says about the text of DDL"). The
// formatter of one server gives the same text for the same object whatever version
// printed it.
func formatLine(ctx context.Context, c Conn, ddl string) (string, error) {
	return format(ctx, c, "formatQuerySingleLine", ddl)
}

func format(ctx context.Context, c Conn, function, ddl string) (string, error) {
	text, markers := hideURLs(ddl)
	var out string
	if err := c.QueryRowContext(readContext(ctx), "SELECT "+function+"(?)", text).Scan(&out); err != nil {
		return "", fmt.Errorf("%s: %w", function, err)
	}
	if len(markers) > 0 {
		out = unmark(out, markers)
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
	// Parameterized are the parameterised views of the database: Canonical hides the
	// values of the arguments of their calls, as 26.11+ shows them (HideViewArgs).
	Parameterized map[string]bool
	// Scratch: DB is a database modhouse created under a random name. No name equal to it
	// is there by chance, so Canonical reads each as this database (ownNames).
	Scratch bool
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
	if formatter == nil {
		formatter = c
	}

	return CanonicalizerForTables(formatter, db, tables), nil
}

// CanonicalizerForTables uses an already collected catalog of the database. The
// formatter is the connection on which DDL will be formatted.
func CanonicalizerForTables(formatter Conn, db string, tables []Table) *Canonicalizer {
	k := &Canonicalizer{
		Conn: formatter, DB: db, Objects: make(map[string]bool, len(tables)), Parameterized: make(map[string]bool),
	}
	for _, t := range tables {
		k.Objects[t.Name] = true
		if t.Parameterized {
			k.Parameterized[t.Name] = true
		}
	}

	return k
}

// Canonical returns the canonical DDL of ddl: formatted on one line, normalised, and
// formatted again when Normalise wrote a name in backquotes (the server decides which
// names it quotes, a per-release keyword list); the value of every argument of a call of
// a parameterised view of the database is '[HIDDEN]' on every release, as 26.11+ shows
// it (HideViewArgs): no comparison sees it, whatever the server shows.
func (k *Canonicalizer) Canonical(ctx context.Context, ddl string) (string, error) {
	f, err := formatLine(ctx, k.Conn, ddl)
	if err != nil {
		return "", err
	}
	n, quoted := Normalise(f, k.DB, k.Objects)
	if quoted {
		if n, err = formatLine(ctx, k.Conn, n); err != nil {
			return "", err
		}
	}

	if k.Scratch {
		n = k.own(n, true)
	}

	return HideViewArgs(n, k.DB, k.Parameterized), nil
}

// own is the canonical DDL text with the names of the database that may be another
// server's read as it; with values, also every value equal to it (ownNames).
func (k *Canonicalizer) own(text string, values bool) string {
	if k.DB == "" {
		return text
	}

	return ownNames(text, ownDatabase{db: k.DB, objects: k.Objects, values: values})
}

// LineDiff is LineDiff of two DDLs of this database formatted for a person (Format),
// the queries of their URLs shown as tags (ShowURLs); a text the server cannot format is
// compared as it is.
func (k *Canonicalizer) LineDiff(ctx context.Context, a, b string) string {
	if f, err := Format(ctx, k.Conn, a); err == nil {
		a = f
	}
	if f, err := Format(ctx, k.Conn, b); err == nil {
		b = f
	}

	return LineDiff(ShowURLs(a), ShowURLs(b))
}

// Same reports whether two canonical DDLs of this database describe the same object:
// equal text, or text that differs only in parentheses with equal EXPLAIN AST on the
// server of the Canonicalizer. 26.x keeps parentheses as written ((if(…)), f((a))), 25.x
// drops redundant ones; the server's own parser tells which are redundant, its AST hides
// values of SETTINGS, so the rest of the text must be equal. A string literal with
// '[HIDDEN]' — a secret one server shows and another does not (a Kafka SASL password,
// credentials in a URL, s3 keys, a setting value: which ones depends on the release) —
// matches a literal that is equal to it with each [HIDDEN] as any text (unhide).
//
// Names that may belong to another server (the source of a dictionary with a HOST,
// remote()) and the values of a query are canonical as written. Two DDLs are the same
// also when what differs is '<db>' in one, as the schema.lock of a scratch database has it
// (Scratch), and the name of the database in the other.
func (k *Canonicalizer) Same(ctx context.Context, a, b string) (bool, error) {
	same, err := k.same(ctx, a, b)
	if same || err != nil {
		return same, err
	}

	return k.sameOwn(ctx, a, b, k.own(a, true), k.own(b, true))
}

// SameIn is Same of a, an object of the database of k, and b, one of the database of
// other, for a person who compares them. The second result says that they are the same only
// if each names its own database where the name may belong to another server, which the DDL
// cannot tell. A value of a query is data, also one equal to the name of the database: two
// different values are a difference.
func (k *Canonicalizer) SameIn(ctx context.Context, a string, other *Canonicalizer, b string,
) (bool, bool, error) {
	if same, err := k.same(ctx, a, b); same || err != nil {
		return same, false, err
	}
	same, err := k.sameOwn(ctx, a, b, k.own(a, false), other.own(b, false))

	return same, same, err
}

// sameOwn is same of ownA and ownB, the DDLs a and b that differ after own.
func (k *Canonicalizer) sameOwn(ctx context.Context, a, b, ownA, ownB string) (bool, error) {
	if ownA == a && ownB == b {
		return false, nil
	}

	return k.same(ctx, ownA, ownB)
}

func (k *Canonicalizer) same(ctx context.Context, a, b string) (bool, error) {
	if a == b {
		return true, nil
	}
	if a, b = unhide(a, b); a == b {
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

// HidesViewArgs reports whether ddl shows an argument of a call of a parameterised view
// of the database hidden: every canonical DDL of an object that passes one, and the DDL
// of 26.11+.
func (k *Canonicalizer) HidesViewArgs(ddl string) bool {
	return hidesViewArg(ddl, k.DB, k.Parameterized)
}

// hidden is what the server shows instead of a secret, in a literal or as all of it.
const hidden = "[HIDDEN]"

// HiddenOnly reports whether two canonical DDLs are equal only where one shows a value
// the other hides: equal with each [HIDDEN] as any text (unhide), not as they are. Such
// a comparison does not establish that the hidden values are equal (a password, a key,
// one release shows, another hides).
func HiddenOnly(a, b string) bool {
	if a == b {
		return false
	}
	x, y := unhide(a, b)

	return x == y
}

// unhide returns a and b with each string literal of one that matches a literal of the
// other with [HIDDEN] (the n-th literal of each, the two DDLs having as many) replaced by
// that literal: what is left to compare is what both servers show.
func unhide(a, b string) (string, string) {
	la, lb := literals(a), literals(b)
	if len(la) != len(lb) || (!strings.Contains(a, hidden) && !strings.Contains(b, hidden)) {
		return a, b
	}
	var ea, eb []edit
	for i := range la {
		x, y := la[i], lb[i]
		switch {
		case x.Text == y.Text:
		case strings.Contains(x.Text, hidden) && hiddenMatch(x.Text, y.Text):
			eb = append(eb, edit{y.Off, y.End, x.Text})
		case strings.Contains(y.Text, hidden) && hiddenMatch(y.Text, x.Text):
			ea = append(ea, edit{x.Off, x.End, y.Text})
		}
	}

	return apply(a, ea), apply(b, eb)
}

// literals returns the single-quoted string literals of ddl, in order.
func literals(ddl string) []sqlfile.Token {
	var out []sqlfile.Token
	for _, t := range sqlfile.Lex(ddl) {
		if t.IsQuoted() {
			out = append(out, t)
		}
	}

	return out
}

// hiddenMatch reports whether the value of literal lit equals the value of pattern with
// each [HIDDEN] as any text.
func hiddenMatch(pattern, lit string) bool {
	parts := strings.Split(sqlfile.Unquote(pattern), hidden)
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}

	return regexp.MustCompile(`(?s)\A` + strings.Join(parts, ".*") + `\z`).MatchString(sqlfile.Unquote(lit))
}

// unparenthesised returns the texts of the tokens of ddl without parentheses and comments.
func unparenthesised(ddl string) []string {
	var out []string
	for _, t := range sqlfile.LexCode(ddl) {
		if !t.Is("(") && !t.Is(")") {
			out = append(out, t.Text)
		}
	}

	return out
}

func explainAST(ctx context.Context, c Conn, ddl string) (string, error) {
	text, _ := hideURLs(ddl)
	rows, err := c.QueryContext(readContext(ctx), "EXPLAIN AST "+text)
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
//     user (25.3+, materialized views);
//  7. the implicit indexes of the server (dropImplicitIndexes).
//
// The bool reports a name written in backquotes, which formatQuery may print unquoted.
func Normalise(ddl, db string, objects map[string]bool) (string, bool) {
	quoted, local := false, localSource(ddl)
	toks := sqlfile.LexCode(ddl)
	edits := implicitIndexes(toks)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch constructAt(toks, i, db, objects) {
		case qualifiedName:
			edits = append(edits, edit{t.Off, toks[i+2].Off, ""})
			i++
		case quotedCall:
			edits = append(edits, edit{t.Off, t.End, sqlfile.QuoteName(strings.TrimPrefix(t.Value, db+"."))})
			quoted = true
		case quotedString:
			if s := normaliseString(toks, i, db, objects, local); s != t.Text {
				edits = append(edits, edit{t.Off, t.End, s})
			}
		case remoteCall:
			i = sqlfile.ClosingParen(toks, i+1)
		case definerClause:
			e, n := definer(toks, i)
			edits = append(edits, e)
			i += n - 1
		case replicatedEngine:
			edits = append(edits, keeperArgs(toks, i+1)...)
		case dbArgEngine:
			a := engineArg(toks, i+2, dbArgEngines[t.Text])
			if a >= 0 && toks[a].Kind == sqlfile.String && sqlfile.Unquote(toks[a].Text) == db {
				edits = append(edits, edit{toks[a].Off, toks[a].End, DBPlaceholder})
			}
		case plain:
		}
	}
	slices.SortFunc(edits, func(a, b edit) int { return cmp.Compare(a.off, b.off) })

	return apply(ddl, edits), quoted
}

// construct is what a rewrite of DDL (Normalise, Transform) may change at a token.
type construct int

const (
	plain            construct = iota
	qualifiedName              // db.name of an object of the database: 3 tokens
	quotedCall                 // `db.name`(…): a parameterised view as 25.8+ prints it
	quotedString               // a single-quoted string literal
	definerClause              // DEFINER = user SQL SECURITY DEFINER (definer)
	replicatedEngine           // Replicated*MergeTree(
	dbArgEngine                // an engine or table function with a database argument (dbArgEngines)
	remoteCall                 // remote(…): names of another server, left as they are
)

// constructAt recognizes the construct at toks[i] of DDL read from database db with
// objects; the walks of Normalise and Transform share it, so a new form the server
// prints is recognized once for both.
func constructAt(toks []sqlfile.Token, i int, db string, objects map[string]bool) construct {
	t := toks[i]
	call := t.Kind == sqlfile.Word && i+1 < len(toks) && toks[i+1].Is("(")
	switch {
	case qualifier(toks, i, db, objects):
		return qualifiedName
	case isQuotedCall(toks, i, db, objects):
		return quotedCall
	case t.IsQuoted():
		return quotedString
	case t.Is("DEFINER"):
		if _, n := definer(toks, i); n > 0 {
			return definerClause
		}
	case call && replicatedEngineRe.MatchString(t.Text):
		return replicatedEngine
	case call && isDBArgEngine(t.Text):
		return dbArgEngine
	case remoteAt(toks, i):
		return remoteCall
	}

	return plain
}

// implicitPrefix starts the name of an index the server adds itself
// (add_minmax_index_for_numeric_columns / _string_columns); a CREATE refuses the prefix.
const implicitPrefix = "auto_minmax_index_"

// dropImplicitIndexes removes the INDEX auto_minmax_index_… elements from DDL: the
// implicit indexes of a table under add_minmax_index_for_numeric_columns, which SHOW
// CREATE prints after any ALTER of the table on 25.5–25.8 (not on 26.3+) and a CREATE
// refuses ("reserved index name"). They are the server's, not the table's.
func dropImplicitIndexes(ddl string) string {
	if !strings.Contains(ddl, implicitPrefix) {
		return ddl
	}

	return apply(ddl, implicitIndexes(sqlfile.LexCode(ddl)))
}

// implicitIndexes returns the edits removing every implicit INDEX element of the column
// list, with the comma before it.
func implicitIndexes(toks []sqlfile.Token) []edit {
	var (
		out   []edit
		depth int
		comma = -1 // the last comma at depth 1
	)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case t.Is("("):
			depth++
		case t.Is(")"):
			depth--
		case t.Is(",") && depth == 1:
			comma = i
		case depth == 1 && comma >= 0 && t.Is("INDEX") && i+1 < len(toks) &&
			strings.HasPrefix(toks[i+1].Value, implicitPrefix):
			end, d := i, 1
			for end+1 < len(toks) {
				n := toks[end+1]
				if d == 1 && (n.Is(",") || n.Is(")")) {
					break
				}
				if n.Is("(") {
					d++
				} else if n.Is(")") {
					d--
				}
				end++
			}
			out = append(out, edit{toks[comma].Off, toks[end].End, ""})
			i = end
		}
	}

	return out
}

// dbArgEngines are the engines and table functions with a database argument (its
// index), which the server stores as a string literal (currentDatabase() of a table
// function is evaluated at CREATE).
var dbArgEngines = map[string]int{
	"Distributed": 1, "Buffer": 0, "Merge": 0,
	"merge": 0, "cluster": 1, "clusterAllReplicas": 1,
}

// remoteFunctions read another server: their database and qualified names are of that
// server, whatever they are called.
var remoteFunctions = map[string]bool{"remote": true, "remoteSecure": true}

func remoteAt(toks []sqlfile.Token, i int) bool {
	return toks[i].Kind == sqlfile.Word && remoteFunctions[toks[i].Text] &&
		i+1 < len(toks) && toks[i+1].Is("(")
}

func isDBArgEngine(name string) bool {
	_, ok := dbArgEngines[name]

	return ok
}

// engineArg returns the index of the token of argument n of the call whose arguments
// start at toks[i] when that argument is a single token, -1 otherwise.
func engineArg(toks []sqlfile.Token, i, n int) int {
	start, end := argRange(toks, i, n)
	if start >= 0 && end == start+1 {
		return start
	}

	return -1
}

// argRange returns the half-open token range of the argument, or -1, -1.
func argRange(toks []sqlfile.Token, i, n int) (int, int) {
	depth, arg, start := 0, 0, i
	for j := i; j < len(toks); j++ {
		switch {
		case toks[j].Is("("):
			depth++
		case toks[j].Is(")") && depth == 0, toks[j].Is(",") && depth == 0:
			if arg == n {
				return start, j
			}
			if toks[j].Is(")") {
				return -1, -1
			}
			arg++
			start = j + 1
		case toks[j].Is(")"):
			depth--
		}
	}

	return -1, -1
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

// qualifier reports whether toks[i:i+3] is db.name with name an object of the database.
func qualifier(toks []sqlfile.Token, i int, db string, objects map[string]bool) bool {
	if i+2 >= len(toks) || db == "" {
		return false
	}
	t, dot, name := toks[i], toks[i+1], toks[i+2]

	return t.IsName() && t.Value == db && dot.Is(".") && dot.Off == t.End && name.Off == dot.End &&
		name.IsName() && objects[name.Value] && !shadowedQualifier(toks, i, db)
}

// shadowedQualifier keeps ambiguous expressions when an explicit alias or CTE
// shadows the database name. This is deliberately not a SQL name resolver:
// clear object/relation positions (tablePosition) still qualify the database.
func shadowedQualifier(toks []sqlfile.Token, i int, db string) bool {
	if tablePosition(toks, i) {
		return false
	}
	for j, t := range toks {
		if !t.IsName() || t.Value != db {
			continue
		}
		if j > 0 && toks[j-1].Is("AS") && (j+1 == len(toks) || !toks[j+1].Is(".")) ||
			j+2 < len(toks) && toks[j+1].Is("AS") && toks[j+2].Is("(") || implicitAlias(toks, j) {
			return true
		}
	}

	return false
}

// tablePosition reports whether a qualified name at toks[i] can only be that of a table, a
// dictionary or a view, never a column: after FROM, JOIN, …, a further table of FROM, the
// first argument of dictGet, joinGet, … and the table of cluster().
func tablePosition(toks []sqlfile.Token, i int) bool {
	if i == 0 {
		return false
	}
	switch prev := toks[i-1]; {
	case prev.Is("JOIN"):
		return i < 2 || !toks[i-2].Is("ARRAY")
	case prev.Is("FROM"), prev.Is("TO"), prev.Is("TABLE"),
		prev.Is("VIEW"), prev.Is("DICTIONARY"), prev.Is("EXISTS"):
		return true
	case prev.Is(",") && listOf(toks, i-1).Is("FROM"):
		return true
	}

	return objectArg(toks, i)
}

// inTable reports whether toks[i:i+3] is db.name, name an object, on the right side of IN
// (the server prints x IN t as x IN (t)), where an expression has the alias db. It is the
// table unless the alias has a column of that name, which only the server knows: a file
// keeps it, a comparison takes it for the table. Where a table has the alias, it is a
// column (25.5 refuses one there, later releases do not).
func inTable(toks []sqlfile.Token, i int, db string, objects map[string]bool) bool {
	if i == 0 || i+2 >= len(toks) || !toks[i].IsName() || toks[i].Value != db || !toks[i+1].Is(".") ||
		!objects[toks[i+2].Value] || tableAlias(toks, db) {
		return false
	}

	return toks[i-1].Is("IN") ||
		toks[i-1].Is("(") && i > 1 && toks[i-2].Is("IN") && i+3 < len(toks) && toks[i+3].Is(")")
}

// tableAlias reports whether a table, a subquery, an array of ARRAY JOIN or a CTE of toks
// is called name.
func tableAlias(toks []sqlfile.Token, name string) bool {
	for j, t := range toks {
		if !t.IsName() || t.Value != name || j+1 < len(toks) && toks[j+1].Is(".") {
			continue
		}
		if j+2 < len(toks) && toks[j+1].Is("AS") && toks[j+2].Is("(") { // WITH name AS (
			return true
		}
		k := j - 1
		if k >= 0 && toks[k].Is("AS") {
			k--
		}
		if k = beforeTable(toks, k); k >= 0 && startsTable(toks, k) {
			return true
		}
	}

	return false
}

// startsTable reports whether a table of FROM or JOIN follows toks[k].
func startsTable(toks []sqlfile.Token, k int) bool {
	t := toks[k]
	if t.Is(",") {
		t = listOf(toks, k)
	}

	return t.Is("FROM") || t.Is("JOIN")
}

// beforeTable returns the index of the token before the table that ends at toks[k]: a
// name, db.name, a subquery or a call; -1 when there is none.
func beforeTable(toks []sqlfile.Token, k int) int {
	if k >= 0 && toks[k].Is(")") {
		if k = openingParen(toks, k) - 1; k < 0 || !toks[k].IsName() || toks[k].Is("FROM") || toks[k].Is("JOIN") {
			return k
		}
	}
	if k < 0 || !toks[k].IsName() {
		return -1
	}
	if k > 1 && toks[k-1].Is(".") {
		k -= 2
	}

	return k - 1
}

// openingParen returns the index of the parenthesis toks[k] closes, -1 without one.
func openingParen(toks []sqlfile.Token, k int) int {
	depth := 0
	for ; k >= 0; k-- {
		switch {
		case toks[k].Is(")"):
			depth++
		case toks[k].Is("("):
			if depth--; depth == 0 {
				return k
			}
		}
	}

	return -1
}

// listOf returns the FROM or JOIN whose list the comma toks[i] is in, the empty token in
// another list: before the comma are only names, aliases, calls and subqueries.
func listOf(toks []sqlfile.Token, i int) sqlfile.Token {
	for j := i - 1; j >= 0; j-- {
		switch t := toks[j]; {
		case t.Is(")"):
			j = openingParen(toks, j)
		case t.Is("FROM"), t.Is("JOIN"):
			return t
		case t.Is("SELECT"), t.Is("ON"), t.Is("USING"), t.Is("PREWHERE"), t.Is("WHERE"),
			t.Is("BY"), t.Is("HAVING"), t.Is("LIMIT"), !t.IsName() && !t.Is(".") && !t.Is(","):
			return sqlfile.Token{}
		}
	}

	return sqlfile.Token{}
}

// implicitAlias reports whether toks[j] is the alias, written without AS, of a table or a
// subquery of FROM or JOIN: FROM [db.]t a, JOIN (SELECT …) a, FROM x, t a.
func implicitAlias(toks []sqlfile.Token, j int) bool {
	if j == 0 || j+1 < len(toks) && toks[j+1].Is(".") {
		return false
	}
	k := j - 1
	switch {
	case toks[k].Is(")"):
		for depth := 0; k >= 0; k-- {
			switch {
			case toks[k].Is(")"):
				depth++
			case toks[k].Is("("):
				depth--
			}
			if depth == 0 {
				break
			}
		}
	case toks[k].IsName() && k >= 2 && toks[k-1].Is(".") && toks[k-2].IsName():
		k -= 2
	case !toks[k].IsName():
		return false
	}

	return k >= 1 && (toks[k-1].Is("FROM") || toks[k-1].Is("JOIN") || toks[k-1].Is(","))
}

// isQuotedCall reports whether toks[i] is `db.name` called as a function, name an object
// of the database: a parameterised-view call as 25.8+ prints it.
func isQuotedCall(toks []sqlfile.Token, i int, db string, objects map[string]bool) bool {
	t := toks[i]
	name, ok := strings.CutPrefix(t.Value, db+".")

	return ok && db != "" && t.Kind == sqlfile.Ident && objects[name] && i+1 < len(toks) &&
		toks[i+1].Is("(") && toks[i+1].Off == t.End
}

// normaliseString returns the normalised text of the string literal toks[i]; local, the
// dictionary source of the DDL reads this server (localSource).
func normaliseString(toks []sqlfile.Token, i int, db string, objects map[string]bool, local bool) string {
	t := toks[i]
	v := sqlfile.Unquote(t.Text)
	var prev sqlfile.Token
	if i > 0 {
		prev = toks[i-1]
	}
	switch {
	case (prev.Is("QUERY") || prev.Is("INVALIDATE_QUERY")) && !local:
		return sqlfile.QuoteString(collapse(v, "", objects))
	case prev.Is("QUERY") || prev.Is("INVALIDATE_QUERY"):
		return sqlfile.QuoteString(collapse(v, db, objects))
	case prev.Is("PASSWORD"):
		return PasswordPlaceholder
	case prev.Is("DB") && v == db && local:
		return DBPlaceholder
	}
	if name, ok := strings.CutPrefix(v, db+"."); ok && db != "" && objects[name] && objectArg(toks, i) {
		return sqlfile.QuoteString(name)
	}

	return t.Text
}

// collapse normalises the SQL of a dictionary query: qualifications with db of objects
// removed (and inside its string literals), a literal equal to db compared with a column
// database → '<db>' (databaseLiteral), comments dropped, every run of whitespace between
// tokens turned into one space. db is "" for a query of another server.
func collapse(query, db string, objects map[string]bool) string {
	toks := sqlfile.LexCode(query)
	remoteEnd := -1
	var (
		b       strings.Builder
		prevEnd int
		gap     bool
	)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.Off > prevEnd {
			gap = true
		}
		if i > remoteEnd && remoteAt(toks, i) {
			remoteEnd = sqlfile.ClosingParen(toks, i+1)
		}
		if i > remoteEnd && qualifier(toks, i, db, objects) {
			prevEnd = toks[i+1].End
			i++

			continue
		}
		if gap && b.Len() > 0 {
			b.WriteByte(' ')
		}
		text := t.Text
		if i > remoteEnd && t.IsQuoted() {
			text = normaliseString(toks, i, db, objects, true)
			if db != "" && sqlfile.Unquote(t.Text) == db && databaseLiteral(toks, i) {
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
// a replicated engine opening at toks[open], when both are string literals.
func keeperArgs(toks []sqlfile.Token, open int) []edit {
	path, replica, ok := sqlfile.KeeperArgs(toks, open)
	if !ok {
		return nil
	}

	return []edit{
		{toks[path].Off, toks[path].End, PathPlaceholder}, {toks[replica].Off, toks[replica].End, ReplicaPlaceholder},
	}
}

// ownDatabase is what ownNames rewrites: the names of the database db with the objects.
type ownDatabase struct {
	db      string
	objects map[string]bool
	// keep stands for the database (a schema file); "" makes the result canonical: name,
	// '<db>'.
	keep string
	// values: a literal of the SQL of a query equal to db, or to db.object, names the
	// database whatever its place. True only of a database whose name is not there by
	// chance (Canonicalizer.Scratch, '<db>' of a schema.lock): else it is data.
	values bool
}

// ownNames rewrites the names equal to the database that Normalise and Transform leave
// alone, as they may belong to another server: the DB of a dictionary source, the database
// of remote(), and in the SQL of a dictionary query what collapse rewrites in that of this
// server; with o.values also the literals that are data elsewhere.
func ownNames(ddl string, o ownDatabase) string { return o.rewrite(ddl, false) }

// rewrite is ownNames; query: text is the SQL of a query.
func (o ownDatabase) rewrite(text string, query bool) string {
	toks := sqlfile.LexCode(text)
	prefix := ""
	if o.keep != "" {
		prefix = o.keep + "."
	}
	var edits []edit
	remoteArg := -1
	for i, t := range toks {
		if remoteAt(toks, i) {
			remoteArg = engineArg(toks, i+2, 1)
		}
		switch {
		case qualifier(toks, i, o.db, o.objects), inTable(toks, i, o.db, o.objects):
			edits = append(edits, edit{t.Off, toks[i+2].Off, prefix})
		case t.Kind == sqlfile.String && i > 0:
			if s := o.literal(toks, i, query, i == remoteArg); s != t.Text {
				edits = append(edits, edit{t.Off, t.End, s})
			}
		}
	}

	return apply(text, edits)
}

// literal is the string literal toks[i] as rewrite writes it; remoteArg: it is the
// database of remote().
func (o ownDatabase) literal(toks []sqlfile.Token, i int, query, remoteArg bool) string {
	t, prev := toks[i], toks[i-1]
	v := sqlfile.Unquote(t.Text)
	name, named := strings.CutPrefix(v, o.db+".")
	switch {
	case !query && (prev.Is("QUERY") || prev.Is("INVALIDATE_QUERY")):
		q := o.rewrite(v, true)
		switch {
		case q == v:
			return t.Text
		case o.keep != "":
			return lineBreaks(sqlfile.QuoteString(q))
		}

		return sqlfile.QuoteString(q)
	case v == o.db && (prev.Is("DB") || remoteArg || query && (o.values || databaseLiteral(toks, i))):
		if o.keep == "" {
			return DBPlaceholder
		}

		return sqlfile.QuoteString(o.keep)
	case named && o.objects[name] && (remoteArg || query && (o.values || objectArg(toks, i))):
		if o.keep == "" {
			return sqlfile.QuoteString(name)
		}

		return sqlfile.QuoteString(o.keep + "." + name)
	}

	return t.Text
}

// databaseLiteral reports whether the string literal toks[i] of a query names a
// database: compared with the unqualified column database of a query that reads one table
// of the database system and nothing else (an INVALIDATE_QUERY of system.parts). In any
// other query a column database may be data, and its literal is kept.
func databaseLiteral(toks []sqlfile.Token, i int) bool {
	if i < 2 || !toks[i-1].Is("=") || !toks[i-2].IsName() || !strings.EqualFold(toks[i-2].Value, "database") ||
		i >= 3 && toks[i-3].Is(".") {
		return false
	}

	return systemQuery(toks, i)
}

// systemQuery recognizes the narrow system.parts predicate used for dictionary
// invalidation. Other system tables, projection aliases and ambiguous queries
// are not proof that database is the catalog column.
func systemQuery(toks []sqlfile.Token, literal int) bool {
	from := systemPartsFrom(toks)
	if from < 0 || literal < from+4 {
		return false
	}
	predicate := false
	for _, t := range toks[from+4 : literal] {
		switch {
		case t.Is("WHERE"), t.Is("PREWHERE"):
			predicate = true
		case t.Is("GROUP"), t.Is("ORDER"), t.Is("LIMIT"), t.Is("SETTINGS"), t.Is("HAVING"):
			return false
		case !predicate && (t.Is(",") || t.IsName() && strings.EqualFold(t.Value, "database")):
			return false
		}
	}

	return predicate
}

// systemPartsFrom locates the only FROM of a simple, unambiguous SELECT.
func systemPartsFrom(toks []sqlfile.Token) int {
	if len(toks) == 0 || !toks[0].Is("SELECT") {
		return -1
	}
	from := -1
	for j, t := range toks {
		switch {
		case t.Is("JOIN"), t.Is("WITH"), t.Is("UNION"), t.Is("ARRAY"), t.Is("SELECT") && j > 0:
			return -1
		case t.Is("FROM") && from >= 0:
			return -1
		case t.Is("FROM"):
			from = j
		case t.IsName() && strings.EqualFold(t.Value, "database") &&
			(from < 0 || j > 0 && toks[j-1].Is("AS")):
			return -1
		}
	}
	if from < 0 || !isSystemParts(toks[from+1:]) {
		return -1
	}

	return from
}

func isSystemParts(toks []sqlfile.Token) bool {
	return len(toks) >= 3 && toks[0].IsName() && toks[0].Value == "system" &&
		toks[1].Is(".") && toks[2].IsName() && toks[2].Value == "parts"
}

// objectArg reports whether toks[i], a string literal 'db.name' or a name, stands where a
// function takes an object: the first argument of one of a dictionary or a Join table
// (dictGet, dictHas, joinGet, …) or of the engine Dictionary, the table of cluster();
// another literal 'db.name' is data.
func objectArg(toks []sqlfile.Token, i int) bool {
	if clusterTable(toks, i) {
		return true
	}
	if i < 2 || !toks[i-1].Is("(") || toks[i-2].Kind != sqlfile.Word {
		return false
	}
	f := toks[i-2].Text

	return strings.HasPrefix(f, "dict") || strings.HasPrefix(f, "joinGet") || f == "Dictionary"
}

// clusterTable reports whether toks[i] starts the table of cluster() or
// clusterAllReplicas(), written in one argument: 'db.name', db.name.
func clusterTable(toks []sqlfile.Token, i int) bool {
	if i < 4 || !toks[i-1].Is(",") {
		return false
	}
	depth := 0
	for j := i - 2; j > 0; j-- {
		switch t := toks[j]; {
		case t.Is(")"):
			depth++
		case t.Is("(") && depth > 0:
			depth--
		case t.Is("("):
			return toks[j-1].Text == "cluster" || toks[j-1].Text == "clusterAllReplicas"
		case t.Is(",") && depth == 0:
			return false
		}
	}

	return false
}
