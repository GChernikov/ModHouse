package ddl

import (
	"fmt"
	"maps"
	"slices"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The flow of an insert through the graph: what it fires and writes, and whether it may
// reach outside this ClickHouse. Pure graph analysis; the Probes use it to decide what
// they may insert into.

// Unsafe returns why an insert into name may reach outside this ClickHouse ("" when it
// may not): a materialized view it fires (transitively) writes into a table of an
// engine insertable does not accept (Kafka, URL, S3, …) or of another database, or
// reads such a table or a dictionary with a source outside this server. The probes
// never insert there: in a scratch environment connected to real brokers the row would
// be produced.
func (g *Graph) Unsafe(name string, insertable func(engine string) bool) string {
	mvs, writes := g.flow(name)
	for _, w := range slices.Sorted(maps.Keys(writes)) {
		o := g.Objects[w]
		switch {
		case o == nil:
			return "the flow writes into " + w + " of another database"
		case !o.IsMV() && o.Engine != engineView && !insertable(o.Engine):
			return fmt.Sprintf("the flow writes into %s (engine %s)", w, o.Engine)
		}
	}
	for _, mv := range slices.Sorted(maps.Keys(mvs)) {
		if len(g.Objects[mv].External) > 0 {
			return fmt.Sprintf("%s reads %s of another database", mv, g.Objects[mv].External[0].To)
		}
		for _, r := range slices.Sorted(maps.Keys(g.Closure(mv))) {
			o := g.Objects[r]
			switch {
			case o.IsDictionary() && !localSource(o.Create):
				return fmt.Sprintf("%s reads dictionary %s with a source outside this server", mv, r)
			case o.IsDictionary(), o.Engine == engineView, o.Engine == engineMV, insertable(o.Engine),
				readOnlyLocal[o.Engine]:
			default:
				return fmt.Sprintf("%s reads %s (engine %s)", mv, r, o.Engine)
			}
		}
	}

	return ""
}

// unsafeRefresh returns why a refresh of an RMV may reach outside this ClickHouse: its
// target, or what an insert into the target fires, is not local storage.
func (g *Graph) unsafeRefresh(o *Object, insertable func(engine string) bool) string {
	if len(o.External) > 0 {
		return "it reads or writes " + o.External[0].To + " of another database"
	}
	for _, t := range o.WritesInto() {
		if d := g.Objects[t]; d != nil && !insertable(d.Engine) {
			return fmt.Sprintf("it writes into %s (engine %s)", t, d.Engine)
		}
		if why := g.Unsafe(t, insertable); why != "" {
			return why
		}
	}

	return ""
}

// readOnlyLocal engines read tables of this server only.
var readOnlyLocal = map[string]bool{"Merge": true, "Dictionary": true, "GenerateRandom": true}

// flow returns the materialized views an insert into name fires and the tables they
// (and Buffer / Distributed on the way) write into, transitively. The views behind a
// Buffer fire at its flush, in the server's context, not as part of the insert: they
// are not in the first map.
func (g *Graph) flow(name string) (map[string]bool, map[string]bool) {
	mvs := make(map[string]bool)
	writes := make(map[string]bool)
	type visit struct {
		table   string
		delayed bool
	}
	seen := make(map[visit]bool)
	firing := g.firing()
	var walk func(t string, delayed bool)
	walk = func(t string, delayed bool) {
		if seen[visit{t, delayed}] || seen[visit{t, false}] {
			return
		}
		seen[visit{t, delayed}] = true
		if o := g.Objects[t]; o != nil && o.forwards() {
			for _, d := range o.WritesInto() {
				writes[d] = true
				walk(d, delayed || o.Engine == engineBuffer)
			}
		}
		for _, n := range firing[t] {
			mv := g.Objects[n]
			if !delayed {
				mvs[n] = true
			}
			for _, d := range mv.WritesInto() {
				writes[d] = true
				walk(d, delayed)
			}
			for _, e := range mv.External {
				if e.Kind == sqlfile.RefTo {
					writes[e.To] = true
				}
			}
		}
	}
	walk(name, false)

	return mvs, writes
}

// firing returns, per table, the materialized views that fire on it, sorted.
func (g *Graph) firing() map[string][]string {
	out := make(map[string][]string)
	for _, n := range g.Names() {
		if mv := g.Objects[n]; mv.IsMV() {
			for _, t := range mv.FiresOn {
				out[t] = append(out[t], n)
			}
		}
	}

	return out
}

// Fires returns the materialized views that an insert into name fires, by the graph:
// the MVs firing on it, on their targets, and on the destination of a Distributed
// table, transitively (not behind a Buffer: those fire at its flush).
func (g *Graph) Fires(name string) map[string]bool {
	mvs, _ := g.flow(name)

	return mvs
}

// localSource reports whether a dictionary reads a CLICKHOUSE source of this server
// (no HOST).
func localSource(create string) bool {
	toks := sqlfile.Lex(create)
	src := false
	for i, t := range toks {
		if t.Is("CLICKHOUSE") && i > 0 && toks[i-1].Is("(") {
			src = true
		}
		if src && t.Is("HOST") {
			return false
		}
	}

	return src
}
