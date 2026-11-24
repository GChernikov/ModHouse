package rules

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/kind"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// naming: object names follow the patterns of modhouse.yaml (naming), after the module
// prefix. The pattern of an object is the most specific that applies to it: of its
// engine, else of its role (a stream: a table of a streaming engine, its pattern may name
// the engine as {engine}; raw: the target of a materialized view that fires on a
// stream, by schema.lock), else of its kind. An
// object without a pattern is free, unless its name matches the pattern of an engine,
// role or kind it does not have (a table named v_orders, raw_x that no view over a
// stream writes into). Without patterns it checks only forbidden: no name (after the
// module prefix) matches a pattern of a leftover (tmp_*, *_old, …); the final schema
// only, a migration may use such names on the way.
type naming struct{}

func (naming) Name() string { return "naming" }

func (naming) Params() map[string]ParamKind { return map[string]ParamKind{"forbidden": ParamList} }

// defaultForbidden are the marks of a leftover object (naming.forbidden).
var defaultForbidden = []string{"tmp_*", "bak_*", "*_old", "*_copy", "*_bak", "*_tmp"}

// namePattern is a pattern of naming and what it is for.
type namePattern struct {
	of      string // e.g. "kind view", "role raw", "engine Kafka"
	pattern string
}

func (r naming) Check(c *Context) []Violation {
	out := r.forbidden(c)
	if c.Naming.Empty() {
		return out
	}
	type item struct {
		sf           SchemaFile
		obj          object
		kind, engine string
	}
	var items []item
	streams := make(map[string]bool)
	for _, sf := range c.SchemaFiles() {
		k, engine := c.Kind(sf)
		for _, obj := range objectNames(c, sf.File) {
			items = append(items, item{sf, obj, k, engine})
			if k == kind.Table && c.Streaming != nil && c.Streaming(engine) {
				streams[obj.name] = true
			}
		}
	}
	raw := rawTables(c.Project, streams)
	for _, it := range items {
		var roles []string
		if it.kind == kind.Table {
			if streams[it.obj.name] {
				roles = append(roles, project.RoleStream)
			}
			if raw[it.obj.name] {
				roles = append(roles, project.RoleRaw)
			}
		}
		msg := c.nameProblem(it.obj.name, it.sf.Module.Prefix, it.kind, it.engine, roles)
		if msg == "" {
			continue
		}
		if it.sf.Module.Prefix != "" {
			msg += fmt.Sprintf(" (after the module prefix %q)", it.sf.Module.Prefix)
		}
		out = append(out, Violation{Module: it.sf.Module.Name, Path: it.sf.File.Path, Line: it.obj.line, Message: msg})
	}

	return out
}

// forbidden reports the names that match a pattern of parameter forbidden.
func (r naming) forbidden(c *Context) []Violation {
	patterns := c.list(r.Name(), "forbidden", defaultForbidden)
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		for _, obj := range objectNames(c, sf.File) {
			name := strings.TrimPrefix(obj.name, sf.Module.Prefix)
			for _, p := range patterns {
				if ok, _ := path.Match(p, name); ok {
					out = append(out, Violation{
						Module: sf.Module.Name, Path: sf.File.Path, Line: obj.line,
						Message: fmt.Sprintf("%s matches %q, a mark of a leftover object (naming.forbidden)",
							obj.name, p),
					})

					break
				}
			}
		}
	}

	return out
}

// nameProblem says what is wrong with a name ("": nothing).
func (c *Context) nameProblem(fullName, prefix, objKind, engine string, roles []string) string {
	own, others := c.namePatterns(objKind, engine, roles)
	name := strings.TrimPrefix(fullName, prefix)
	what := objKind + " " + fullName
	if engine != "" && objKind == kind.Table {
		what += " (engine " + engine + ")"
	}
	if own != nil {
		if own.of == "role "+project.RoleStream {
			own.pattern = strings.ReplaceAll(own.pattern, project.EngineVar, strings.ToLower(engine))
		}
		if ok, _ := path.Match(own.pattern, name); !ok {
			return fmt.Sprintf("%s does not match the naming pattern %q of %s", what, own.pattern, own.of)
		}

		return ""
	}
	for _, p := range others {
		if ok, _ := path.Match(p.pattern, name); ok {
			return fmt.Sprintf("%s matches the naming pattern %q of %s, which it is not%s", what, p.pattern, p.of,
				roleHint(p.of))
		}
	}

	return ""
}

// namePatterns returns the pattern of an object (nil: free) and the patterns of the
// engines, roles and kinds it does not have, in a fixed order.
func (c *Context) namePatterns(objKind, engine string, roles []string) (*namePattern, []namePattern) {
	n := c.Naming
	var own *namePattern
	var others []namePattern
	var best string // the longest engine pattern matching the engine
	for _, k := range slices.Sorted(maps.Keys(n.Engines)) {
		if ok, _ := path.Match(k, engine); ok && engine != "" {
			if len(k) > len(best) {
				best = k
			}

			continue
		}
		others = append(others, namePattern{"engine " + k, n.Engines[k]})
	}
	if best != "" {
		own = &namePattern{"engine " + best, n.Engines[best]}
	}
	for _, r := range project.Roles {
		p, ok := n.Roles[r]
		switch {
		case !ok:
		case slices.Contains(roles, r):
			if own == nil {
				own = &namePattern{"role " + r, p}
			}
		case r == project.RoleStream && strings.Contains(p, project.EngineVar):
			for _, e := range c.StreamingEngines {
				expanded := strings.ReplaceAll(p, project.EngineVar, strings.ToLower(e))
				others = append(others, namePattern{"role " + r, expanded})
			}
		default:
			others = append(others, namePattern{"role " + r, p})
		}
	}
	for _, k := range project.Kinds {
		p, ok := n.Kinds[k]
		switch {
		case !ok:
		case k == objKind:
			if own == nil {
				own = &namePattern{"kind " + k, p}
			}
		default:
			others = append(others, namePattern{"kind " + k, p})
		}
	}

	return own, others
}

// roleHint explains a role a name claims.
func roleHint(of string) string {
	switch of {
	case "role " + project.RoleRaw:
		return ": no materialized view that fires on a stream writes into it (schema.lock)"
	case "role " + project.RoleStream:
		return ": its engine is not a streaming engine"
	default:
		return ""
	}
}

// rawTables are the targets (TO) of the materialized views that fire on one of
// streams, by the schema.lock files of the project.
func rawTables(p *project.Project, streams map[string]bool) map[string]bool {
	out := make(map[string]bool)
	for _, m := range p.Modules {
		if m.Lock == nil {
			continue
		}
		for _, o := range m.Lock.Objects {
			fires := false
			for to, ref := range o.After {
				fires = fires || ref == refFiresOn && streams[to]
			}
			if !fires {
				continue
			}
			for to, ref := range o.After {
				if ref == string(sqlfile.RefTo) {
					out[to] = true
				}
			}
		}
	}

	return out
}
