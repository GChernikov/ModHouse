package ddl

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// OmitReplicatedArgs is the value of TransformOptions.ReplicatedArgs (dump.replicated_args)
// that leaves out the path and replica arguments equal to the server's defaults.
const OmitReplicatedArgs = "omit"

// LockDDL is the canonical DDL as an entry of schema.lock: a literal ${ escaped.
func LockDDL(canonical string) string {
	return strings.ReplaceAll(canonical, "${", "$${")
}

// TransformOptions configure Transform.
type TransformOptions struct {
	// Scratch: DB is a database modhouse created under a random name, so every name equal
	// to it is the database (ownNames).
	Scratch bool
	// DB is the database the DDL was read from, Objects its objects.
	DB      string
	Objects map[string]bool
	// OnCluster is the cluster for ON CLUSTER; "" adds none.
	OnCluster string
	// ReplicatedArgs replaces the path and replica arguments of replicated engines,
	// e.g. "'/clickhouse/{cluster}/{shard}/{database}/{table}-{uuid}', '{replica}'".
	// OmitReplicatedArgs ("omit") leaves out the arguments equal to DefaultReplica* and
	// keeps the others as reported. Empty keeps them as reported, with the database name
	// in the path replaced by {database}.
	ReplicatedArgs string
	// DefaultReplicaPath and DefaultReplicaName are the server settings
	// default_replica_path and default_replica_name.
	DefaultReplicaPath string
	DefaultReplicaName string
	// Defined are the path and replica arguments as the statement that defined the
	// object wrote them (schema refresh; sqlfile.ReplicatedArgs), "" when it left them
	// out. They replace the reported ones, and ReplicatedArgs is not applied. Nil (no
	// such statement) applies ReplicatedArgs.
	Defined *string
	// DatabaseVar is the variable for references to DB inside string literals
	// (dictionary DB '...', qualified names in dictionary queries), e.g. CLICKHOUSE_DB.
	// Empty keeps them: they cannot be stripped like the qualifiers outside literals,
	// because a dictionary query does not resolve unqualified names in its DB.
	DatabaseVar string
	// Name is the name of the object (the header is found by it).
	Name string
}

// Transform turns SHOW CREATE output into the content of a schema file
// (docs/spec/CLI.md, "schema dump", built-in transforms), on the tokens of the DDL by the rules
// of Normalise: a qualifier is the database only where it qualifies an object of the
// database.
func Transform(raw string, o TransformOptions) string {
	// Literal ${ in the DDL must survive variable substitution.
	ddl := strings.ReplaceAll(strings.TrimSpace(raw), "${", "$${")
	ddl = transformTokens(ddl, o)
	if o.Scratch && o.DatabaseVar != "" {
		ddl = ownNames(ddl, ownDatabase{db: o.DB, objects: o.Objects, keep: "${" + o.DatabaseVar + "}", values: true})
	}
	ddl = header(ddl, o.Name, o.OnCluster)

	return ddl + ";\n"
}

// NamesDatabase reports whether ddl, a schema file as Transform writes it without a
// database variable, still names the database db where Transform would write the
// variable (a string literal, a call of a parameterised view): a dump without
// dump.database_var would keep the source database there.
func NamesDatabase(ddl, db string, objects map[string]bool, name string) bool {
	o := TransformOptions{DB: db, Objects: objects, Name: name}
	probe := o
	probe.DatabaseVar = "MODHOUSE_DATABASE_PROBE"

	return transformTokens(ddl, probe) != transformTokens(ddl, o)
}

// transformTokens: the database of objects outside literals stripped (kept before a
// call: a parameterised view called by its bare name resolves against the default
// database in a refreshable view on 25.5, SERVER_FACTS), references to the database
// inside literals turned into ${DatabaseVar}, \n escapes of literals written as line
// breaks (ClickHouse prints multi-line dictionary queries escaped), the Keeper
// arguments of replicated engines and DEFINER as in Normalise.
func transformTokens(ddl string, o TransformOptions) string {
	db, keep := o.DB, o.DB
	if o.DatabaseVar != "" {
		keep = "${" + o.DatabaseVar + "}"
	}
	if o.Name != "" && !o.Objects[o.Name] {
		o.Objects = maps.Clone(o.Objects)
		if o.Objects == nil {
			o.Objects = map[string]bool{}
		}
		o.Objects[o.Name] = true
	}
	toks, local := sqlfile.LexCode(ddl), localSource(ddl)
	var edits []edit
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch constructAt(toks, i, db, o.Objects) {
		case qualifiedName:
			edits = append(edits, unqualify(toks, i, db, keep)...)
			i += 2
		case quotedCall:
			name := strings.TrimPrefix(t.Value, db+".")
			edits = append(edits, edit{t.Off, t.End, sqlfile.QuoteName(keep + "." + name)})
		case quotedString: // the database argument of dbArgEngine too (dumpString)
			if s := dumpString(toks, i, db, keep, o.Objects, local); s != t.Text {
				edits = append(edits, edit{t.Off, t.End, s})
			}
		case remoteCall:
			i = sqlfile.ClosingParen(toks, i+1)
		case definerClause:
			e, n := definer(toks, i)
			edits = append(edits, e)
			i += n - 1
		case replicatedEngine:
			edits = append(edits, replicatedArgs(toks, i+1, o)...)
			i += 4
		case plain, dbArgEngine:
		}
	}
	slices.SortFunc(edits, func(a, b edit) int { return cmp.Compare(a.off, b.off) })

	return apply(ddl, edits)
}

// unqualify strips the database of db.name at toks[i]; before a call it becomes keep
// instead.
func unqualify(toks []sqlfile.Token, i int, db, keep string) []edit {
	switch {
	case i+3 >= len(toks) || !toks[i+3].Is("(") || toks[i+3].Off != toks[i+2].End:
		return []edit{{toks[i].Off, toks[i+2].Off, ""}}
	case keep != db && toks[i].Kind == sqlfile.Ident:
		return []edit{{toks[i].Off, toks[i].End, "`" + keep + "`"}} // a name of any database
	case keep != db:
		return []edit{{toks[i].Off, toks[i].End, keep}}
	default:
		return nil
	}
}

// dumpString returns the text of the string literal toks[i] in a schema file: the
// database (keep) where the literal names it in the position of a database (DB 'db' of a
// source of this server, the database argument of Distributed, Buffer, Merge, …), an
// object of the database 'db.name' (dictGet), and in the SQL of a query of a source of
// this server (local, localSource: qualifiers and databaseLiteral); \n escapes written as
// line breaks.
func dumpString(toks []sqlfile.Token, i int, db, keep string, objects map[string]bool, local bool) string {
	t := toks[i]
	v := sqlfile.Unquote(t.Text)
	var prev sqlfile.Token
	if i > 0 {
		prev = toks[i-1]
	}
	switch {
	case db == "" || keep == db:
	case (prev.Is("QUERY") || prev.Is("INVALIDATE_QUERY")) && local:
		return lineBreaks(sqlfile.QuoteString(dumpQuery(v, db, keep, objects)))
	case prev.Is("QUERY") || prev.Is("INVALIDATE_QUERY"):
	case v == db && (prev.Is("DB") && local || databaseArg(toks, i)):
		return sqlfile.QuoteString(keep)
	}
	if name, ok := strings.CutPrefix(v, db+"."); ok && db != "" && keep != db && objects[name] && objectArg(toks, i) {
		return sqlfile.QuoteString(keep + "." + name)
	}

	return lineBreaks(t.Text)
}

// dumpQuery rewrites the SQL of a dictionary query: a qualifier with the database of an
// object, a literal 'db.name' of objectArg and a literal equal to the database compared
// with a column database (databaseLiteral) become the database variable (keep).
func dumpQuery(query, db, keep string, objects map[string]bool) string {
	toks := sqlfile.LexCode(query)
	var edits []edit
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if sqlfile.RemoteCall(toks, i) {
			i = sqlfile.ClosingParen(toks, i+1)
			continue
		}
		name, named := strings.CutPrefix(sqlfile.Unquote(t.Text), db+".")
		switch {
		case qualifier(toks, i, db, objects) && t.Kind == sqlfile.Ident:
			edits = append(edits, edit{t.Off, t.End, "`" + keep + "`"})
		case qualifier(toks, i, db, objects):
			edits = append(edits, edit{t.Off, t.End, keep})
		case t.IsQuoted() && sqlfile.Unquote(t.Text) == db && databaseLiteral(toks, i):
			edits = append(edits, edit{t.Off, t.End, sqlfile.QuoteString(keep)})
		case t.IsQuoted() && named && objects[name] && objectArg(toks, i):
			edits = append(edits, edit{t.Off, t.End, sqlfile.QuoteString(keep + "." + name)})
		}
	}

	return apply(query, edits)
}

// databaseArg reports whether the string literal toks[i] is the database argument of a
// Distributed, Buffer or Merge engine or of a table function (dbArgEngines).
func databaseArg(toks []sqlfile.Token, i int) bool {
	for j := i - 1; j > 0; j-- {
		if !toks[j].Is("(") {
			continue
		}
		if n, ok := dbArgEngines[toks[j-1].Text]; ok && toks[j-1].Kind == sqlfile.Word {
			return engineArg(toks, j+1, n) == i
		}

		return false
	}

	return false
}

// lineBreaks writes the \n escapes of a literal as line breaks (\\n, an escaped
// backslash before n, stays).
func lineBreaks(lit string) string {
	if !strings.Contains(lit, `\n`) {
		return lit
	}
	var b strings.Builder
	for j := 0; j < len(lit); j++ {
		switch {
		case lit[j] == '\\' && j+1 < len(lit) && lit[j+1] == 'n':
			b.WriteByte('\n')
			j++
		case lit[j] == '\\' && j+1 < len(lit):
			b.WriteString(lit[j : j+2])
			j++
		default:
			b.WriteByte(lit[j])
		}
	}

	return b.String()
}

// replicatedArgs rewrites the Keeper path and replica name of a replicated engine
// whose arguments open at toks[open], when both are string literals: by o.Defined,
// else by o.ReplicatedArgs (a template, or OmitReplicatedArgs); otherwise the database
// name in the path becomes {database}. Left out, `Engine('p', 'r')` becomes `Engine`
// and `Engine('p', 'r', v)` becomes `Engine(v)`.
func replicatedArgs(toks []sqlfile.Token, open int, o TransformOptions) []edit {
	p, r, ok := sqlfile.KeeperArgs(toks, open)
	if !ok {
		return nil
	}
	path, replica, after := toks[p], toks[r], toks[r+1]
	omit := func() []edit {
		if after.Is(")") {
			return []edit{{toks[open].Off, after.End, ""}}
		}
		if open+5 >= len(toks) {
			return nil
		}

		return []edit{{path.Off, toks[open+5].Off, ""}}
	}
	v := sqlfile.Unquote(path.Text)
	switch {
	case o.Defined != nil && *o.Defined == "":
		return omit()
	case o.Defined != nil:
		return []edit{{path.Off, replica.End, *o.Defined}}
	case o.ReplicatedArgs == OmitReplicatedArgs:
		if isDefault(v, sqlfile.Unquote(replica.Text), o) {
			return omit()
		}
	case o.ReplicatedArgs != "":
		return []edit{{path.Off, replica.End, o.ReplicatedArgs}}
	}
	if o.DB == "" || !strings.Contains(v, "/"+o.DB+"/") {
		return nil
	}

	return []edit{{path.Off, path.End, sqlfile.QuoteString(strings.ReplaceAll(v, "/"+o.DB+"/", "/{database}/"))}}
}

// isDefault reports whether the reported path and replica are o.DefaultReplicaPath and
// o.DefaultReplicaName, in which the server has expanded {database} and {table} when it
// created the object.
func isDefault(path, replica string, o TransformOptions) bool {
	if o.DefaultReplicaPath == "" {
		return false
	}
	expand := strings.NewReplacer("{database}", o.DB, "{table}", o.Name).Replace

	return path == expand(o.DefaultReplicaPath) && replica == expand(o.DefaultReplicaName)
}

// header makes the CREATE of a dump re-runnable: OR REPLACE for a plain view, IF NOT
// EXISTS for any other kind (also kinds modhouse does not model), and ON CLUSTER after
// the name when cluster is set. The name is found by the lexer, not by a list of kinds.
func header(ddl, name, cluster string) string {
	sts := sqlfile.Statements(ddl)
	if len(sts) == 0 {
		return ddl
	}
	c, ok := sqlfile.ParseCreateOf(sts[0], name)
	if !ok {
		return ddl
	}
	var before, after string
	switch {
	case c.Kind == sqlfile.View && !c.OrReplace:
		ddl = ddl[:c.At] + "OR REPLACE " + ddl[c.At:]
		c.Off += len("OR REPLACE ")
		c.End += len("OR REPLACE ")
	case c.Kind != sqlfile.View && !c.IfNotExists && !c.OrReplace:
		before = "IF NOT EXISTS "
	}
	if cluster != "" && !c.OnCluster {
		after = " ON CLUSTER " + sqlfile.QuoteString(cluster)
	}

	return ddl[:c.Off] + before + ddl[c.Off:c.End] + after + ddl[c.End:]
}

// BareCreate returns the CREATE of name in ddl, a schema file, as the server would show it:
// without OR REPLACE, IF NOT EXISTS and ON CLUSTER. It reports false without one.
func BareCreate(ddl, name string) (string, bool) {
	sts := sqlfile.Statements(ddl)
	if len(sts) == 0 {
		return "", false
	}
	c, ok := sqlfile.ParseCreateOf(sts[0], name)
	if !ok {
		return "", false
	}
	kind, after := ddl[c.At:c.Off], ddl[c.End:]
	for _, t := range sqlfile.LexCode(kind) {
		if t.Is("IF") {
			kind = kind[:t.Off]
		}
	}
	for i, toks := 0, sqlfile.LexCode(after); i < len(toks); i++ {
		if toks[i].Is(";") {
			after = after[:toks[i].Off]

			break
		}
	}
	if toks := sqlfile.LexCode(after); c.OnCluster && len(toks) > 2 {
		after = after[toks[2].End:]
	}

	return "CREATE " + kind + ddl[c.Off:c.End] + after, true
}

// WithKeeperArgs returns ddl, a CREATE, with the path and replica arguments a replicated
// engine leaves out, as canonical DDL has them.
func WithKeeperArgs(ddl string) string {
	toks := sqlfile.LexCode(ddl)
	for i := 2; i < len(toks); i++ {
		if !toks[i-2].Is("ENGINE") || !replicatedEngineRe.MatchString(toks[i].Text) {
			continue
		}
		const args = PathPlaceholder + ", " + ReplicaPlaceholder
		switch {
		case i+1 >= len(toks) || !toks[i+1].Is("("):
			return ddl[:toks[i].End] + "(" + args + ")" + ddl[toks[i].End:]
		case toks[i+2].Is(")"):
			return ddl[:toks[i+1].End] + args + ddl[toks[i+1].End:]
		}
		if _, _, ok := sqlfile.KeeperArgs(toks, i+1); !ok {
			return ddl[:toks[i+1].End] + args + ", " + ddl[toks[i+1].End:]
		}
	}

	return ddl
}

// OnCluster adds ON CLUSTER cluster after the name of the CREATE of name in ddl when it
// has none.
func OnCluster(ddl, name, cluster string) string {
	sts := sqlfile.Statements(ddl)
	if cluster == "" || len(sts) == 0 {
		return ddl
	}
	c, ok := sqlfile.ParseCreateOf(sts[0], name)
	if !ok || c.OnCluster {
		return ddl
	}

	return ddl[:c.End] + " ON CLUSTER " + sqlfile.QuoteString(cluster) + ddl[c.End:]
}

// CheckByHand returns why ddl, a schema file, needs a look of the author: it reads another
// server in SQL a dump writes no variable into (the database of remote() or an expression in
// cluster(), the query of a dictionary source not of this server), or still has the name of
// the dumped database db, which a dump does not tell from data, an alias or a database of
// another server. "" when neither; a variable the author wrote there settles it.
func CheckByHand(ddl, db string) string {
	named := fmt.Sprintf("still has the name of the dumped database, %s: write the database variable there if it is "+
		"this database", db)
	const foreign = "reads another server (remote(), cluster() or the query of a dictionary source) and names what " +
		"it reads there: if that differs between environments, read it through a named collection or a Distributed " +
		"table, or write a variable there (the rule placeholder_place needs an allow for it)"
	toks, local := sqlfile.LexCode(ddl), localSource(ddl)
	why := ""
	for i, t := range toks {
		switch {
		case remoteLiteral(ddl, toks, i):
			return foreign
		case i > 0 && t.IsQuoted() && (toks[i-1].Is("QUERY") || toks[i-1].Is("INVALIDATE_QUERY")):
			if !local && !strings.Contains(t.Text, "${") {
				return foreign
			}
			switch in := CheckByHand(sqlfile.Unquote(t.Text), db); in {
			case "":
			case foreign:
				return foreign
			default:
				why = named
			}
		case hasName(toks, i, db):
			why = named
		}
	}

	return why
}

// remoteLiteral reports whether toks[i] calls another server and its second argument, what
// it reads there, has no variable.
func remoteLiteral(ddl string, toks []sqlfile.Token, i int) bool {
	if !sqlfile.RemoteCall(toks, i) {
		return false
	}
	start, end := argRange(toks, i+2, 1)

	return start >= 0 && end > start && !strings.Contains(ddl[toks[start].Off:toks[end-1].End], "${")
}

// hasName reports whether toks[i] is the database db: a qualifier, or a string literal that
// has it as a word of its own, outside placeholders.
func hasName(toks []sqlfile.Token, i int, db string) bool {
	t := toks[i]
	if db == "" || !t.IsQuoted() {
		return db != "" && t.IsName() && t.Value == db && i+1 < len(toks) && toks[i+1].Is(".")
	}
	v := placeholderRe.ReplaceAllString(sqlfile.Unquote(t.Text), " ")

	return regexp.MustCompile(`(^|\W)` + regexp.QuoteMeta(db) + `(\W|$)`).MatchString(v)
}

var placeholderRe = regexp.MustCompile(`\$\{[^}]*\}`)

// QuotedAs returns ddl without the backquotes of the names that shown does not quote.
func QuotedAs(ddl, shown string) string {
	quoted := make(map[string]bool)
	for _, t := range sqlfile.Lex(shown) {
		quoted[t.Text] = quoted[t.Text] || t.Kind == sqlfile.Ident
	}
	var edits []edit
	for _, t := range sqlfile.Lex(ddl) {
		if t.Kind == sqlfile.Ident && !quoted[t.Text] && plainName.MatchString(t.Value) {
			edits = append(edits, edit{t.Off, t.End, t.Value})
		}
	}

	return apply(ddl, edits)
}

var plainName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ShowsSecret reports whether entry, the canonical DDL of a file with its variables, has a
// string literal as it is where shown, that of the same object, has it hidden.
func ShowsSecret(entry, shown string) bool {
	a, b := literals(entry), literals(shown)
	for i := range min(len(a), len(b)) {
		if strings.Contains(b[i].Text, hidden) && !strings.Contains(a[i].Text, hidden) &&
			!strings.Contains(a[i].Text, "${") {
			return true
		}
	}

	return false
}

// OtherDatabases returns the databases of this server other than db and those of the system
// whose objects ddl, a schema file, or the query of a dictionary of this server reads.
func OtherDatabases(ddl, db string) []string {
	var out []string
	add := func(name string) {
		known := []string{db, "system", "information_schema", "INFORMATION_SCHEMA", ""}
		if !slices.Contains(known, name) && !strings.Contains(name, "${") && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	toks, local := sqlfile.LexCode(ddl), localSource(ddl)
	for i, t := range toks {
		switch {
		case local && i > 0 && t.IsQuoted() && toks[i-1].Is("QUERY"):
			for _, name := range OtherDatabases(sqlfile.Unquote(t.Text), db) {
				add(name)
			}
		case t.IsName() && i+2 < len(toks) && toks[i+1].Is(".") && toks[i+2].IsName() && tablePosition(toks, i):
			add(t.Value)
		case t.IsQuoted() && databaseArg(toks, i), t.IsQuoted() && objectArg(toks, i) && strings.Contains(t.Text, "."):
			name, _, _ := strings.Cut(sqlfile.Unquote(t.Text), ".")
			add(name)
		}
	}

	return out
}
