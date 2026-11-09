package ddl

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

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
	// Empty keeps them as reported, with the database name in the path replaced by
	// {database}.
	ReplicatedArgs string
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
			edits = append(edits, replicatedArgs(toks, i+2, db, o.ReplicatedArgs)...)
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
// whose arguments start at toks[i]: with a template both are replaced by it, otherwise
// the database in the path becomes {database}.
func replicatedArgs(toks []sqlfile.Token, i int, db, template string) []edit {
	if i+3 >= len(toks) {
		return nil
	}
	path, comma, replica, after := toks[i], toks[i+1], toks[i+2], toks[i+3]
	if path.Kind != sqlfile.String || !comma.Is(",") || replica.Kind != sqlfile.String ||
		(!after.Is(",") && !after.Is(")")) {
		return nil
	}
	if template != "" {
		return []edit{{path.Off, replica.End, template}}
	}
	v := sqlfile.Unquote(path.Text)
	if db == "" || !strings.Contains(v, "/"+db+"/") {
		return nil
	}

	return []edit{{path.Off, path.End, sqlfile.QuoteString(strings.ReplaceAll(v, "/"+db+"/", "/{database}/"))}}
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

// TemplateError is a placeholder of the statement that defined an object that cannot be
// carried into its schema.lock entry: its value is ambiguous in the canonical DDL.
type TemplateError struct {
	Variable string
	Reason   string
}

func (e *TemplateError) Error() string { return "${" + e.Variable + "}: " + e.Reason }

// Template writes the placeholders of def, the statement that defined an object
// (placeholders not expanded), into the canonical DDL of its schema.lock entry
// (LockDDL) of database db with the objects objects: a string literal of def with a
// placeholder that isVar accepts, and a setting written name = ${VAR}, are found in
// entry by their value (lookup; a literal normalised as Normalise does, e.g. the SQL of
// a dictionary query) and replaced with the text def writes, which comparing expands
// and normalises again. The placeholder comes from where the author wrote it; the value
// only finds the place in the server's text, and a value that does not tell one place
// is refused (*TemplateError): another literal (or the same setting) of def with that
// value written without the placeholder, two placeholders with one value, or the value
// more often in entry than in def. A literal the server does not show (PASSWORD
// '[HIDDEN]', the normalised database) needs no placeholder; neither does a placeholder
// outside literals and settings.
func Template(entry, def string, lookup envsub.Lookup, isVar func(envsub.Placeholder) bool, db string,
	objects map[string]bool,
) (string, error) {
	uses, plain, err := templated(def, lookup, isVar, db, objects)
	if err != nil {
		return "", err
	}
	var edits []edit
	found := map[string]int{}
	toks := words(sqlfile.Lex(entry))
	for i, t := range toks {
		var key string
		switch {
		case t.Kind == sqlfile.String && strings.HasPrefix(t.Text, "'"):
			key = "'" + sqlfile.Unquote(t.Text)
		case t.Kind == sqlfile.Number && setting(toks, i) != "":
			key = setting(toks, i) + "=" + t.Text
		default:
			continue
		}
		u := uses[key]
		if u == nil {
			continue
		}
		if found[key]++; plain[key] || found[key] > u.count {
			return "", &TemplateError{Variable: u.name, Reason: fmt.Sprintf(
				"its value %s is also written without the placeholder; "+
					"give the variable a distinct value where schema refresh runs", t.Text)}
		}
		edits = append(edits, edit{t.Off, t.End, u.text})
	}

	return apply(entry, edits), nil
}

// templateUse is a value def writes with a placeholder.
type templateUse struct {
	text  string // the literal as def writes it
	name  string // its first variable
	count int
}

// templated returns the values def writes with placeholders and those it writes
// without, by key: the value of a string literal normalised as Normalise does
// ("'"+value), or setting=value.
func templated(def string, lookup envsub.Lookup, isVar func(envsub.Placeholder) bool, db string,
	objects map[string]bool,
) (map[string]*templateUse, map[string]bool, error) {
	uses, plain := map[string]*templateUse{}, map[string]bool{}
	toks := words(sqlfile.Lex(def))
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		var key, text, name string
		switch {
		case t.Kind == sqlfile.String && strings.HasPrefix(t.Text, "'"):
			var err error
			if key, name, err = stringUse(toks, i, lookup, isVar, db, objects); err != nil {
				return nil, nil, err
			}
			text = t.Text
		case setting(toks, i) != "" && t.Is("$") && i+3 < len(toks) && toks[i+1].Is("{") && toks[i+3].Is("}"):
			ph := envsub.Placeholder{Name: toks[i+2].Text, Valid: true}
			v, ok := lookup(ph.Name)
			if !ok || !isVar(ph) {
				continue
			}
			key, text, name = setting(toks, i)+"="+v, "${"+ph.Name+"}", ph.Name
			i += 3
		case setting(toks, i) != "" && t.Kind == sqlfile.Number:
			key = setting(toks, i) + "=" + t.Text
		default:
			continue
		}
		switch u := uses[key]; {
		case key == "":
		case name == "":
			plain[key] = true
		case u == nil:
			uses[key] = &templateUse{text: text, name: name, count: 1}
		case u.text != text:
			return nil, nil, &TemplateError{Variable: name, Reason: fmt.Sprintf(
				"has the value of %s; give the variables distinct values where schema refresh runs", u.text)}
		default:
			u.count++
		}
	}

	return uses, plain, nil
}

// stringUse returns the key of the string literal toks[i] of def (Template), "" for a
// literal the server does not show (a password), and its first variable that isVar
// accepts.
func stringUse(toks []sqlfile.Token, i int, lookup envsub.Lookup, isVar func(envsub.Placeholder) bool, db string,
	objects map[string]bool,
) (string, string, error) {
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
	name := ""
	phs := envsub.Scan(toks[i].Text)
	if j := slices.IndexFunc(phs, isVar); j >= 0 {
		name = phs[j].Name
	}

	return "'" + sqlfile.Unquote(n), name, nil
}

// setting returns the name of the setting whose value starts at toks[i] (name = value),
// "" when there is none.
func setting(toks []sqlfile.Token, i int) string {
	if i < 2 || !toks[i-1].Is("=") || toks[i-2].Kind != sqlfile.Word {
		return ""
	}

	return toks[i-2].Text
}
