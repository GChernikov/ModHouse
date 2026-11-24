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
	mvs, remote, writes := g.flowOn(name, nil)
	maps.Copy(mvs, remote)

	return mvs, writes
}

// flowOn is flow on a cluster: the views behind a Distributed table that sharded
// reports may fire on another shard, out of sight of the server of the insert; they
// are returned apart (remote), unless an insert also reaches them locally. A Distributed
// table of another database is a write into that database.
func (g *Graph) flowOn(name string, sharded map[string]bool) (map[string]bool, map[string]bool, map[string]bool) {
	w := &flowWalk{
		g: g, sharded: sharded, firing: g.firing(), seen: make(map[flowVisit]bool),
		mvs: make(map[string]bool), remote: make(map[string]bool), writes: make(map[string]bool),
	}
	w.walk(flowVisit{table: name})
	for n := range w.mvs {
		delete(w.remote, n)
	}

	return w.mvs, w.remote, w.writes
}

// flowVisit is a table reached by an insert: behind a Buffer (delayed: its views fire
// at the flush) or behind a Distributed table of several shards (faraway).
type flowVisit struct {
	table            string
	delayed, faraway bool
}

// flowWalk is the state of flowOn.
type flowWalk struct {
	g                   *Graph
	sharded             map[string]bool
	firing              map[string][]string
	seen                map[flowVisit]bool
	mvs, remote, writes map[string]bool
}

func (w *flowWalk) walk(v flowVisit) {
	if w.seen[v] || w.seen[flowVisit{table: v.table}] {
		return
	}
	w.seen[v] = true
	if o := w.g.Objects[v.table]; o != nil && o.forwards() {
		for _, d := range o.WritesInto() {
			w.writes[d] = true
			w.walk(flowVisit{d, v.delayed || o.Engine == engineBuffer, v.faraway || w.sharded[v.table]})
		}
		for _, e := range o.External {
			if e.Kind == sqlfile.RefEngine {
				w.writes[e.To] = true
			}
		}
	}
	for _, n := range w.firing[v.table] {
		w.fire(n, v)
	}
}

// fire follows a materialized view that fires on the table of v.
func (w *flowWalk) fire(n string, v flowVisit) {
	mv := w.g.Objects[n]
	switch {
	case v.delayed:
	case v.faraway:
		w.remote[n] = true
	default:
		w.mvs[n] = true
	}
	for _, d := range mv.WritesInto() {
		w.writes[d] = true
		w.walk(flowVisit{d, v.delayed, v.faraway})
	}
	for _, e := range mv.External {
		if e.Kind == sqlfile.RefTo {
			w.writes[e.To] = true
		}
	}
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

// FiresOn returns the materialized views that an insert into name fires on the server
// of the insert, and apart those that may fire on another shard: behind a Distributed
// table that sharded reports (several shards), where the row may go elsewhere.
func (g *Graph) FiresOn(name string, sharded map[string]bool) (map[string]bool, map[string]bool) {
	mvs, remote, _ := g.flowOn(name, sharded)

	return mvs, remote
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
