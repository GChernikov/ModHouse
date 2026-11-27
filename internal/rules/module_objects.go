package rules

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/project"
)

// moduleObjects: every entry of objects in module.yaml (docs/spec/MODULE_FORMAT.md)
// matches an object of the module (of its schema files, or created by its migrations:
// an object refresh refuses has no schema file yet), allows only rules with a level and
// gives each a reason, and places its objects as cluster topology can (all, one or
// one_per_shard; nothing in a Replicated database); two entries matching one object do
// not place it differently. A wrong entry would leave a rule checked or an object placed
// against what it says, silently. The allowed rules are listed in a note per module.
type moduleObjects struct{}

func (moduleObjects) Name() string { return "module_objects" }

func (moduleObjects) Check(c *Context) []Violation {
	owners := c.owners()
	var out []Violation
	for _, m := range c.Project.Modules {
		var problems, allowed []string
		for _, o := range m.Objects {
			if !slices.ContainsFunc(slices.Collect(maps.Keys(owners)), func(n string) bool {
				return owners[n] == m.Name && o.Matches(n)
			}) {
				problems = append(problems,
					fmt.Sprintf("objects: %s matches no object of module %s", o.Pattern, m.Name))
			}
			p, a := c.entryProblems(o)
			problems, allowed = append(problems, p...), append(allowed, a...)
		}
		problems = append(problems, placements(m)...)
		for _, p := range problems {
			out = append(out, Violation{Module: m.Name, Path: modulePath(m), Message: p})
		}
		if len(allowed) > 0 {
			c.Note("module_objects", "module "+m.Name+": "+strings.Join(allowed, "; "))
		}
	}

	return out
}

// entryProblems returns what is wrong with the rules and the placement of an entry, and
// its allowed rules with their reasons.
func (c *Context) entryProblems(o project.ObjectEntry) ([]string, []string) {
	var problems, allowed []string
	for _, r := range slices.Sorted(maps.Keys(o.Allow)) {
		switch {
		case IsProjectError(r):
			problems = append(problems, fmt.Sprintf("objects: %s: %s is a project error, it cannot be allowed",
				o.Pattern, r))
		case !IsRule(r):
			problems = append(problems, fmt.Sprintf("objects: %s: allow: unknown rule %q", o.Pattern, r))
		case strings.TrimSpace(o.Allow[r]) == "":
			problems = append(problems, fmt.Sprintf("objects: %s: allow: %s needs a reason: "+
				"{%s: <why the rule does not apply>}", o.Pattern, r, r))
		default:
			allowed = append(allowed, fmt.Sprintf("%s allows %s (%s)", o.Pattern, r, o.Allow[r]))
		}
	}
	switch o.Replicas {
	case "", project.ReplicasAll:
	case project.ReplicasOne, project.ReplicasOnePerShard:
		if c.Replicated {
			problems = append(problems, fmt.Sprintf("objects: %s: replicas %s in replicated mode: every object of "+
				"a Replicated database is on every replica", o.Pattern, o.Replicas))
		}
	default:
		problems = append(problems, fmt.Sprintf("objects: %s: replicas must be all, one or one_per_shard, got %q",
			o.Pattern, o.Replicas))
	}

	return problems, allowed
}

// placements returns the schema objects of m two entries place differently.
func placements(m *project.Module) []string {
	var out []string
	for _, f := range m.Schema {
		var places []string
		for _, o := range m.Objects {
			if o.Replicas != "" && o.Matches(f.Stem()) && !slices.Contains(places, string(o.Replicas)) {
				places = append(places, string(o.Replicas))
			}
		}
		if len(places) > 1 {
			out = append(out, fmt.Sprintf("objects: %s is placed %s by different entries", f.Stem(),
				strings.Join(places, " and ")))
		}
	}

	return out
}
