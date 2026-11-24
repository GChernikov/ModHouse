package rules

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/kind"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// mv_on_replace_rmv and duplicate_stream_group read the canonical DDL of schema.lock
// (ddlfacts.go): a module with schema files has a lock, so every object of a schema
// file is seen; an object only a migration creates is not.

// mvOnReplaceRMV: no materialized view fires on the target of a refreshable view
// without APPEND. Such a refresh writes into a new table and exchanges it with the
// target, so the inserts never reach the target and the view on it receives nothing
// (SERVER_FACTS addendum 2026-11-24, the rules of M0b).
type mvOnReplaceRMV struct{}

func (mvOnReplaceRMV) Name() string { return "mv_on_replace_rmv" }

func (mvOnReplaceRMV) Check(c *Context) []Violation {
	m := c.Model()
	replaced := make(map[string]string) // target → the refreshable view replacing it
	for _, n := range m.sorted() {
		if n.kind != kind.RMV || appends(n.lock.DDL) {
			continue
		}
		for to, ref := range n.lock.After {
			if ref == string(sqlfile.RefTo) {
				replaced[to] = n.name
			}
		}
	}
	fired := firedViews(c.Project)
	var out []Violation
	for _, target := range slices.Sorted(maps.Keys(replaced)) {
		for _, view := range fired[target] {
			n := m.nodes[view]
			if n == nil || n.kind != kind.MV {
				continue
			}
			out = append(out, n.violation(fmt.Sprintf("materialized view %s fires on %s, which the refreshable "+
				"view %s replaces on every refresh (no APPEND): the rows reach a new table exchanged with %s, "+
				"so %s receives nothing; read the source of %s, or refresh it with APPEND",
				view, target, replaced[target], target, view, replaced[target])))
		}
	}

	return out
}

// appends reports whether the DDL of a refreshable view has APPEND in its REFRESH
// clause (before AS, at depth 0).
func appends(ddl string) bool {
	toks, depth := topLevel(ddl)
	for i, t := range toks {
		switch {
		case depth[i] != 0:
		case t.Is("AS"):
			return false
		case t.Is("APPEND"):
			return true
		}
	}

	return false
}

// dictQueryQualified: the tables in the QUERY of a ClickHouse source of a dictionary
// name their database. The server looks an unqualified one up in the default database
// of the user of the source, also when the source has DB, so the dictionary loads only
// for a user whose default database is the right one (SERVER_FACTS addendum
// 2026-11-24). The TABLE of a source without DB is the dictionary's database and is
// not reported. It reads the schema files, not schema.lock: the canonical DDL drops
// the qualifier of the own database.
type dictQueryQualified struct{}

func (dictQueryQualified) Name() string { return "dict_query_qualified" }

func (dictQueryQualified) Check(c *Context) []Violation {
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		for _, st := range c.Statements(sf.File) {
			cr, ok := sqlfile.ParseCreate(st)
			if !ok || cr.Kind != sqlfile.Dictionary {
				continue
			}
			var bare []string
			for _, r := range sqlfile.ScanRefs(st.Text()).QueryRefs {
				if r.Database == "" && !slices.Contains(bare, r.Name) {
					bare = append(bare, r.Name)
				}
			}
			if len(bare) == 0 {
				continue
			}
			out = append(out, Violation{
				Module: sf.Module.Name, Path: sf.File.Path, Line: st.Line,
				Message: fmt.Sprintf("the QUERY of dictionary %s reads %s without a database: the server looks "+
					"such a table up in the default database of the user of the source, whatever its DB; "+
					"write the database (db.%s)", cr.Name, strings.Join(bare, ", "), bare[0]),
			})
		}
	}

	return out
}

// duplicateStreamGroup: two Kafka tables of the project do not read one topic of one
// broker list in one consumer group. Kafka gives each message of a group to one of its
// consumers, so the two tables silently share the messages. During a move to a new
// table it can be on purpose (a warning). Values with ${VAR} are compared after the
// substitution when the variable is defined, else as written.
type duplicateStreamGroup struct{}

func (duplicateStreamGroup) Name() string { return "duplicate_stream_group" }

func (duplicateStreamGroup) Check(c *Context) []Violation {
	type reader struct {
		name, topic string
	}
	first := make(map[string]reader) // broker list, group and topic → the first table
	var out []Violation
	for _, n := range c.Model().sorted() {
		if n.engine != "Kafka" {
			continue
		}
		brokers, topics, group := kafkaSource(n.lock.DDL, c.Vars)
		if group == "" {
			continue // a named collection: its values are not in the DDL
		}
		var shared []string
		var with []string
		for _, topic := range topics {
			key := brokers + "\x00" + group + "\x00" + topic
			r, ok := first[key]
			if !ok {
				first[key] = reader{n.name, topic}

				continue
			}
			shared = append(shared, topic)
			if !slices.Contains(with, r.name) {
				with = append(with, r.name)
			}
		}
		if len(shared) > 0 {
			out = append(out, n.violation(fmt.Sprintf("Kafka table %s reads topic %s in consumer group %s like %s: "+
				"Kafka gives each message of a group to one consumer, so the tables silently share the "+
				"messages; give each table its own kafka_group_name, unless a move to a new table is under way",
				n.name, strings.Join(shared, ", "), group, strings.Join(with, ", "))))
		}
	}

	return out
}

// kafkaSource returns the broker list, the topics and the consumer group of a Kafka
// table: from its SETTINGS, else from the arguments of the engine (Kafka(brokers,
// topics, group, format)). A named collection gives an empty group.
func kafkaSource(ddl string, vars envsub.Lookup) (string, []string, string) {
	brokers, _ := setting(ddl, "kafka_broker_list")
	topics, _ := setting(ddl, "kafka_topic_list")
	group, _ := setting(ddl, "kafka_group_name")
	if args := engineArgs(ddl); len(args) >= 3 {
		brokers, topics, group = cmp.Or(brokers, args[0]), cmp.Or(topics, args[1]), cmp.Or(group, args[2])
	}
	expand := func(s string) string {
		if vars == nil {
			return s
		}
		if v, err := envsub.Expand(s, vars); err == nil {
			return v
		}

		return s
	}
	var list []string
	for t := range strings.SplitSeq(expand(topics), ",") {
		if t = strings.TrimSpace(t); t != "" {
			list = append(list, t)
		}
	}

	return strings.ReplaceAll(expand(brokers), " ", ""), list, expand(group)
}

// engineArgs returns the string arguments of ENGINE = Name(…) of a DDL.
func engineArgs(ddl string) []string {
	toks, depth := topLevel(ddl)
	for i := 0; i+3 < len(toks); i++ {
		if depth[i] != 0 || !toks[i].Is("ENGINE") || !toks[i+1].Is("=") || !toks[i+3].Is("(") {
			continue
		}
		var out []string
		for j := i + 4; j < len(toks) && depth[j] > 0; j++ {
			if depth[j] == 1 && toks[j].Kind == sqlfile.String {
				out = append(out, strings.Trim(toks[j].Text, "'"))
			}
		}

		return out
	}

	return nil
}
