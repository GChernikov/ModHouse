package rules

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// sectionMarkers: the section markers of every SQL file are well formed, so that the
// statements of Down never run as Up, and so are its exceptions (-- +modhouse allow):
// on a statement of a migration, naming rules that exist, with a reason (a project
// error).
type sectionMarkers struct{}

func (sectionMarkers) Name() string { return "section_markers" }

func (sectionMarkers) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		schema := make(map[string]bool)
		for _, f := range m.Schema {
			schema[f.Path] = true
		}
		for _, f := range m.SQLFiles() {
			for _, e := range sqlfile.MarkerErrors(string(f.Content)) {
				out = append(out, Violation{Module: m.Name, Path: f.Path, Line: e.Line, Message: e.Message})
			}
			for line, msg := range c.allowErrors(f, schema[f.Path]) {
				out = append(out, Violation{Module: m.Name, Path: f.Path, Line: line, Message: msg})
			}
		}
	}

	return out
}

// allowErrors returns what is wrong with the exceptions of a file, by line.
func (c *Context) allowErrors(f *project.File, schema bool) map[int]string {
	attached := make(map[int]bool)
	for _, s := range c.Statements(f) {
		for _, a := range s.Allow {
			attached[a.Line] = true
		}
	}
	out := make(map[int]string)
	for _, t := range sqlfile.Lex(string(f.Content)) {
		a, ok := sqlfile.ParseAllow(t)
		if !ok {
			continue
		}
		if msg := allowProblem(a, schema, attached[a.Line]); msg != "" {
			out[a.Line] = msg
		}
	}

	return out
}

// allowProblem says what is wrong with an exception ("": nothing).
func allowProblem(a sqlfile.Allow, schema, attached bool) string {
	const form = "write -- +modhouse allow <rule>[, <rule>…]: <reason>"
	switch {
	case schema:
		return "an exception goes on a statement of a migration: schema refresh rewrites a schema file; " +
			"allow the rule for the object in objects of module.yaml ({<object>: {allow: {<rule>: <reason>}}})"
	case len(a.Rules) == 0:
		return "an exception without rules: " + form
	case a.Reason == "":
		return "an exception without a reason: " + form
	case !attached:
		return "an exception before no statement: write it on the line before the statement"
	}
	for _, r := range a.Rules {
		if msg := allowedRule(r); msg != "" {
			return msg
		}
	}

	return ""
}

// allowedRule says why a rule cannot be named in an exception ("": it can).
func allowedRule(name string) string {
	switch {
	case IsProjectError(name):
		return name + " is a project error: it is certain to fail, an exception cannot allow it"
	case !IsRule(name):
		return "unknown rule " + name + " in an exception"
	}

	return ""
}

// unclosedQuoteOrComment: no string, quoted identifier or block comment of an SQL file
// runs to its end, where the server would fail it in the middle of a deploy (code 62).
type unclosedQuoteOrComment struct{}

func (unclosedQuoteOrComment) Name() string { return "unclosed_quote_or_comment" }

func (unclosedQuoteOrComment) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			t, ok := sqlfile.Unclosed(string(f.Content))
			if !ok {
				continue
			}
			what := "quote"
			if t.Kind == sqlfile.Comment {
				what = "comment"
			}
			out = append(out, Violation{Module: m.Name, Path: f.Path, Line: t.Line, Message: fmt.Sprintf(
				"unclosed %s: %s runs to the end of the file", what, firstLine(t.Text))})
		}
	}

	return out
}

// firstLine returns the first line of s, cut to 40 characters.
func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if r := []rune(s); len(r) > 40 {
		s = string(r[:40]) + "…"
	}

	return s
}

// onCluster: in cluster topology every statement of a schema file or a migration whose
// verb accepts ON CLUSTER has it. A schema file exempt by its policy (an RMV, placed on
// one replica) is left alone, and so is a statement of a migration about such an
// object (of a schema file, or created by a migration). In replicated topology no
// statement has it: a Replicated database refuses ON CLUSTER (its log applies DDL on
// every replica).
type onCluster struct{}

func (onCluster) Name() string { return project.RuleOnCluster }

func (onCluster) Check(c *Context) []Violation {
	if c.Replicated {
		return withOnCluster(c)
	}
	if !c.Cluster {
		return nil
	}
	exempt := c.onClusterExempt()
	var out []Violation
	without := func(m *project.Module, f *project.File, s sqlfile.Statement) {
		out = append(out, Violation{
			Module: m.Name, Path: f.Path, Line: s.Line, Message: s.Keyword(0) + " statement without ON CLUSTER",
		})
	}
	for _, sf := range c.SchemaFiles() {
		for _, s := range c.Statements(sf.File) {
			if sqlfile.AcceptsOnCluster(s) && !sqlfile.HasOnCluster(s) {
				without(sf.Module, sf.File, s)
			}
		}
	}
	for _, m := range c.Project.Modules {
		for _, mig := range m.Migrations {
			for _, s := range c.Statements(&mig.File) {
				if sqlfile.AcceptsOnCluster(s) && !sqlfile.HasOnCluster(s) && !exemptFromOnCluster(s, exempt) {
					without(m, &mig.File, s)
				}
			}
		}
	}

	return out
}

// withOnCluster reports the statements with ON CLUSTER (replicated topology).
func withOnCluster(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, s := range c.Statements(f) {
				if sqlfile.HasOnCluster(s) {
					out = append(out, Violation{Module: m.Name, Path: f.Path, Line: s.Line, Message: s.Keyword(0) +
						" statement with ON CLUSTER: a Replicated database refuses it; its log applies the statement " +
						"on every replica"})
				}
			}
		}
	}

	return out
}

// onClusterExempt returns the objects the policies exempt from on_cluster: of the
// exempt schema files, and created by a migration with a kind and engine they exempt.
func (c *Context) onClusterExempt() map[string]bool {
	exempt := make(map[string]bool)
	for _, sf := range c.SchemaFiles() {
		if c.Effect(sf).Allows(project.RuleOnCluster) {
			for _, obj := range objectNames(c, sf.File) {
				exempt[obj.name] = true
			}
		}
	}
	for _, m := range c.Project.Modules {
		for _, mig := range m.Migrations {
			for _, s := range c.Statements(&mig.File) {
				if cr, ok := sqlfile.ParseCreate(s); ok {
					k, engine := sqlfile.Source(cr, s.Text())
					exempt[cr.Name] = exempt[cr.Name] ||
						project.EffectOf(m, cr.Name, k, engine, "", c.Replicated).Allows(project.RuleOnCluster)
				}
			}
		}
	}

	return exempt
}

// exemptFromOnCluster reports whether a statement of a migration is about an object
// of exempt (onClusterExempt).
func exemptFromOnCluster(s sqlfile.Statement, exempt map[string]bool) bool {
	if cr, ok := sqlfile.ParseCreate(s); ok {
		return exempt[cr.Name]
	}
	if d, ok := sqlfile.ParseDrop(s); ok {
		return slices.ContainsFunc(d.Names, func(n sqlfile.Name) bool { return exempt[n.Name] })
	}
	if a, ok := sqlfile.ParseAlter(s); ok {
		return exempt[a.Name]
	}

	return false
}

// idempotentDDL: statements are safe to re-run.
type idempotentDDL struct{}

func (idempotentDDL) Name() string { return "idempotent_ddl" }

func (idempotentDDL) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, s := range c.Statements(f) {
				for _, p := range idempotencyProblems(s, f.Stem()) {
					out = append(out, Violation{Module: m.Name, Path: f.Path, Line: p.line, Message: p.message})
				}
			}
		}
	}

	return out
}

// nonIdempotentStatement: no statement that has no idempotent form: a RENAME or an
// EXCHANGE run again from the first statement fails or swaps the tables back, an
// INSERT duplicates its rows. A warning by default: they are often needed, and the
// author makes the migration safe to re-run by hand.
type nonIdempotentStatement struct{}

func (nonIdempotentStatement) Name() string { return "non_idempotent_statement" }

func (nonIdempotentStatement) Check(c *Context) []Violation {
	why := map[string]string{
		"RENAME":   "it fails (the old name is gone) or renames back",
		"EXCHANGE": "it swaps the tables back",
		"INSERT":   "it inserts its rows twice",
	}
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, s := range c.Statements(f) {
				if w, ok := why[s.Keyword(0)]; ok {
					out = append(out, Violation{Module: m.Name, Path: f.Path, Line: s.Line, Message: fmt.Sprintf(
						"%s has no idempotent form: if the file runs again after a failure, %s", s.Keyword(0), w)})
				}
			}
		}
	}

	return out
}

type problem struct {
	message string
	line    int
}

func idempotencyProblems(s sqlfile.Statement, stem string) []problem {
	if cr, ok := sqlfile.ParseCreateOf(s, stem); ok {
		if !cr.IfNotExists && !cr.OrReplace {
			msg := fmt.Sprintf("CREATE %s %s without IF NOT EXISTS", kindWords(cr), cr.Name)

			return []problem{{message: msg, line: cr.Line}}
		}

		return nil
	}
	if d, ok := sqlfile.ParseDrop(s); ok {
		if !d.IfExists {
			return []problem{{message: fmt.Sprintf("DROP %s %s without IF EXISTS", d.Kind, d.Name), line: d.Line}}
		}

		return nil
	}
	a, ok := sqlfile.ParseAlter(s)
	if !ok {
		return nil
	}
	var out []problem
	for _, act := range a.Actions {
		if act.Guarded || act.Verb == "MATERIALIZE" {
			continue
		}
		guard := "IF EXISTS"
		if act.Verb == "ADD" {
			guard = "IF NOT EXISTS"
		}
		out = append(out, problem{
			message: fmt.Sprintf("ALTER TABLE %s %s %s without %s", a.Name, act.Verb, act.Target, guard),
			line:    act.Line,
		})
	}

	return out
}

func kindWords(cr sqlfile.Create) string {
	if cr.Words != "" {
		return cr.Words
	}

	return strings.ToUpper(strings.ReplaceAll(string(cr.Kind), "_", " "))
}

// noSet: no SET statement in any SQL file. Statements are sent one by one through a
// connection pool, so a session setting would reach an arbitrary later query instead
// of the following statements (ROADMAP, "Hardening follow-ups": SET in files).
type noSet struct{}

func (noSet) Name() string { return "no_set" }

func (noSet) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, s := range c.Statements(f) {
				if sqlfile.IsSet(s) {
					out = append(out, Violation{
						Module: m.Name, Path: f.Path, Line: s.Line, Message: sqlfile.ErrSet.Error(),
					})
				}
			}
		}
	}

	return out
}

// hiddenSecret: no '[HIDDEN]' in a string literal of a CREATE or an ALTER. The server never
// shows a password or another secret (a Kafka SASL password, credentials in a URL, s3
// keys, …: which ones depends on the release), nor from 26.11 the value of an argument of a
// parameterised view; a dump writes what it shows and lists the line (docs/DESIGN.md,
// "Schema refresh"): the author writes the placeholder, or the argument, there.
type hiddenSecret struct{}

func (hiddenSecret) Name() string { return "hidden_secret" }

func (hiddenSecret) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, s := range c.Statements(f) {
				if k := s.Keyword(0); k != keywordCreate && k != "ALTER" {
					continue
				}
				for _, t := range s.Tokens {
					if t.IsQuoted() &&
						strings.Contains(sqlfile.Unquote(t.Text), "[HIDDEN]") {
						out = append(out, Violation{
							Module: m.Name, Path: f.Path, Line: t.Line,
							Message: "'[HIDDEN]' is what the server shows instead of a secret or of an argument " +
								"of a parameterised view, not the value: write the placeholder of the secret " +
								"(e.g. PASSWORD '${CLICKHOUSE_PASSWORD}') or the argument",
						})
					}
				}
			}
		}
	}

	return out
}

// variables: every ${NAME} is well-formed and defined.
type variables struct{}

func (variables) Name() string { return "variables" }

func (variables) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, p := range envsub.Scan(string(f.Content)) {
				v := Violation{Module: m.Name, Path: f.Path, Line: p.Line}
				switch {
				case !p.Valid:
					v.Message = fmt.Sprintf(
						"malformed placeholder %q: use ${NAME} with NAME matching ^[A-Z][A-Z0-9_]*$",
						p.Text())
				case !defined(c.Vars, p.Name):
					v.Message = fmt.Sprintf("variable ${%s} is not defined in vars", p.Name)
				default:
					continue
				}
				out = append(out, v)
			}
		}
	}

	return out
}

func defined(vars envsub.Lookup, name string) bool {
	if vars == nil {
		return false
	}
	_, ok := vars(name)

	return ok
}
