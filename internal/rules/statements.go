package rules

import (
	"fmt"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// sectionMarkers: the section markers of every SQL file are well formed, so that the
// statements of Down never run as Up (a project error).
type sectionMarkers struct{}

func (sectionMarkers) Name() string { return "section_markers" }

func (sectionMarkers) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, e := range sqlfile.MarkerErrors(string(f.Content)) {
				out = append(out, Violation{Module: m.Name, Path: f.Path, Line: e.Line, Message: e.Message})
			}
		}
	}

	return out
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

// onCluster: in cluster topology every statement of a schema file whose verb accepts
// ON CLUSTER has it.
type onCluster struct{}

func (onCluster) Name() string { return project.RuleOnCluster }

func (onCluster) Check(c *Context) []Violation {
	if !c.Cluster {
		return nil
	}
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		for _, s := range c.Statements(sf.File) {
			if sqlfile.AcceptsOnCluster(s) && !sqlfile.HasOnCluster(s) {
				out = append(out, Violation{
					Module: sf.Module.Name, Path: sf.File.Path, Line: s.Line,
					Message: s.Keyword(0) + " statement without ON CLUSTER",
				})
			}
		}
	}

	return out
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

type problem struct {
	message string
	line    int
}

func idempotencyProblems(s sqlfile.Statement, stem string) []problem {
	if cr, ok := sqlfile.ParseCreateOf(s, stem); ok {
		if cr.Kind != sqlfile.View && !cr.IfNotExists && !cr.OrReplace {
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
// keys, …: which ones depends on the release); a dump writes what it shows and lists the
// line (docs/DESIGN.md, "Schema refresh"): the author writes the placeholder there.
type hiddenSecret struct{}

func (hiddenSecret) Name() string { return "hidden_secret" }

func (hiddenSecret) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, s := range c.Statements(f) {
				if k := s.Keyword(0); k != "CREATE" && k != "ALTER" {
					continue
				}
				for _, t := range s.Tokens {
					if t.IsQuoted() &&
						strings.Contains(sqlfile.Unquote(t.Text), "[HIDDEN]") {
						out = append(out, Violation{
							Module: m.Name, Path: f.Path, Line: t.Line,
							Message: "'[HIDDEN]' is what the server shows instead of a secret, not the secret: " +
								"write its placeholder (e.g. PASSWORD '${CLICKHOUSE_PASSWORD}')",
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
