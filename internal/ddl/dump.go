package ddl

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Rule is a project rewrite rule (dump.replace in modhouse.yaml).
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

// Var is a variable whose value dump turns back into ${Name} (dump.vars in
// modhouse.yaml).
type Var struct {
	Name, Value string
}

// ReverseVars replaces the values of vars inside single-quoted string literals with
// ${Name} placeholders, longest values first. Empty values are skipped.
func ReverseVars(ddl string, vars []Var) string {
	vars = slices.DeleteFunc(slices.Clone(vars), func(v Var) bool { return v.Value == "" })
	if len(vars) == 0 {
		return ddl
	}
	slices.SortStableFunc(vars, func(a, b Var) int { return cmp.Compare(len(b.Value), len(a.Value)) })
	pairs := make([]string, 0, 2*len(vars))
	for _, v := range vars {
		pairs = append(pairs, v.Value, "${"+v.Name+"}")
	}
	r := strings.NewReplacer(pairs...)

	return mapLiterals(ddl, func(lit string) string { return r.Replace(lit) })
}

// LockHash is the schema.lock hash of an object (docs/spec/MODULE_FORMAT.md,
// "schema.lock"): its SHOW CREATE output with database prefixes stripped, the project
// rules applied and the values of vars reversed into placeholders; the placeholders of
// vars are then removed, so that the hash is the same on environments with other (or
// empty) values; finally normalised and hashed.
func LockHash(raw, db string, rules []Rule, vars []Var) string {
	ddl := ReverseVars(Replace(stripDB(raw, db), rules), vars)
	for _, v := range vars {
		ddl = strings.ReplaceAll(ddl, "${"+v.Name+"}", "")
	}

	return Hash(Normalise(ddl, db))
}

// ErrHiddenPassword is returned by Transform when ClickHouse redacted a password and no
// rule replaced it.
var ErrHiddenPassword = errors.New("PASSWORD '[HIDDEN]' must be replaced by a variable with a dump.replace rule")

// TransformOptions configure Transform.
type TransformOptions struct {
	// DB is the database the DDL was read from.
	DB string
	// OnCluster is the cluster for ON CLUSTER; "" adds none.
	OnCluster string
	// ReplicatedArgs replaces the path and replica arguments of replicated engines,
	// e.g. "'/clickhouse/{cluster}/{shard}/{database}/{table}-{uuid}', '{replica}'".
	// Empty keeps them as reported, with the database name in the path replaced by
	// {database}.
	ReplicatedArgs string
	// DatabaseVar is the variable for references to DB inside string literals
	// (dictionary DB '...', qualified names in dictionary queries), e.g. CLICKHOUSE_DB.
	// Empty keeps them: they cannot be stripped like the prefixes outside literals,
	// because a dictionary query does not resolve unqualified names in its DB.
	DatabaseVar string
	Rules       []Rule
	// Vars are reversed into placeholders after the rules (ReverseVars).
	Vars []Var
}

var (
	idempotentRe = regexp.MustCompile(`^(CREATE (?:TABLE|DICTIONARY|MATERIALIZED VIEW)) (?:IF NOT EXISTS )?`)
	viewRe       = regexp.MustCompile(`^CREATE (?:OR REPLACE )?VIEW `)
	headerNameRe = regexp.MustCompile(
		"^(CREATE (?:OR REPLACE )?(?:TABLE|DICTIONARY|VIEW|MATERIALIZED VIEW)(?: IF NOT EXISTS)?) (`[^`]+`|\\S+)")
	replicatedRe = regexp.MustCompile(`\bReplicated\w*MergeTree\(`)
)

// Transform turns SHOW CREATE output into the content of a schema file
// (docs/spec/CLI.md, "dump", built-in transforms).
func Transform(raw string, o TransformOptions) (string, error) {
	// Literal ${ in the DDL must survive variable substitution.
	ddl := strings.ReplaceAll(strings.TrimSpace(raw), "${", "$${")
	ddl = rewriteDB(ddl, o.DB, o.DatabaseVar)
	ddl = idempotentRe.ReplaceAllString(ddl, "$1 IF NOT EXISTS ")
	ddl = viewRe.ReplaceAllString(ddl, "CREATE OR REPLACE VIEW ")
	if o.OnCluster != "" {
		cluster := "'" + strings.ReplaceAll(o.OnCluster, "'", `\'`) + "'"
		ddl = headerNameRe.ReplaceAllString(ddl, "$1 $2 ON CLUSTER "+strings.ReplaceAll(cluster, "$", "$$"))
	}
	ddl = definerRe.ReplaceAllString(ddl, "")
	ddl = replicatedArgs(ddl, o.DB, o.ReplicatedArgs)
	ddl = Replace(ddl, o.Rules)
	ddl = ReverseVars(ddl, o.Vars)
	if strings.Contains(ddl, "'[HIDDEN]'") {
		return "", ErrHiddenPassword
	}

	return ddl + ";\n", nil
}

// mapLiterals applies fn to every single-quoted literal of ddl (quotes included).
func mapLiterals(ddl string, fn func(lit string) string) string {
	var (
		b     strings.Builder
		start int
	)
	for i := 0; i < len(ddl); i++ {
		if ddl[i] != '\'' {
			continue
		}
		b.WriteString(ddl[start:i])
		end := literalEnd(ddl, i)
		b.WriteString(fn(ddl[i:end]))
		start = end
		i = end - 1
	}
	b.WriteString(ddl[start:])

	return b.String()
}

// rewriteDB walks the DDL: outside single-quoted literals it strips qualifications
// with db; inside them it unescapes \n (ClickHouse prints multi-line dictionary
// queries escaped) and, with dbVar, turns references to db into ${dbVar}.
func rewriteDB(ddl, db, dbVar string) string {
	var (
		b     strings.Builder
		start int
	)
	for i := 0; i < len(ddl); i++ {
		if ddl[i] != '\'' {
			continue
		}
		b.WriteString(stripDB(ddl[start:i], db))
		end := literalEnd(ddl, i)
		b.WriteString(rewriteLiteral(ddl[i:end], db, dbVar))
		start = end
		i = end - 1
	}
	b.WriteString(stripDB(ddl[start:], db))

	return b.String()
}

// literalEnd returns the index after the single-quoted literal starting at i.
func literalEnd(s string, i int) int {
	for j := i + 1; j < len(s); j++ {
		switch {
		case s[j] == '\\':
			j++
		case s[j] == '\'' && j+1 < len(s) && s[j+1] == '\'':
			j++
		case s[j] == '\'':
			return j + 1
		}
	}

	return len(s)
}

func rewriteLiteral(lit, db, dbVar string) string {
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
	out := b.String()
	if dbVar == "" || db == "" {
		return out
	}
	v := "${" + dbVar + "}"
	if out == "'"+db+"'" {
		return "'" + v + "'"
	}
	q := regexp.QuoteMeta(db)
	out = regexp.MustCompile("`"+q+"`\\.").ReplaceAllLiteralString(out, "`"+v+"`.")

	return regexp.MustCompile(`(^|[^\w.])`+q+`\.`).ReplaceAllString(out, "${1}"+strings.ReplaceAll(v, "$", "$$")+".")
}

// stripDB removes qualifications with db (not with default: other databases may be
// referenced on purpose).
func stripDB(ddl, db string) string {
	if db == "" {
		return ddl
	}
	q := regexp.QuoteMeta(db)
	ddl = regexp.MustCompile("`"+q+"`\\.").ReplaceAllString(ddl, "")

	return regexp.MustCompile(`(^|[^\w.])`+q+`\.`).ReplaceAllString(ddl, "$1")
}

// replicatedArgs rewrites the leading path and replica string arguments of replicated
// engines.
func replicatedArgs(ddl, db, template string) string {
	var b strings.Builder
	for {
		loc := replicatedRe.FindStringIndex(ddl)
		if loc == nil {
			b.WriteString(ddl)

			return b.String()
		}
		b.WriteString(ddl[:loc[1]])
		ddl = ddl[loc[1]:]
		args, n := splitArgs(ddl)
		if len(args) >= 2 && isString(args[0]) && isString(args[1]) {
			head := template
			if head == "" {
				head = strings.ReplaceAll(args[0], "/"+db+"/", "/{database}/") + ", " + args[1]
			}
			b.WriteString(strings.Join(append([]string{head}, args[2:]...), ", "))
			b.WriteString(")")
			ddl = ddl[n:]
		}
	}
}

// splitArgs splits the arguments up to the closing parenthesis; n is the length
// consumed including it. Unbalanced input returns no arguments and n = 0.
func splitArgs(s string) ([]string, int) {
	var (
		args  []string
		depth int
		start int
		quote byte
	)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0 && c == '\\':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case c == ')':
			if a := strings.TrimSpace(s[start:i]); a != "" || len(args) > 0 {
				args = append(args, a)
			}

			return args, i + 1
		case c == ',' && depth == 0:
			args = append(args, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}

	return nil, 0
}

func isString(arg string) bool {
	return len(arg) >= 2 && arg[0] == '\'' && arg[len(arg)-1] == '\''
}
