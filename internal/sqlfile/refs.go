package sqlfile

import (
	"strings"
)

// RefKind is why an object refers to another (docs/DESIGN.md, "Order").
type RefKind string

const (
	// RefSelect: FROM / JOIN / IN of a query, a call of a parameterised view.
	RefSelect RefKind = "ref"
	// RefTo: the TO target of a (refreshable) materialized view.
	RefTo RefKind = "to"
	// RefDict: dictGet* / dictHas / dictIsIn, dictionary(), the Dictionary engine.
	RefDict RefKind = "dict"
	// RefJoinGet: joinGet* of a Join table.
	RefJoinGet RefKind = "join_get"
	// RefSource: the TABLE or the QUERY of a CLICKHOUSE dictionary source.
	RefSource RefKind = "source"
	// RefDependsOn: DEPENDS ON of a refreshable materialized view.
	RefDependsOn RefKind = "depends_on"
	// RefEngine: the destination of a Buffer or Distributed table.
	RefEngine RefKind = "engine"
)

// Ref is a reference to an object. Database is "" when the name is unqualified.
// A name in a string literal ('db.name') is split at its first dot.
type Ref struct {
	Database string
	Name     string
	Kind     RefKind
	Line     int
	// Remote: named by a CLICKHOUSE dictionary source whose HOST is no loopback, so an
	// object of another server unless the server records it as a loading dependency.
	Remote bool
}

// Refusal is a reference the graph cannot see: its target is computed or matched by
// the server at query time (docs/DESIGN.md, "Order").
type Refusal struct {
	Line   int
	What   string
	Advice string
}

// Scan is what ScanRefs finds in a CREATE statement.
type Scan struct {
	Refs     []Ref
	Refusals []Refusal
	// Refresh is set for a refreshable materialized view, Append for one that refreshes
	// with APPEND; Empty for CREATE … EMPTY.
	Refresh, Append, Empty bool
	// Engine is the ENGINE of the statement header ("" without one; the engine of the
	// inner table of a materialized view without TO).
	Engine string
	// QueryRefs are the references of the QUERY of a dictionary source, also in Refs:
	// a table there without a database is looked up in the default database of the
	// user of the source, whatever its DB (rule dict_query_qualified).
	QueryRefs []Ref
}

const (
	adviceLiteral = "write the name as a string literal, or declare the object opaque (graph.opaque)"
	adviceMerge   = "list the tables explicitly, or declare the object opaque (graph.opaque)"
	adviceRemote  = "a table read through a remote table function is not ordered; " +
		"declare the object opaque (graph.opaque)"
)

// refusedTableFunctions read tables chosen at query time.
var refusedTableFunctions = map[string]string{
	"remote": adviceRemote, "remoteSecure": adviceRemote, "cluster": adviceRemote,
	"clusterAllReplicas": adviceRemote, "merge": adviceMerge,
}

// ScanRefs returns the references of a CREATE statement (the SQL of one object, as the
// server prints it or as written), with the references that cannot be resolved
// statically. The scan is lexical (docs/DESIGN.md, "Order"): strings and comments are
// skipped, names of common table expressions are not references, the QUERY of a
// CLICKHOUSE dictionary source is scanned as SQL.
func ScanRefs(src string) Scan {
	toks := LexCode(src)
	s := scanner{toks: toks, ctes: cteNames(toks)}
	s.header()
	s.body(RefSelect)

	return s.out
}

type scanner struct {
	toks []Token
	ctes map[string]bool
	out  Scan
}

func (s *scanner) at(i int) Token {
	if i < 0 || i >= len(s.toks) {
		return Token{}
	}

	return s.toks[i]
}

func (s *scanner) ref(db, name string, kind RefKind, line int) {
	s.out.Refs = append(s.out.Refs, Ref{Database: db, Name: name, Kind: kind, Line: line})
}

func (s *scanner) refuse(line int, what, advice string) {
	s.out.Refusals = append(s.out.Refusals, Refusal{Line: line, What: what, Advice: advice})
}

// header reads the clauses of a materialized view before its AS SELECT: REFRESH,
// DEPENDS ON, TO, EMPTY; and the ENGINE of a table.
func (s *scanner) header() {
	if !s.at(0).Is(kwCreate) {
		return
	}
	depth := 0
	for i := 1; i < len(s.toks); i++ {
		t := s.toks[i]
		switch {
		case t.Is("("):
			depth++
		case t.Is(")"):
			depth--
		}
		if depth != 0 {
			continue
		}
		switch {
		case t.Is("AS") && startsQuery(s.toks, i+1):
			return
		case t.Is("REFRESH"):
			s.out.Refresh = true
		case t.Is("APPEND") && s.out.Refresh:
			s.out.Append = true
		case t.Is("EMPTY"):
			s.out.Empty = true
		case t.Is("DEPENDS") && s.at(i+1).Is("ON"):
			i = s.nameList(i+2, RefDependsOn)
		case t.Is("TO") && s.at(i+1).IsName() && !s.at(i+1).Is("DISK") && !s.at(i+1).Is("VOLUME"):
			db, name, n := s.name(i + 1)
			s.ref(db, name, RefTo, t.Line)
			i = n - 1
		case t.Is("ENGINE") && s.at(i+1).Is("="):
			s.out.Engine = s.at(i + 2).Value
			s.engine(i + 2)
		}
	}
}

// startsQuery reports whether a query (SELECT, WITH or a parenthesised one) starts at i.
func startsQuery(toks []Token, i int) bool {
	for ; i < len(toks) && toks[i].Is("("); i++ {
	}

	return i < len(toks) && (toks[i].Is("SELECT") || toks[i].Is("WITH"))
}

// nameList reads `name [, name …]` at i and returns the index after it.
func (s *scanner) nameList(i int, kind RefKind) int {
	for s.at(i).IsName() {
		db, name, n := s.name(i)
		s.ref(db, name, kind, s.at(i).Line)
		i = n
		if !s.at(i).Is(",") {
			break
		}
		i++
	}

	return i - 1
}

// name reads `name` or `db.name` at i and returns the index after it.
func (s *scanner) name(i int) (string, string, int) {
	first := s.at(i).Value
	if s.at(i+1).Is(".") && s.at(i+2).IsName() {
		return first, s.at(i + 2).Value, i + 3
	}

	return "", first, i + 1
}

// engine reads the destination of ENGINE = Buffer | Distributed | Dictionary and
// refuses Merge.
func (s *scanner) engine(i int) {
	t := s.at(i)
	if !s.at(i + 1).Is("(") {
		return
	}
	args := s.args(i + 1)
	switch t.Value {
	case "Buffer":
		s.engineRef(t.Value, args, 0, 1, t.Line)
	case "Distributed":
		s.engineRef(t.Value, args, 1, 2, t.Line)
	case "Dictionary":
		if len(args) > 0 {
			if v, ok := s.literalName(args[0]); ok {
				db, name := splitName(v)
				s.ref(db, name, RefDict, t.Line)
			} else {
				s.refuse(t.Line, "Dictionary engine with a computed name", adviceLiteral)
			}
		}
	case "Merge":
		s.refuse(t.Line, "Merge engine (its tables are matched by a regular expression)", adviceMerge)
	}
}

// engineRef records the database and table of the engine arguments at db and table.
func (s *scanner) engineRef(engine string, args [][]Token, db, table, line int) {
	if len(args) <= table {
		return
	}
	d, okDB := s.databaseArg(args[db])
	n, okName := s.literalName(args[table])
	if !okDB || !okName {
		s.refuse(line, engine+" engine with a computed database or table", adviceLiteral)

		return
	}
	s.ref(d, n, RefEngine, line)
}

// databaseArg returns the database of an engine argument: a name, a string or
// currentDatabase() ("").
func (s *scanner) databaseArg(arg []Token) (string, bool) {
	if len(arg) == 3 && arg[0].Kind == Word && strings.EqualFold(arg[0].Text, "currentDatabase") &&
		arg[1].Is("(") && arg[2].Is(")") {
		return "", true
	}

	return s.literalName(arg)
}

// literalName returns the value of an argument that is one name, `db.name` or one
// string.
func (s *scanner) literalName(arg []Token) (string, bool) {
	if len(arg) == 3 && arg[0].IsName() && arg[1].Is(".") && arg[2].IsName() {
		return arg[0].Value + "." + arg[2].Value, true
	}
	if len(arg) != 1 {
		return "", false
	}
	switch arg[0].Kind {
	case Word, Ident:
		return arg[0].Value, true
	case String:
		return stringValue(arg[0]), true
	default:
		return "", false
	}
}

// args splits the arguments of the call whose "(" is at i, at depth 1.
func (s *scanner) args(i int) [][]Token {
	var out [][]Token
	var cur []Token
	depth := 0
	for ; i < len(s.toks); i++ {
		t := s.toks[i]
		switch {
		case t.Is("(") || t.Is("["):
			depth++
			if depth == 1 {
				continue
			}
		case t.Is(")") || t.Is("]"):
			depth--
			if depth == 0 {
				return append(out, cur)
			}
		case t.Is(",") && depth == 1:
			out = append(out, cur)
			cur = nil

			continue
		}
		cur = append(cur, t)
	}

	return append(out, cur)
}

// body scans every token for table positions (FROM, JOIN, IN), calls naming objects
// and dictionary sources. kind is the kind of table positions (RefSource inside the
// QUERY of a dictionary source).
func (s *scanner) body(kind RefKind) {
	// query[d] is whether the parenthesis at depth d holds a query (not the arguments of
	// a call such as EXTRACT(DAY FROM d) or trim(BOTH ' ' FROM s)).
	query := []bool{true}
	for i, t := range s.toks {
		switch {
		case t.Is("("):
			query = append(query, startsQuery(s.toks, i))
		case t.Is(")") && len(query) > 1:
			query = query[:len(query)-1]
		case t.Kind == Word:
			s.word(i, kind, query[len(query)-1])
		}
	}
}

// word looks at the word at i: a table position (FROM, JOIN in a query; IN), a
// dictionary source, a call naming an object.
func (s *scanner) word(i int, kind RefKind, inQuery bool) {
	t := s.toks[i]
	switch {
	case t.Is("FROM") && inQuery:
		s.fromList(i+1, kind)
	case t.Is("JOIN") && !arrayJoin(s.toks, i) && inQuery:
		s.table(i+1, kind)
	case t.Is("IN") && s.inTable(i+1):
		s.table(i+1, kind)
	case t.Is("IN") && s.at(i+1).Is("(") && s.inTable(i+2) && s.at(s.nameEnd(i+2)).Is(")"):
		s.table(i+2, kind) // IN (db.t): the server prints a table in parentheses
	case t.Is("SOURCE") && s.at(i+1).Is("(") && s.at(i+2).Is("CLICKHOUSE") && s.at(i+3).Is("("):
		s.source(i + 3)
	case s.at(i+1).Is("(") && !s.at(i-1).Is("."):
		s.call(i)
	}
}

// nameEnd returns the index after the [db.]name at i.
func (s *scanner) nameEnd(i int) int {
	_, _, n := s.name(i)

	return n
}

// inTable reports whether a table name ([db.]name, not a call) follows IN at i.
func (s *scanner) inTable(i int) bool {
	if !s.at(i).IsName() {
		return false
	}
	_, _, n := s.name(i)

	return !s.at(n).Is("(")
}

// arrayJoin reports whether the JOIN at i is ARRAY JOIN (not a table).
func arrayJoin(toks []Token, i int) bool { return i > 0 && toks[i-1].Is("ARRAY") }

// fromList reads the comma-separated table expressions of a FROM clause at i (old
// style joins); subqueries among them are scanned by body.
func (s *scanner) fromList(i int, kind RefKind) {
	for {
		s.table(i, kind)
		i = s.skipTableExpr(i)
		if !s.at(i).Is(",") {
			return
		}
		i++
	}
}

// clauseWords end a table expression; any other word after it is an alias.
var clauseWords = map[string]bool{
	"WHERE": true, "PREWHERE": true, "GROUP": true, "ORDER": true, "HAVING": true, "LIMIT": true,
	"SETTINGS": true, "UNION": true, "EXCEPT": true, "INTERSECT": true, "JOIN": true, "LEFT": true,
	"RIGHT": true, "INNER": true, "FULL": true, "CROSS": true, "ANY": true, "ALL": true, "ASOF": true,
	"SEMI": true, "ANTI": true, "GLOBAL": true, "ARRAY": true, "ON": true, "USING": true, "FINAL": true,
	"SAMPLE": true, "WINDOW": true, "QUALIFY": true, "FORMAT": true, "OFFSET": true, "INTO": true,
	"PASTE": true,
}

// skipTableExpr returns the index after the table expression at i and its alias.
func (s *scanner) skipTableExpr(i int) int {
	switch {
	case s.at(i).Is("("):
		i = s.closing(i) + 1
	case s.at(i).IsName():
		_, _, i = s.name(i)
		if s.at(i).Is("(") {
			i = s.closing(i) + 1
		}
	default:
		return i
	}
	if s.at(i).Is("AS") {
		return i + 2
	}
	if t := s.at(i); t.IsName() && (t.Kind != Word || !clauseWords[strings.ToUpper(t.Text)]) {
		return i + 1
	}

	return i
}

// closing returns the index of the parenthesis closing the one at i.
func (s *scanner) closing(i int) int {
	depth := 0
	for ; i < len(s.toks); i++ {
		switch {
		case s.toks[i].Is("("):
			depth++
		case s.toks[i].Is(")"):
			depth--
			if depth == 0 {
				return i
			}
		}
	}

	return i
}

// table reads a table position at i: a subquery (scanned by body), a table function or
// a [db.]name.
func (s *scanner) table(i int, kind RefKind) {
	t := s.at(i)
	if !t.IsName() {
		return
	}
	db, name, n := s.name(i)
	if s.at(n).Is("(") {
		s.tableFunction(db, name, kind, t.Line)

		return
	}
	if db == "" && s.ctes[name] {
		return
	}
	s.ref(db, name, kind, t.Line)
}

// tableFunction records a call in a table position: a parameterised view or a table
// function (kept by the caller only when an object of that name exists).
func (s *scanner) tableFunction(db, name string, kind RefKind, line int) {
	if db == "" && strings.Contains(name, ".") {
		db, name = splitName(name) // 25.8 prints `db.pv`(…) for a qualified call
	}
	if db == "" {
		if advice, ok := refusedTableFunctions[name]; ok {
			s.refuse(line, "table function "+name+"()", advice)

			return
		}
		if name == "dictionary" || name == "view" || name == "viewIfPermitted" {
			return // dictionary() by call, view() by body
		}
	}
	s.ref(db, name, kind, line)
}

// call checks a call at i whose first argument names a dictionary or a Join table.
func (s *scanner) call(i int) {
	t := s.at(i)
	fn := t.Text
	var kind RefKind
	switch {
	case fn == "dictionary" || strings.HasPrefix(fn, "dictGet") || strings.HasPrefix(fn, "dictHas") ||
		strings.HasPrefix(fn, "dictIsIn"):
		kind = RefDict
	case strings.HasPrefix(fn, "joinGet"):
		kind = RefJoinGet
	default:
		return
	}
	args := s.args(i + 1)
	if len(args) == 0 || len(args[0]) == 0 {
		return
	}
	if len(args[0]) != 1 || args[0][0].Kind != String {
		s.refuse(t.Line, fn+"() with a computed name", adviceLiteral)

		return
	}
	db, name := splitName(stringValue(args[0][0]))
	s.ref(db, name, kind, t.Line)
}

// source reads the CLICKHOUSE source whose "(" is at i; with a HOST that is no loopback,
// its references are Remote, and what cannot be resolved there is not refused: no order
// depends on another server.
func (s *scanner) source(i int) {
	refs, refusals := len(s.out.Refs), len(s.out.Refusals)
	s.localSource(i)
	if !remoteSource(s.toks, i) {
		return
	}
	for k := range s.out.Refs[refs:] {
		s.out.Refs[refs+k].Remote = true
	}
	s.out.Refusals = s.out.Refusals[:refusals]
}

// localSource reads `CLICKHOUSE(… DB 'd' TABLE 't' QUERY '…')` whose "(" is at i.
func (s *scanner) localSource(i int) {
	var db, table string
	line := s.at(i).Line
	depth := 0
	for ; i < len(s.toks); i++ {
		t := s.toks[i]
		switch {
		case t.Is("("):
			depth++
		case t.Is(")"):
			depth--
		}
		if depth == 0 {
			break
		}
		if depth != 1 || t.Kind != Word {
			continue
		}
		v := s.at(i + 1)
		switch strings.ToUpper(t.Text) {
		case "DB":
			db = argValue(v)
		case kwTable:
			table = argValue(v)
		case "QUERY":
			if v.Kind == String {
				s.query(stringValue(v), v.Line)
			}
		}
	}
	if table != "" {
		s.ref(db, table, RefSource, line)
	}
}

// remoteSource reports whether the CLICKHOUSE source whose "(" is at i names a HOST that
// is no loopback. It may still be a name of this server: only the server tells
// (system.tables.loading_dependencies_table).
func remoteSource(toks []Token, i int) bool {
	for _, f := range sourceFields(toks, i) {
		if strings.EqualFold(toks[f[0]].Value, "HOST") {
			return remoteHost(argValue(toks[f[1]]))
		}
	}

	return false
}

// remoteHost reports whether an address, with or without a port, is known and is no loopback.
func remoteHost(address string) bool {
	host := strings.ToLower(address)
	if strings.Count(host, ":") == 1 {
		host, _, _ = strings.Cut(host, ":")
	}
	switch host {
	case "", "localhost", "127.0.0.1", "::1":
		return false
	default:
		return !strings.Contains(host, "${") // unknown before the variable has its value
	}
}

// RemoteSource is the CLICKHOUSE source of a dictionary whose HOST is no loopback. It may
// still be this server by another name: only the server tells.
type RemoteSource struct{ DB, Table, Query string }

// RemoteSourceOf returns the RemoteSource of a dictionary, nil for any other DDL.
func RemoteSourceOf(ddl string) *RemoteSource {
	toks := LexCode(ddl)
	for i := 0; i+1 < len(toks); i++ {
		if !toks[i].Is("CLICKHOUSE") || !toks[i+1].Is("(") || !remoteSource(toks, i+1) {
			continue
		}
		out := &RemoteSource{}
		for _, f := range sourceFields(toks, i+1) {
			v := argValue(toks[f[1]])
			switch strings.ToUpper(toks[f[0]].Value) {
			case "DB":
				out.DB = v
			case "TABLE":
				out.Table = v
			case "QUERY":
				out.Query = v
			}
		}

		return out
	}

	return nil
}

// RemoteCalls returns the calls of the table functions remote and remoteSecure in ddl
// whose address is no loopback.
func RemoteCalls(ddl string) []string {
	toks := LexCode(ddl)
	var out []string
	for i := 0; i+2 < len(toks); i++ {
		remote := (toks[i].Is("remote") || toks[i].Is("remoteSecure")) && toks[i+1].Is("(")
		if remote && remoteHost(argValue(toks[i+2])) {
			if end := closingParen(toks, i+1); end < len(toks) {
				out = append(out, ddl[toks[i].Off:toks[end].End])
			}
		}
	}

	return out
}

// NamesDatabase reports whether sql names the database db: before a dot, or as a whole
// string literal.
func NamesDatabase(sql, db string) bool {
	toks := Lex(sql)
	for i, t := range toks {
		if t.IsQuoted() && Unquote(t.Text) == db || t.IsName() &&
			(t.Value == db && i+1 < len(toks) && toks[i+1].Is(".") || strings.HasPrefix(t.Value, db+".")) {
			return true
		}
	}

	return false
}

// query scans the QUERY of a dictionary source; its references and refusals are
// reported at line.
func (s *scanner) query(sql string, line int) {
	inner := ScanRefs(sql)
	for _, r := range inner.Refs {
		if r.Kind == RefSelect {
			r.Kind = RefSource
		}
		r.Line = line
		s.out.Refs = append(s.out.Refs, r)
		s.out.QueryRefs = append(s.out.QueryRefs, r)
	}
	for _, r := range inner.Refusals {
		r.Line = line
		s.out.Refusals = append(s.out.Refusals, r)
	}
}

func argValue(t Token) string {
	switch t.Kind {
	case String:
		return stringValue(t)
	case Word, Ident:
		return t.Value
	default:
		return ""
	}
}

// cteNames returns the names of common table expressions: `name AS (SELECT …)`.
func cteNames(toks []Token) map[string]bool {
	out := make(map[string]bool)
	for i := 0; i+2 < len(toks); i++ {
		if toks[i].IsName() && toks[i+1].Is("AS") && toks[i+2].Is("(") && startsQuery(toks, i+2) {
			out[toks[i].Value] = true
		}
	}

	return out
}

// splitName splits 'db.name' at its first dot.
func splitName(v string) (string, string) {
	if db, name, ok := strings.Cut(v, "."); ok && db != "" && name != "" {
		return db, name
	}

	return "", v
}

// stringValue returns the value of a String token: quotes removed, backslash escapes
// and doubled quotes resolved. A heredoc is returned without its tags.
func stringValue(t Token) string {
	s := t.Text
	if strings.HasPrefix(s, "$") {
		if i := strings.Index(s[1:], "$"); i >= 0 {
			tag := s[:i+2]

			return strings.TrimSuffix(strings.TrimPrefix(s, tag), tag)
		}
	}
	return Unquote(s)
}
