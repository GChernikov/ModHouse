package ddl

import (
	"fmt"
	"strings"
)

// Class is the order class of an object (docs/DESIGN.md, "Order").
type Class string

const (
	// Passive objects receive data only through INSERT.
	Passive Class = "passive"
	// Trigger: a materialized view firing on a passive object that is not a lazy
	// streaming engine.
	Trigger Class = "trigger"
	// Initiator: everything else; it can write data by itself.
	Initiator Class = "initiator"
)

// ClassOf is the class of an object and why.
type ClassOf struct {
	Class Class
	Why   string
}

// ClassConfig tells the classes of engines; passive is the known set, everything else
// is an initiator.
type ClassConfig struct {
	// Passive reports whether a table engine receives data only through INSERT (lazy
	// streaming engines included: they read only once an MV is attached).
	Passive func(engine string) bool
	// Streaming reports whether a passive engine is a lazy streaming engine (Kafka,
	// S3Queue, …): an MV attached to it starts a flow.
	Streaming func(engine string) bool
	// Opaque objects are initiators: their references are not all known.
	Opaque map[string]bool
}

// selfFilling engines write their table by themselves from the moment it exists: an MV
// on such a table misses the initial snapshot, whatever the order (R2). Unknown engines
// are initiators too, but an MV on one only gets a warning.
var selfFilling = map[string]bool{"MaterializedPostgreSQL": true}

// IsDictionary reports whether the object is a dictionary (not a table with the
// Dictionary engine).
func (o *Object) IsDictionary() bool { return strings.HasPrefix(o.Create, "CREATE DICTIONARY") }

// Classes returns the class of every object.
func (g *Graph) Classes(c ClassConfig) map[string]ClassOf {
	out := make(map[string]ClassOf, len(g.Objects))
	for _, name := range g.Names() {
		out[name] = g.class(g.Objects[name], c)
	}

	return out
}

func (g *Graph) class(o *Object, c ClassConfig) ClassOf {
	switch {
	case c.Opaque[o.Name]:
		return ClassOf{Initiator, "declared opaque (graph.opaque)"}
	case o.IsDictionary():
		return ClassOf{Passive, "dictionary"}
	case o.Engine == engineView:
		return ClassOf{Passive, "view"}
	case o.IsRMV():
		return ClassOf{Initiator, "refreshable materialized view"}
	case o.IsMV():
		return g.mvClass(o, c)
	case c.Passive(o.Engine):
		return ClassOf{Passive, fmt.Sprintf("engine %s is passive", o.Engine)}
	default:
		return ClassOf{Initiator, fmt.Sprintf("engine %s is not known to be passive (graph.passive_engines)", o.Engine)}
	}
}

// mvClass: a trigger when every table it fires on is passive and not streaming (or a
// trigger itself: an MV without TO), an initiator otherwise.
func (g *Graph) mvClass(o *Object, c ClassConfig) ClassOf {
	if len(o.FiresOn) == 0 {
		return ClassOf{Initiator, "fires on no object of the database"}
	}
	for _, s := range o.FiresOn {
		src := g.Objects[s]
		switch {
		case src.IsMV(), src.Engine == engineView, src.IsDictionary():
		case src.IsRMV():
			return ClassOf{Initiator, "fires on refreshable materialized view " + s}
		case !c.Passive(src.Engine):
			return ClassOf{Initiator, fmt.Sprintf("fires on %s, whose engine %s is not known to be passive",
				s, src.Engine)}
		case c.Streaming(src.Engine):
			return ClassOf{Initiator, fmt.Sprintf("fires on %s (streaming engine %s)", s, src.Engine)}
		}
	}

	return ClassOf{Trigger, "fires on " + strings.Join(o.FiresOn, ", ")}
}

// Cycles checks R2 where order cannot help (docs/DESIGN.md, "Order"): an MV that must
// exist before an object R1 puts first. Problems: an MV on a refreshable view without
// TO and EMPTY (the first refresh bypasses it), an MV on a self-filling engine (it
// misses the initial snapshot). Warnings: an MV on an engine not known to be passive,
// an MV on an MV without TO (nothing flows during the install either way).
func (g *Graph) Cycles(c ClassConfig) ([]Problem, []Problem) {
	var problems, warnings []Problem
	for _, name := range g.Names() {
		o := g.Objects[name]
		if !o.IsMV() || c.Opaque[name] {
			continue
		}
		for _, s := range o.FiresOn {
			src := g.Objects[s]
			switch {
			case src.IsRMV() && !src.Empty:
				problems = append(problems, Problem{
					Object: name,
					Text: fmt.Sprintf("fires on refreshable materialized view %s, whose first refresh runs "+
						"before it exists", s),
					Advice: fmt.Sprintf("give %s a TO table and attach %s to that table, or create %s with EMPTY",
						s, name, s),
				})
			case src.IsMV():
				warnings = append(warnings, Problem{
					Object: name,
					Text:   fmt.Sprintf("fires on materialized view %s (without TO); it is created after it", s),
					Advice: fmt.Sprintf("give %s a TO table and attach %s to that table", s, name),
				})
			case src.Engine == engineView || src.IsDictionary() || src.IsRMV():
			case selfFilling[src.Engine]:
				problems = append(problems, Problem{
					Object: name,
					Text: fmt.Sprintf("fires on %s, whose engine %s fills it by itself: the MV misses the "+
						"initial snapshot", s, src.Engine),
					Advice: "load the snapshot into a table the MV reads from, or backfill after the install",
				})
			case !c.Passive(src.Engine):
				warnings = append(warnings, Problem{
					Object: name,
					Text: fmt.Sprintf("fires on %s, whose engine %s is not known to be passive: data written "+
						"before the MV exists is missed", s, src.Engine),
					Advice: "if the engine receives data only through INSERT, add it to graph.passive_engines",
				})
			}
		}
	}

	return problems, warnings
}
