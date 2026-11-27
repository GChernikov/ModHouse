package rules

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/kind"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The model checks (docs/research/DWH_LAYERS.md, "Model checks"): built in, off by
// default, turned on in modhouse.yaml rules. Each reads the model of schema.lock
// (Context.Model): what the server told or confirmed when the lock was written.

// aggregateTarget: a materialized view whose outer query aggregates writes into an
// aggregating engine: a plain MergeTree keeps one partial row per insert block. A view
// that only picks rows (the latest state per key, deduplication) may write into a
// ReplacingMergeTree, which keeps one row per key. Refreshable views are not checked (a
// refresh reads the whole source).
type aggregateTarget struct{}

func (aggregateTarget) Name() string { return "aggregate_target" }

func (aggregateTarget) Params() map[string]ParamKind {
	return map[string]ParamKind{"engines": ParamList}
}

var (
	aggregatingEngines = []string{"*AggregatingMergeTree", "*SummingMergeTree"}
	// replacing keeps one row per key: the target of a view that picks rows.
	replacing = []string{"*ReplacingMergeTree"}
)

func (r aggregateTarget) Check(c *Context) []Violation {
	engines := append(slices.Clone(aggregatingEngines), c.list(r.Name(), "engines", nil)...)
	m := c.Model()
	var out []Violation
	var skipped []string
	for _, n := range m.sorted() {
		if n.kind != kind.MV || !n.lock.Aggregates {
			continue
		}
		t := m.target(n)
		if t == nil {
			for to, ref := range n.lock.After {
				if ref == string(sqlfile.RefTo) && !n.lock.Confirmed(to) {
					skipped = append(skipped, n.name+" → "+to+" (to)")
				}
			}

			continue
		}
		if t.role != "" || t.engine == "Distributed" || matchesAny(engines, t.engine) ||
			n.lock.PicksRows && matchesAny(replacing, t.engine) {
			continue // a sink or a pass-through, a Distributed table forwarding to the storage
		}
		effect := "each insert block becomes partial rows that nothing merges"
		if matchesAny(replacing, t.engine) {
			effect = "each insert block becomes partial rows, of which a merge keeps one per key (the view " +
				"aggregates by more than argMax, max, any or anyLast)"
		}
		out = append(out, n.violation(fmt.Sprintf("materialized view %s aggregates (GROUP BY or an aggregate "+
			"function in its outer query) but writes into %s (engine %s): %s; write into an engine of %s "+
			"(or add one to rules.aggregate_target.engines)",
			n.name, t.name, t.engine, effect, strings.Join(engines, ", "))))
	}
	noteSkipped(c, r.Name(), skipped)

	return out
}

// noteUnknown notes a table a check of streams skips: written by a view whose target the
// server did not confirm, it may be a sink rather than a source.
func noteUnknown(c *Context, rule string, n *node) {
	if n.role == roleUnknown {
		c.Note(rule, fmt.Sprintf("not checked: %s (engine %s) is written by %s, a target the server did not "+
			"confirm (ClickHouse 26.8+ records it): a sink or a source", n.name, n.engine,
			strings.Join(c.Model().maybe[n.name], ", ")))
	}
}

func matchesAny(patterns []string, s string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, s); ok {
			return true
		}
	}

	return false
}

// streamConsumed: a stream that is a source (not a sink a view writes into) is read by a
// materialized view: one without is a consumer group nobody reads, or an unfinished
// change.
type streamConsumed struct{}

func (streamConsumed) Name() string { return "stream_consumed" }

func (r streamConsumed) Check(c *Context) []Violation {
	if c.Streaming == nil {
		return nil
	}
	fired := firedViews(c.Project)
	var out []Violation
	for _, n := range c.Model().sorted() {
		noteUnknown(c, r.Name(), n)
		if n.role != roleSource || n.kind != kind.Table || !c.Streaming(n.engine) || len(fired[n.name]) > 0 {
			continue
		}
		out = append(out, n.violation(fmt.Sprintf("stream %s (engine %s) is read by no materialized view and "+
			"written by none: nothing consumes it", n.name, n.engine)))
	}

	return out
}

// singleWriter: a table is the target of at most one materialized view; a table that
// several views write into on purpose (a union) is allowed in objects of module.yaml. With scope raw
// only a raw table is checked (the target of a view over a stream): it is written only
// by its views over streams, as another writer mixes landing data with derived rows.
type singleWriter struct{}

func (singleWriter) Name() string { return "single_writer" }

func (singleWriter) Params() map[string]ParamKind { return map[string]ParamKind{"scope": ParamString} }

func (singleWriter) Choices() map[string][]string {
	return map[string][]string{"scope": {scopeAll, scopeRaw}}
}

// Scopes of single_writer.
const (
	scopeAll = "all"
	scopeRaw = "raw"
)

func (r singleWriter) Check(c *Context) []Violation {
	m := c.Model()
	if c.str(r.Name(), "scope", scopeAll) == scopeRaw {
		return r.raw(c, m)
	}
	var out []Violation
	for _, n := range m.sorted() {
		if ws := m.writers[n.name]; len(ws) > 1 && n.role == "" {
			out = append(out, n.violation(fmt.Sprintf("%s is written by %d views (%s): if it is a union on purpose, "+
				"allow single_writer for it in objects of module.yaml", n.name, len(ws), strings.Join(ws, ", "))))
		}
	}

	return out
}

// raw is scope raw: a table written by a view over a stream and by another view.
func (r singleWriter) raw(c *Context, m *model) []Violation {
	if c.Streaming == nil {
		return nil
	}
	overStream := func(view string) bool {
		v := m.nodes[view]
		if v == nil {
			return false
		}
		for to, ref := range v.lock.After {
			if t := m.nodes[to]; ref == refFiresOn && t != nil && t.kind == kind.Table && c.Streaming(t.engine) {
				return true
			}
		}

		return false
	}
	var out []Violation
	for _, n := range m.sorted() {
		var stream, other []string
		for _, w := range m.writers[n.name] {
			if overStream(w) {
				stream = append(stream, w)
			} else {
				other = append(other, w)
			}
		}
		if len(stream) == 0 || len(other) == 0 {
			continue
		}
		out = append(out, n.violation(fmt.Sprintf("raw table %s is written by %s over a stream and also by %s: "+
			"keep a raw table to what its stream delivers and write derived rows into another table",
			n.name, strings.Join(stream, ", "), strings.Join(other, ", "))))
	}

	return out
}

// unreadObjects: a table or a dictionary of a layer before the last and not public is
// read by something of the project (a confirmed reference): a dead end is a forgotten
// object or a missing reader. An object read from outside (the application) is allowed
// in objects of its module.yaml; sources (stream_consumed), sinks and pass-throughs are
// not checked. The
// destination of a Distributed or Buffer table (engine) is read through it. Needs a
// schema.lock in every module with schema files.
type unreadObjects struct{}

func (unreadObjects) Name() string { return "unread_objects" }

func (r unreadObjects) Check(c *Context) []Violation {
	ls := c.Layers
	if ls.Empty() {
		return nil
	}
	for _, m := range c.Project.Modules {
		if len(m.Schema) > 0 && m.Lock == nil {
			c.Note(r.Name(), "not checked: module "+m.Name+" has no schema.lock, so what it reads is unknown")

			return nil
		}
	}
	mod := c.Model()
	read, mentioned := make(map[string]bool), make(map[string]bool)
	for _, n := range mod.nodes {
		reads, _ := mod.reads(c, n)
		for _, rd := range reads {
			read[rd.to] = true
		}
		for to, ref := range n.lock.After {
			mentioned[to] = mentioned[to] || slices.Contains(readKinds, ref)
			// A Distributed (or Buffer) table reads its destination on every SELECT.
			read[to] = read[to] || ref == string(sqlfile.RefEngine)
		}
	}
	last := ls.Order[len(ls.Order)-1]
	var out []Violation
	var skipped []string
	for _, n := range mod.sorted() {
		switch {
		case n.kind != kind.Table && n.kind != kind.Dict,
			n.layer == "" || n.layer == last || ls.IsPublic(n.layer),
			n.role != "", read[n.name]:
			continue
		case mentioned[n.name]:
			skipped = append(skipped, n.name)

			continue
		}
		out = append(out, n.violation(fmt.Sprintf("%s %s (layer %s) is read by nothing in the project: drop it, "+
			"or, if something outside reads it, allow it in objects of module.yaml: "+
			"{%s: {allow: {unread_objects: <reason>}}}", n.kind, n.name, n.layer, n.name)))
	}
	if len(skipped) > 0 {
		c.Note(r.Name(), "not checked, referenced only in ways the server did not confirm: "+
			strings.Join(skipped, ", "))
	}

	return out
}

// streamErrors: a stream that is a source handles bad messages by its engine's error mode
// (stream or a dead letter queue): with the default, one bad message stops the consumer,
// and a number of broken messages to skip drops them, kept nowhere. In mode stream a bad
// message reaches every view as a row of default values with the error in _error, so each
// view over the stream reads _error; _error is String of Kafka and Nullable(String) of
// FileLog, empty or NULL for a good message, so the advice is coalesce (TestStreamFacts,
// TestStreamErrorColumns).
type streamErrors struct{}

func (streamErrors) Name() string { return "stream_errors" }

func (streamErrors) Params() map[string]ParamKind { return map[string]ParamKind{"engines": ParamList} }

// ignoringErrors returns the views that fire on stream n and do not read its _error
// column (a name in the canonical DDL of the lock), sorted.
func ignoringErrors(m *model, n *node) []string {
	var out []string
	for _, v := range m.sorted() {
		if v.lock.After[n.name] != refFiresOn {
			continue
		}
		if !slices.ContainsFunc(sqlfile.LexCode(v.lock.DDL), func(t sqlfile.Token) bool {
			return t.IsName() && t.Value == "_error"
		}) {
			out = append(out, v.name)
		}
	}

	return out
}

// skipBroken are the settings of the streaming engines that skip a number of messages
// they cannot parse (FileLog has none); pinned against the server by
// TestStreamSettingNames.
var skipBroken = map[string]string{
	"Kafka": "kafka_skip_broken_messages", "RabbitMQ": "rabbitmq_skip_broken_messages",
	"NATS": "nats_skip_broken_messages",
}

// errorModes are the settings of the error mode of the streaming engines.
var errorModes = map[string]string{
	"Kafka": "kafka_handle_error_mode", "RabbitMQ": "rabbitmq_handle_error_mode",
	"NATS": "nats_handle_error_mode", "FileLog": "handle_error_mode",
}

func (r streamErrors) Check(c *Context) []Violation {
	engines := c.list(r.Name(), "engines", []string{"Kafka", "RabbitMQ", "NATS", "FileLog"})
	var out []Violation
	for _, n := range c.Model().sorted() {
		noteUnknown(c, r.Name(), n)
		name, ok := errorModes[n.engine]
		if n.role != roleSource || !ok || !slices.Contains(engines, n.engine) {
			continue
		}
		if v, set := setting(n.lock.DDL, name); set && v != "default" {
			if vs := ignoringErrors(c.Model(), n); v == "stream" && len(vs) > 0 {
				out = append(out, n.violation(fmt.Sprintf("stream %s sets %s = 'stream', and its view(s) %s "+
					"do not read _error: each message it cannot parse reaches them as a row of default values; filter "+
					"WHERE coalesce(_error, '') = '' and keep the errors with a view over _error", n.name, name,
					strings.Join(vs, ", "))))
			}

			continue
		}
		if v, set := setting(n.lock.DDL, skipBroken[n.engine]); set && v != "0" {
			out = append(out, n.violation(fmt.Sprintf("stream %s (engine %s) sets %s = %s: up to %s messages "+
				"of a block it cannot parse are dropped and kept nowhere; set %s = 'stream' and keep the errors "+
				"with a view over _error", n.name, n.engine, skipBroken[n.engine], v, v, name)))

			continue
		}
		out = append(out, n.violation(fmt.Sprintf("stream %s (engine %s) does not set %s: one message it cannot "+
			"parse stops its consumer; set it to 'stream' and keep the errors with a view over _error",
			n.name, n.engine, name)))
	}

	return out
}

// publicDocumented: an object of a public layer and, with columns (default), each of
// its columns have a COMMENT: they are the contract of whoever reads them.
type publicDocumented struct{}

func (publicDocumented) Name() string { return "public_documented" }

func (publicDocumented) Params() map[string]ParamKind {
	return map[string]ParamKind{"columns": ParamBool}
}

func (r publicDocumented) Check(c *Context) []Violation {
	columns := c.flag(r.Name(), "columns", true)
	var out []Violation
	for _, n := range c.Model().sorted() {
		if n.layer == "" || !c.Layers.IsPublic(n.layer) || n.kind == kind.MV || n.kind == kind.RMV {
			continue
		}
		commented, bare := comments(n.lock.DDL)
		if !commented {
			out = append(out, n.violation(fmt.Sprintf("%s %s of public layer %s has no COMMENT", n.kind, n.name,
				n.layer)))
		}
		if columns && len(bare) > 0 {
			out = append(out, n.violation(fmt.Sprintf("%s %s of public layer %s: %d column(s) without COMMENT (%s)",
				n.kind, n.name, n.layer, len(bare), strings.Join(bare, ", "))))
		}
	}

	return out
}

// publicTested: an object of a public layer has a contract (tests/contracts of its
// module, docs/spec/TESTS_FORMAT.md).
type publicTested struct{}

func (publicTested) Name() string { return "public_tested" }

func (r publicTested) Check(c *Context) []Violation {
	var out []Violation
	for _, n := range c.Model().sorted() {
		if n.layer == "" || !c.Layers.IsPublic(n.layer) || n.kind == kind.MV || n.kind == kind.RMV ||
			slices.Contains(n.module.Contracts, n.name) {
			continue
		}
		out = append(out, n.violation(fmt.Sprintf("%s %s of public layer %s has no contract "+
			"(tests/contracts/%s.csv)", n.kind, n.name, n.layer, n.name)))
	}

	return out
}

// publicContract: with a base ref (modhouse check), an object of a public layer keeps its
// columns: none dropped or renamed, no type changed but to a compatible one, the object
// not dropped, unless a migration added since the base marks the change
// (-- +modhouse breaking <object>: <reason>). It compares system.columns of the base and
// the head installed into scratch databases, so it runs in check consistency; as a
// static rule it checks nothing.
type publicContract struct{}

func (publicContract) Name() string { return "public_contract" }

func (publicContract) Params() map[string]ParamKind { return map[string]ParamKind{"allow": ParamList} }

func (publicContract) Check(*Context) []Violation { return nil }

// PublicObjects returns the objects of the public layers with their module: tables,
// views and dictionaries (a materialized view is the arrow into its target).
func (c *Context) PublicObjects() map[string]string {
	out := make(map[string]string)
	for _, n := range c.Model().nodes {
		if n.layer != "" && c.Layers.IsPublic(n.layer) && n.kind != kind.MV && n.kind != kind.RMV {
			out[n.name] = n.module.Name
		}
	}

	return out
}

// downRoundtrip: the migrations added since the base that all have Down return the
// schema to the base when rolled back and to HEAD when run again (Up → Down → Up in a
// scratch database). It runs in check consistency; as a static rule it checks nothing.
// A module with a new migration without Down is not checked: Down is not required.
type downRoundtrip struct{}

func (downRoundtrip) Name() string { return "down_roundtrip" }

func (downRoundtrip) Check(*Context) []Violation { return nil }
