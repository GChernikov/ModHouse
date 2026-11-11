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

// Rule is a project rewrite rule (dump.replace in modhouse.yaml, deprecated).
type Rule struct {
	Pattern     *regexp.Regexp
	Replacement string // ${NAME} is literal; $1 / ${1} are groups
}

var placeholderRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// CompileRule compiles a rewrite rule. In the replacement ${NAME} stays a variable
// placeholder of the schema file instead of a regexp group reference.
func CompileRule(pattern, replacement string) (Rule, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return Rule{}, fmt.Errorf("dump.replace %q: %w", pattern, err)
	}

	return Rule{Pattern: re, Replacement: placeholderRe.ReplaceAllString(replacement, "$$$${$1}")}, nil
}

// Replace applies the rules in order.
func Replace(ddl string, rules []Rule) string {
	for _, r := range rules {
		ddl = r.Pattern.ReplaceAllString(ddl, r.Replacement)
	}

	return ddl
}

// LockDDL is the DDL of a schema.lock entry (docs/spec/MODULE_FORMAT.md,
// "schema.lock"): canonical DDL with a literal ${ escaped as $${ and the project rules
// applied (Dump only). Comparing expands the placeholders with the values of the
// environment checked.
func LockDDL(canonical string, rules []Rule) string {
	return Replace(strings.ReplaceAll(canonical, "${", "$${"), rules)
}

// TransformOptions configure Transform.
type TransformOptions struct {
	// DB is the database the DDL was read from, Objects its objects.
	DB      string
	Objects map[string]bool
	// OnCluster is the cluster for ON CLUSTER; "" adds none.
	OnCluster string
	// ReplicatedArgs replaces the path and replica arguments of replicated engines,
	// e.g. "'/clickhouse/{cluster}/{shard}/{database}/{table}-{uuid}', '{replica}'".
	// OmitReplicatedArgs ("omit") leaves out the arguments equal to ReplicaDefaults and
	// keeps the others as reported. Empty keeps them as reported, with the database name
	// in the path replaced by {database}.
	ReplicatedArgs string
	// ReplicaDefaults are default_replica_path and default_replica_name of the server.
	ReplicaDefaults [2]string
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
	Name  string
	Rules []Rule
}

// Transform turns SHOW CREATE output into the content of a schema file
// (docs/spec/CLI.md, "dump", built-in transforms), on the tokens of the DDL by the rules
// of Normalise: a qualifier is the database only where it qualifies an object of the
// database.
func Transform(raw string, o TransformOptions) string {
	// Literal ${ in the DDL must survive variable substitution.
	ddl := strings.ReplaceAll(strings.TrimSpace(raw), "${", "$${")
	ddl = transformTokens(ddl, o)
	ddl = header(ddl, o.Name, o.OnCluster)
	ddl = Replace(ddl, o.Rules)

	return ddl + ";\n"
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
	toks := words(sqlfile.Lex(ddl))
	var edits []edit
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case qualifier(toks, i, db, o.Objects):
			edits = append(edits, unqualify(toks, i, db, keep)...)
			i += 2
		case quotedCall(toks, i, db, o.Objects):
			name := strings.TrimPrefix(t.Value, db+".")
			edits = append(edits, edit{t.Off, t.End, sqlfile.QuoteName(keep + "." + name)})
		case t.Kind == sqlfile.String && strings.HasPrefix(t.Text, "'"):
			if s := dumpString(toks, i, db, keep, o.Objects); s != t.Text {
				edits = append(edits, edit{t.Off, t.End, s})
			}
		case t.Is("DEFINER"):
			if e, n := definer(toks, i); n > 0 {
				edits = append(edits, e)
				i += n - 1
			}
		case t.Kind == sqlfile.Word && replicatedEngineRe.MatchString(t.Text) && i+1 < len(toks) && toks[i+1].Is("("):
			edits = append(edits, replicatedArgs(toks, i+1, o)...)
			i += 4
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
	case keep != db:
		return []edit{{toks[i].Off, toks[i].End, keep}}
	default:
		return nil
	}
}

// dumpString returns the text of the string literal toks[i] in a schema file: the
// database (keep) where the literal names it in the position of a database (DB 'db', the
// database argument of Distributed, Buffer, Merge, cluster(), remote(), …), an object
// of the database 'db.name'
// (dictGet), and in the SQL of a dictionary query (qualifiers and a literal equal to
// the database); \n escapes written as line breaks.
func dumpString(toks []sqlfile.Token, i int, db, keep string, objects map[string]bool) string {
	t := toks[i]
	v := sqlfile.Unquote(t.Text)
	var prev sqlfile.Token
	if i > 0 {
		prev = toks[i-1]
	}
	switch {
	case db == "" || keep == db:
	case prev.Is("QUERY") || prev.Is("INVALIDATE_QUERY"):
		return lineBreaks(sqlfile.QuoteString(dumpQuery(v, db, keep, objects)))
	case v == db && (prev.Is("DB") || databaseArg(toks, i)):
		return sqlfile.QuoteString(keep)
	}
	if name, ok := strings.CutPrefix(v, db+"."); ok && db != "" && keep != db && objects[name] {
		return sqlfile.QuoteString(keep + "." + name)
	}

	return lineBreaks(t.Text)
}

// dumpQuery rewrites the SQL of a dictionary query: a qualifier with the database of an
// object, and a string literal equal to the database (WHERE database = 'db'), become the
// database variable (keep).
func dumpQuery(query, db, keep string, objects map[string]bool) string {
	toks := sqlfile.Lex(query)
	var edits []edit
	for i, t := range toks {
		switch {
		case qualifier(toks, i, db, objects) && t.Kind == sqlfile.Ident:
			edits = append(edits, edit{t.Off, t.End, "`" + keep + "`"})
		case qualifier(toks, i, db, objects):
			edits = append(edits, edit{t.Off, t.End, keep})
		case t.Kind == sqlfile.String && strings.HasPrefix(t.Text, "'") && sqlfile.Unquote(t.Text) == db:
			edits = append(edits, edit{t.Off, t.End, sqlfile.QuoteString(keep)})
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
	if open+4 >= len(toks) {
		return nil
	}
	path, comma, replica, after := toks[open+1], toks[open+2], toks[open+3], toks[open+4]
	if path.Kind != sqlfile.String || !comma.Is(",") || replica.Kind != sqlfile.String ||
		(!after.Is(",") && !after.Is(")")) {
		return nil
	}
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

// isDefault reports whether the reported path and replica are o.ReplicaDefaults, in
// which the server has expanded {database} and {table} when it created the object.
func isDefault(path, replica string, o TransformOptions) bool {
	if o.ReplicaDefaults[0] == "" {
		return false
	}
	expand := strings.NewReplacer("{database}", o.DB, "{table}", o.Name).Replace

	return path == expand(o.ReplicaDefaults[0]) && replica == expand(o.ReplicaDefaults[1])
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
