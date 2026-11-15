package rules

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The model checks (docs/research/DWH_LAYERS.md, "Model checks"): built in, off by
// default, turned on in modhouse.yaml rules. Each reads the model of schema.lock
// (Context.Model): what the server told or confirmed when the lock was written.

// aggregateTarget: a materialized view whose outer query aggregates writes into an
// aggregating engine: a plain MergeTree keeps one partial row per insert block.
// Refreshable views are not checked (a refresh reads the whole source).
type aggregateTarget struct{}

func (aggregateTarget) Name() string { return "aggregate_target" }

func (aggregateTarget) Params() map[string]ParamKind {
	return map[string]ParamKind{"engines": ParamList}
}

var aggregatingEngines = []string{"*AggregatingMergeTree", "*SummingMergeTree"}

func (r aggregateTarget) Check(c *Context) []Violation {
	engines := append(slices.Clone(aggregatingEngines), c.list(r.Name(), "engines", nil)...)
	m := c.Model()
	var out []Violation
	var skipped []string
	for _, n := range m.sorted() {
		if n.kind != project.KindMV || !n.lock.Aggregates {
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
		if t.role != "" || t.engine == "Distributed" || matchesAny(engines, t.engine) {
			continue // a sink or a pass-through, a Distributed table forwarding to the storage
		}
		out = append(out, n.violation(fmt.Sprintf("materialized view %s aggregates (GROUP BY or an aggregate "+
			"function in its outer query) but writes into %s (engine %s): each insert block becomes partial rows "+
			"that nothing merges; write into an engine of %s (or add one to rules.aggregate_target.engines)",
			n.name, t.name, t.engine, strings.Join(engines, ", "))))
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
		if n.role != roleSource || n.kind != project.KindTable || !c.Streaming(n.engine) || len(fired[n.name]) > 0 {
			continue
		}
		out = append(out, n.violation(fmt.Sprintf("stream %s (engine %s) is read by no materialized view and "+
			"written by none: nothing consumes it", n.name, n.engine)))
	}

	return out
}

// rawSingleWriter: a raw table (the target of a materialized view over a stream) is
// written only by its views over streams: another writer mixes landing data with derived
// rows.
type rawSingleWriter struct{}

func (rawSingleWriter) Name() string { return "raw_single_writer" }

func (r rawSingleWriter) Check(c *Context) []Violation {
	if c.Streaming == nil {
		return nil
	}
	m := c.Model()
	overStream := func(view string) bool {
		v := m.nodes[view]
		if v == nil {
			return false
		}
		for to, ref := range v.lock.After {
			if t := m.nodes[to]; ref == refFiresOn && t != nil && t.kind == project.KindTable && c.Streaming(t.engine) {
				return true
			}
		}

		return false
	}
	var out []Violation
	for _, n := range m.sorted() {
		ws := m.writers[n.name]
		var stream, other []string
		for _, w := range ws {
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

// singleWriter: a table is the target of at most one materialized view; a table that
// several views write into on purpose (a union) is exempted by policy.
type singleWriter struct{}

func (singleWriter) Name() string { return "single_writer" }

func (r singleWriter) Check(c *Context) []Violation {
	m := c.Model()
	var out []Violation
	for _, n := range m.sorted() {
		if ws := m.writers[n.name]; len(ws) > 1 && n.role == "" {
			out = append(out, n.violation(fmt.Sprintf("%s is written by %d views (%s): if it is a union on purpose, "+
				"exempt it from single_writer by a policy", n.name, len(ws), strings.Join(ws, ", "))))
		}
	}

	return out
}

// forbiddenNames: no object name starts or ends with a marker of a leftover (tmp_,
// _old, …). The final schema only: a migration may use such names on the way.
type forbiddenNames struct{}

func (forbiddenNames) Name() string { return "forbidden_names" }

func (forbiddenNames) Params() map[string]ParamKind {
	return map[string]ParamKind{"prefixes": ParamList, "suffixes": ParamList}
}

func (r forbiddenNames) Check(c *Context) []Violation {
	prefixes := c.list(r.Name(), "prefixes", []string{"tmp_", "bak_", "test_"})
	suffixes := c.list(r.Name(), "suffixes", []string{"_old", "_copy", "_bak", "_tmp"})
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		for _, obj := range objectNames(c, sf.File) {
			name := strings.TrimPrefix(obj.name, sf.Module.Prefix)
			for _, p := range prefixes {
				if strings.HasPrefix(name, p) {
					out = append(out, Violation{
						Module: sf.Module.Name, Path: sf.File.Path, Line: obj.line,
						Message: fmt.Sprintf("%s starts with %q, a mark of a leftover object", obj.name, p),
					})
				}
			}
			for _, s := range suffixes {
				if strings.HasSuffix(name, s) {
					out = append(out, Violation{
						Module: sf.Module.Name, Path: sf.File.Path, Line: obj.line,
						Message: fmt.Sprintf("%s ends with %q, a mark of a leftover object", obj.name, s),
					})
				}
			}
		}
	}

	return out
}

// unreadObjects: a table or a dictionary of a layer before the last and not public is
// read by something of the project (a confirmed reference): a dead end is a forgotten
// object or a missing reader. Objects read from outside (the application) are listed in
// external; sources (stream_consumed), sinks and pass-throughs are not checked. Needs a
// schema.lock in every module with schema files.
type unreadObjects struct{}

func (unreadObjects) Name() string { return "unread_objects" }

func (unreadObjects) Params() map[string]ParamKind {
	return map[string]ParamKind{"external": ParamList}
}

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
	external := c.list(r.Name(), "external", nil)
	mod := c.Model()
	read, mentioned := make(map[string]bool), make(map[string]bool)
	for _, n := range mod.nodes {
		reads, _ := mod.reads(c, n)
		for _, rd := range reads {
			read[rd.to] = true
		}
		for to, ref := range n.lock.After {
			mentioned[to] = mentioned[to] || slices.Contains(readKinds, ref)
		}
	}
	last := ls.Order[len(ls.Order)-1]
	var out []Violation
	var skipped []string
	for _, n := range mod.sorted() {
		switch {
		case n.kind != project.KindTable && n.kind != project.KindDict,
			n.layer == "" || n.layer == last || ls.IsPublic(n.layer),
			n.role != "", read[n.name], matchesAny(external, n.name):
			continue
		case mentioned[n.name]:
			skipped = append(skipped, n.name)

			continue
		}
		out = append(out, n.violation(fmt.Sprintf("%s %s (layer %s) is read by nothing in the project: drop it, "+
			"or list it in rules.unread_objects.external if something outside reads it", n.kind, n.name, n.layer)))
	}
	if len(skipped) > 0 {
		c.Note(r.Name(), "not checked, referenced only in ways the server did not confirm: "+
			strings.Join(skipped, ", "))
	}

	return out
}

// rawRetention: a raw table has a TTL; landing data otherwise grows without bound. The
// raw tables are those of the layers in layers (default raw) and the targets of views
// over streams.
type rawRetention struct{}

func (rawRetention) Name() string { return "raw_retention" }

func (rawRetention) Params() map[string]ParamKind {
	return map[string]ParamKind{"min": ParamString, "layers": ParamList}
}

func (r rawRetention) Check(c *Context) []Violation {
	layers := c.list(r.Name(), "layers", []string{"raw"})
	minimum, hasMin := parseInterval(c.str(r.Name(), "min", ""))
	m := c.Model()
	var out []Violation
	for _, n := range m.sorted() {
		if n.kind != project.KindTable || n.role != "" || !slices.Contains(layers, n.layer) && !c.isRaw(m, n) {
			continue
		}
		has, seconds := ttl(n.lock.DDL)
		switch {
		case !has:
			out = append(out, n.violation(fmt.Sprintf("raw table %s has no TTL: landing data grows without bound",
				n.name)))
		case hasMin && seconds > 0 && seconds < minimum:
			out = append(out, n.violation(fmt.Sprintf("raw table %s keeps its rows for less than %s",
				n.name, c.str(r.Name(), "min", ""))))
		}
	}

	return out
}

// isRaw reports whether a table is the target of a view over a stream (a confirmed to).
func (c *Context) isRaw(m *model, n *node) bool {
	for _, w := range m.writers[n.name] {
		for to, ref := range m.nodes[w].lock.After {
			if t := m.nodes[to]; ref == refFiresOn && t != nil && t.role == roleSource && c.Streaming != nil &&
				c.Streaming(t.engine) {
				return true
			}
		}
	}

	return false
}

// streamErrors: a stream that is a source handles bad messages (its engine's error mode
// set to stream or a dead letter queue): with the default, one bad message stops the
// consumer.
type streamErrors struct{}

func (streamErrors) Name() string { return "stream_errors" }

func (streamErrors) Params() map[string]ParamKind { return map[string]ParamKind{"engines": ParamList} }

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
		if n.layer == "" || !c.Layers.IsPublic(n.layer) || n.kind == project.KindMV || n.kind == project.KindRMV {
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
		if n.layer == "" || !c.Layers.IsPublic(n.layer) || n.kind == project.KindMV || n.kind == project.KindRMV ||
			slices.Contains(n.module.Contracts, n.name) {
			continue
		}
		out = append(out, n.violation(fmt.Sprintf("%s %s of public layer %s has no contract "+
			"(tests/contracts/*.yaml with table: %s)", n.kind, n.name, n.layer, n.name)))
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
		if n.layer != "" && c.Layers.IsPublic(n.layer) && n.kind != project.KindMV && n.kind != project.KindRMV {
			out[n.name] = n.module.Name
		}
	}

	return out
}
