package rules

import (
	"testing"

	"github.com/gchernikov/modhouse/internal/kind"
	"github.com/gchernikov/modhouse/internal/project"
)

// The layer of an object by its role and its hints: a source and a sink by the layer
// prefix of their name or the folder of their file (else the first layer, none), the
// prefix read after the literal prefix of the naming pattern of their kind.
func TestLayerOf(t *testing.T) {
	c := &Context{
		Layers: project.Layers{
			Order: []string{project.LayerSource, "raw", "core"}, Prefixes: map[string][]string{"raw": {"raw_"}},
		},
		Naming: project.Naming{Kinds: map[string]string{kind.View: "v_*"}},
	}
	core := &project.Module{Name: "core"}
	m := &model{nodes: map[string]*node{}, writers: map[string][]string{}, maybe: map[string][]string{}}
	for _, tc := range []struct {
		n    node
		want string
	}{
		{node{name: "raw_events", kind: kind.Table, role: roleSource}, "raw"},
		{node{name: "events", kind: kind.Table, role: roleSource, rel: "kafka/events.sql"}, project.LayerSource},
		{node{name: "events", kind: kind.Table, role: roleSource, rel: "raw/events.sql"}, "raw"},
		{node{name: "raw_out", kind: kind.Table, role: roleSink, rel: "core/raw_out.sql"}, "raw"},
		{node{name: "out", kind: kind.Table, role: roleSink, rel: "core/out.sql"}, "core"},
		{node{name: "out", kind: kind.Table, role: roleSink}, ""},
		{node{name: "v_raw_x", kind: kind.View}, "raw"},
		{node{name: "v_x", kind: kind.View, rel: "core/sub/v_x.sql"}, "core"},
		{node{name: "v_x", kind: kind.View, rel: "v_x.sql"}, ""},
	} {
		n := tc.n
		n.module = core
		if got := c.layerOf(m, &n); got != tc.want {
			t.Errorf("%s (%s): layer %q, want %q", n.name, n.role, got, tc.want)
		}
	}
}

// The kind and engine of a schema object come from its schema.lock entry; the engine of
// the DDL there only for a table (the inner engine of a materialized view without TO is
// not the engine of the view).
func TestKindFromLock(t *testing.T) {
	c := &Context{}
	for _, tc := range []struct{ name, src, ddl, kind, engine string }{
		{
			"t", "CREATE TABLE t (a UInt8) ENGINE = Memory", "CREATE TABLE t (a UInt8) ENGINE = MergeTree ORDER BY a",
			kind.Table, "MergeTree",
		},
		{
			"mv", "CREATE MATERIALIZED VIEW mv ENGINE = Memory AS SELECT 1 AS a",
			"CREATE MATERIALIZED VIEW mv (a UInt8) ENGINE = Memory AS SELECT 1 AS a", kind.MV, "MaterializedView",
		},
	} {
		m := &project.Module{Name: "m", Lock: &project.Lock{Objects: map[string]project.LockObject{
			tc.name: {Kind: tc.kind, DDL: tc.ddl},
		}}}
		k, engine := c.Kind(SchemaFile{Module: m, File: &project.File{Path: tc.name + ".sql", Content: []byte(tc.src)}})
		if k != tc.kind || engine != tc.engine {
			t.Errorf("%s: %s %s, want %s %s", tc.name, k, engine, tc.kind, tc.engine)
		}
	}
}
