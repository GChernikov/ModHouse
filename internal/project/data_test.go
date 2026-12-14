package project

import (
	"strings"
	"testing"
)

// TestDataProblems: module.yaml, schema.lock and data/ name the same tables, and each file
// is the one the lock was written with.
func TestDataProblems(t *testing.T) {
	rows := []byte("{\"v\":1}\n")
	for name, tc := range map[string]struct {
		change func(*Module)
		want   string // "": no problem
	}{
		"whole":     {func(*Module) {}, ""},
		"no lock":   {func(m *Module) { m.Lock = nil }, ""},
		"no file":   {func(m *Module) { delete(m.Data, "journal") }, "j/data/journal.jsonl is missing"},
		"other row": {func(m *Module) { m.Data["journal"].Content = []byte("{\"v\":2}\n") }, "does not match schema.lock"},
		"more rows": {func(m *Module) { m.Data["journal"].Content = append(m.Data["journal"].Content, rows...) }, "does not match schema.lock"},
		"large":     {func(m *Module) { m.Data["journal"].Size = MaxDataBytes + 1 }, "over the limit"},
		"other DDL": {func(m *Module) {
			o := m.Lock.Objects["journal"]
			o.DDL += " "
			m.Lock.Objects["journal"] = o
		}, "does not match schema.lock"},
		"not declared": {func(m *Module) { m.Objects = nil }, "module j does not declare it"},
		"not locked": {func(m *Module) {
			m.Lock.Objects["journal"] = LockObject{DDL: "x"}
		}, "schema.lock has none"},
		"a stray file": {func(m *Module) { m.Data["other"] = &DataFile{} }, "belongs to no table"},
	} {
		m := &Module{
			Name:    "j",
			Objects: []ObjectEntry{{Pattern: "journal", InitialData: true}},
			Data:    map[string]*DataFile{"journal": {File: File{Content: rows}, Size: int64(len(rows))}},
			Lock: &Lock{Objects: map[string]LockObject{"journal": {
				DDL: "x", InitialData: &InitialData{Rows: 1, SHA256: DataDigest("x", rows)},
			}}},
		}
		tc.change(m)
		got := strings.Join(m.DataProblems(), "\n")
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}
