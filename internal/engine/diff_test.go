package engine

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

func TestVanishedReplacement(t *testing.T) {
	const name = "_tmp_replace_4a63128a04297a6b_iaykreng454a637c"
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name, fmt.Errorf("show create: %w", &clickhouse.Exception{Code: 390}), true},
		{name, &clickhouse.Exception{Code: 60}, true},
		{name, &clickhouse.Exception{Code: 497}, false},
		{"orders", &clickhouse.Exception{Code: 390}, false},
		{"_tmp_replace_orders", &clickhouse.Exception{Code: 60}, false},
		{name, errors.New("connection lost"), false},
	} {
		if got := vanishedReplacement(tc.name, tc.err); got != tc.want {
			t.Errorf("%s: %v: got %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

// TestDiffFires: a view of both databases that fires on other tables differs, in any
// order of the tables; a view of one database only is left to OnlySource / OnlyTarget.
func TestDiffFires(t *testing.T) {
	src := map[string][]string{"mv": {"orders"}, "mv2": {"b", "a"}, "gone": {"x"}}
	tgt := map[string][]string{"mv2": {"a", "b"}, "new": {"y"}, "mv3": {"t"}}
	both := func(v string) bool { return v != "gone" && v != "new" }
	got := diffFires(src, tgt, both)
	want := []FiresDiff{
		{View: "mv", Source: []string{"orders"}, Target: []string{}},
		{View: "mv3", Source: []string{}, Target: []string{"t"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

// An object dumped from the server with an argument of a parameterised view hidden is
// refused also when no statement of the history defined it: a String parameter takes
// '[HIDDEN]' as a value, so no proof would fail on its file.
func TestHiddenViewArgWithoutOrigin(t *testing.T) {
	pv := &provenance{origins: map[string]*sqlfile.Origin{}}
	pv.hiddenViewArg("g", "c")
	if len(pv.problems) != 1 {
		t.Fatalf("problems: %+v", pv.problems)
	}
	if got := pv.problems[0].String(); got != "g/c: "+pv.problems[0].Reason {
		t.Errorf("problem without a statement: %s", got)
	}
}

// A touched object is regenerated from history regardless of what its old lock says.
// No Engine or Canonicalizer is needed to reject this shortcut.
func TestUnchangedSkipsTouchedObject(t *testing.T) {
	for _, scripts := range [][]sqlfile.Script{
		{{Raw: "CREATE TABLE t (id UInt64) ENGINE = Memory"}},
		{
			{Schema: true, Raw: "CREATE TABLE t (id UInt64) ENGINE = Memory"},
			{Raw: "ALTER TABLE t ADD COLUMN x UInt8"},
		},
	} {
		pv := &provenance{scripts: scripts, origins: sqlfile.History(scripts, nil)}
		m := &Module{Lock: &project.Lock{Objects: map[string]project.LockObject{
			"t": {DDL: "CREATE TABLE t (id UInt64) ENGINE = Memory"},
		}}}
		if _, ok := (&Engine{}).unchanged(t.Context(), nil, pv, m, &File{}, "t", ""); ok {
			t.Fatal("a touched object kept its old lock")
		}
	}
}

// Refusals point to the last writer if known, otherwise the definition, otherwise
// only the object. A hidden view argument prefers the last defining ALTER.
func TestProvenanceProblemLocation(t *testing.T) {
	scripts := []sqlfile.Script{
		{Path: "create.sql", Raw: "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id"},
		{Path: "alter.sql", Raw: "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = ${N}"},
	}
	pv := &provenance{scripts: scripts, origins: sqlfile.History(scripts, nil)}
	pv.report("m", "t", pv.writer("t", "setting.parts_to_throw_insert"), "writer")
	pv.report("m", "t", nil, "definition")
	pv.hiddenViewArg("m", "t")
	pv.report("m", "unknown", nil, "unknown")
	want := []string{"alter.sql", "create.sql", "alter.sql", ""}
	for i, p := range pv.problems {
		if p.Path != want[i] || (p.Path != "" && p.Line != 1) {
			t.Errorf("problem %d: %+v, want path %q", i, p, want[i])
		}
	}
}

// Loss is lexical, not determined by the expanded values. Ordinary and
// unchanged files need no history or output scan; different bindings still fail.
func TestLostBindings(t *testing.T) {
	const prefix = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = "
	for _, tc := range []struct {
		name, source, output string
		want                 int
	}{
		{"literal", "300", "400", 0},
		{"identical", "${N}", "${N}", 0},
		{"renamed variable", "${N}", "${M}", 1},
		{"lost variable", "${N}", "300", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pv := &provenance{e: &Engine{}}
			pv.checkFileBindings("m", "t", &File{Content: []byte(prefix + tc.source)}, prefix+tc.output)
			if len(pv.problems) != tc.want {
				t.Fatalf("problems: %+v, want %d", pv.problems, tc.want)
			}
		})
	}
}

// Once history proves that an object cannot be restored, no fallback SQL is
// produced and no server facts are needed. Other objects can still be examined.
func TestHistoryRefusalHasNoOutput(t *testing.T) {
	for _, tc := range []struct {
		name, sql, object string
	}{
		{"copy", "CREATE TABLE src (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = ${N}; CREATE TABLE t AS src", "t"},
		{"stale TTL", "CREATE TABLE t (d Date) ENGINE = MergeTree ORDER BY d TTL d + INTERVAL ${N} DAY; ALTER TABLE t RENAME COLUMN d TO e", "t"},
		{"missing binding", "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = ${N}", "t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &Engine{}
			scripts := []sqlfile.Script{{Path: "migration.sql", Raw: tc.sql}}
			pv := &provenance{e: e, scripts: scripts, origins: sqlfile.History(scripts, e.isVar)}
			content, entry, err := e.historyFile(t.Context(), pv, nil, "m", tc.object, "", "", "")
			if err != nil || content != "" || entry != "" || len(pv.problems) != 1 || pv.problems[0].Path != "migration.sql" {
				t.Fatalf("unexpected result: %q %q %v %+v", content, entry, err, pv.problems)
			}
		})
	}
}

// CREATE-only settings can be absent from SHOW CREATE. A RESET must not revive
// the original setting, even if the name is subsequently modified again.
func TestKeptCreationSettings(t *testing.T) {
	const create = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id"
	scripts := []sqlfile.Script{{Raw: create + " SETTINGS a = 1, b = 2, c = 3; " +
		"ALTER TABLE t RESET SETTING a; ALTER TABLE t MODIFY SETTING a = 4; ALTER TABLE t MODIFY SETTING c = +5"}}
	pv := &provenance{scripts: scripts, origins: sqlfile.History(scripts, nil)}
	got := pv.kept(pv.origins["t"], create+" SETTINGS b = 20;")
	if strings.Contains(got, "a =") || !strings.Contains(got, "b = 20") ||
		!strings.Contains(got, "c = +5") || strings.Count(got, "b =") != 1 {
		t.Fatalf("restored settings: %s", got)
	}
}

// Restoring a CREATE-only setting uses the original SQL, not a reconstruction
// from its binding. The original identifier quoting and numeric spelling survive.
func TestKeptCreationSettingSpelling(t *testing.T) {
	const create = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id"
	const settings = " SETTINGS `max_threads`=${N}, a=1e-3"
	scripts := []sqlfile.Script{{Raw: create + settings}}
	pv := &provenance{scripts: scripts, origins: sqlfile.History(scripts, nil)}
	if got := pv.kept(pv.origins["t"], create); got != create+" SETTINGS `max_threads`=${N}, a=1e-3" {
		t.Fatalf("restored settings spelling: %s", got)
	}
}

// The file catalog used by refresh and dump recognizes modeled and newer
// object kinds; renaming uses the same catalog to preserve the old folder.
func TestSchemaFileCatalog(t *testing.T) {
	p := orderRun(t, orderFS()).p
	m := p.Module("core")
	files := schemaObjects(m)
	if f := files["raw"]; f == nil || m.SchemaPath(f) != "tables/raw.sql" {
		t.Fatalf("raw file: %+v", f)
	}
	scripts := []sqlfile.Script{{Raw: "CREATE TABLE raw (id UInt64) ENGINE = Memory; RENAME TABLE raw TO renamed"}}
	pv := &provenance{origins: sqlfile.History(scripts, nil)}
	if pv.renamedFrom(files, "renamed") != files["raw"] || pv.renamedFrom(files, "raw") != nil {
		t.Fatal("rename must use the existing file catalog")
	}
	other := &File{Path: "m/schema/idx.sql", Content: []byte("CREATE INVERTED INDEX IF NOT EXISTS idx")}
	catalog := schemaObjects(&Module{Schema: []*File{other}})
	if catalog["idx"] != other {
		t.Fatalf("unmodeled object: %+v", catalog)
	}
}

// A complete unchanged definition is authoritative: the server formatter is
// not needed, even if the server catalog cannot be formatted. The lock still
// comes from canonical DDL; the independent proof checks the file.
func TestHistoryVerbatimNeedsNoServerTransform(t *testing.T) {
	e := &Engine{}
	const source = "CREATE TABLE t (id UInt64) ENGINE = Memory;\n"
	scripts := []sqlfile.Script{{Path: "t.sql", Schema: true, Raw: source}}
	pv := &provenance{e: e, scripts: scripts, origins: sqlfile.History(scripts, e.isVar)}
	content, entry, err := e.historyFile(t.Context(), pv, nil, "m", "t", "not server SQL", source, "")
	if err != nil || content != source || entry != source || len(pv.problems) != 0 {
		t.Fatalf("history: %q %q %v %+v", content, entry, err, pv.problems)
	}
}

func TestUnchangedBindingContract(t *testing.T) {
	const prefix = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = "
	e := &Engine{}
	scripts := []sqlfile.Script{{Path: "m/schema/t.sql", Schema: true, Raw: prefix + "${N}"}}
	for _, tc := range []struct {
		name, source, lock string
		fileOK, lockOK     bool
	}{
		{"unchanged", prefix + "${N}", prefix + "${N}", true, true},
		{"comments", "-- comment\n" + prefix + "${N}", prefix + "${N}", true, true},
		{"renamed", prefix + "${M}", prefix + "${M}", false, false},
		{"literal", prefix + "300", prefix + "300", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pv := &provenance{e: e, scripts: scripts, origins: sqlfile.History(scripts, e.isVar)}
			// BASE/HEAD identity is checked once, before either output path.
			p := &project.Project{Modules: []*project.Module{{Name: "m", Schema: []*project.File{
				{Path: scripts[0].Path, Content: []byte(tc.source)},
			}}}}
			facts := &dumpFacts{
				graph:     &ddl.Graph{Objects: map[string]*ddl.Object{"t": {Name: "t"}}},
				canonical: map[string]string{"t": prefix + "300"},
			}
			for _, output := range []string{tc.source, scripts[0].Raw} {
				pv.problems = nil
				if err := pv.checkUntouchedEdits(t.Context(), p, []string{"m"}, facts); err != nil {
					t.Fatal(err)
				}
				if len(pv.problems) == 0 {
					pv.checkFileBindings("m", "t", p.Module("m").Schema[0], output)
				}
				if got := len(pv.problems) == 0; got != tc.fileOK {
					t.Fatalf("file bindings: %v, problems %+v", got, pv.problems)
				}
			}
			if got := pv.lockBindingsMatch("t", prefix+"300", tc.lock); got != tc.lockOK {
				t.Fatalf("lock bindings: %v", got)
			}
		})
	}
}

// Known names are qualified, but no difference may disappear just because the
// object is not among the generated files.
func TestProofRetainsUnexpectedDifferences(t *testing.T) {
	rep := &ProofError{}
	rep.add(&DiffReport{
		Different:  []DDLDiff{{Object: "dependency"}, {Object: "known"}},
		OnlySource: []string{"missing"},
		OnlyTarget: []string{"extra"},
		Fires:      []FiresDiff{{View: "unknown_view"}},
	}, map[string]string{"known": "m/known"})
	if rep.empty() || len(rep.Diffs) != 2 || rep.Diffs[0].Object != "dependency" ||
		rep.Diffs[1].Object != "m/known" || !reflect.DeepEqual(rep.Missing, []string{"missing"}) ||
		!reflect.DeepEqual(rep.Extra, []string{"extra"}) || len(rep.Fires) != 1 || rep.Fires[0].View != "unknown_view" {
		t.Fatalf("proof discarded a difference: %+v", rep)
	}
}

// A generated definition must preserve the last writer's variable identity.
// Concrete values (here N and M can both be 300) are not part of this check.
func TestGeneratedBindingContract(t *testing.T) {
	const prefix = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = "
	e := &Engine{}
	scripts := []sqlfile.Script{{Raw: prefix + "${N}; ALTER TABLE t MODIFY SETTING parts_to_throw_insert = ${M}"}}
	for _, tc := range []struct {
		name, file, lock string
		want             int
	}{
		{"correct", "${M}", "${M}", 0},
		{"earlier overwritten variable", "${N}, parts_to_throw_insert = ${M}", "${M}", 0},
		{"later literal clears binding", "${M}, parts_to_throw_insert = 300", "${M}", 1},
		{"wrong file variable", "${N}", "${M}", 1},
		{"wrong lock variable", "${M}", "${N}", 1},
		{"literal file and lock", "300", "300", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pv := &provenance{e: e, scripts: scripts, origins: sqlfile.History(scripts, e.isVar)}
			pv.checkOutputBindings("m", "t", prefix+tc.file, prefix+tc.lock, prefix+"300")
			if len(pv.problems) != tc.want {
				t.Fatalf("problems: %+v, want %d", pv.problems, tc.want)
			}
		})
	}
}

// A CREATE-only setting may be absent from the lock but never from the file.
func TestCreationOnlyBindingContract(t *testing.T) {
	const prefix = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id"
	const setting = " SETTINGS max_threads = "
	e := &Engine{}
	scripts := []sqlfile.Script{{Raw: prefix + setting + "${N}"}}
	pv := &provenance{e: e, scripts: scripts, origins: sqlfile.History(scripts, e.isVar)}
	o := pv.origins["t"]
	if got := pv.bindHistoryLock("m", "t", prefix, o); got != prefix {
		t.Fatalf("CREATE-only setting should be absent from the lock: %q, %+v", got, pv.problems)
	}
	if got := pv.kept(o, prefix); got != prefix+setting+"${N}" {
		t.Fatalf("CREATE-only setting lost from file: %q", got)
	}
	pv.checkOutputBindings("m", "t", prefix+setting+"${N}", prefix, prefix)
	if len(pv.problems) != 0 {
		t.Fatalf("unexpected problems: %+v", pv.problems)
	}
	pv.checkOutputBindings("m", "t", prefix, prefix, prefix)
	if len(pv.problems) != 1 {
		t.Fatalf("missing file binding was accepted: %+v", pv.problems)
	}
	// A setting actually shown by the server must remain in the lock.
	if got := pv.bindHistoryLock("m", "t", prefix+setting+"1", o); got != prefix+setting+"${N}" {
		t.Fatalf("visible binding lost: %q", got)
	}
	scripts[0].Raw = prefix + " SETTINGS parts_to_throw_insert = ${N}"
	o = sqlfile.History(scripts, e.isVar)["t"]
	if got := pv.bindHistoryLock("m", "t", prefix, o); got != "" {
		t.Fatalf("missing storage setting was accepted: %q", got)
	}
}

func TestUntouchedDependencySourceContract(t *testing.T) {
	const view = "CREATE VIEW v AS SELECT id FROM pv(n = 10)"
	const table = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = "
	for _, tc := range []struct {
		name, object, base, head, canonical, want string
	}{
		{
			"hidden argument", "v", view, strings.ReplaceAll(view, "10", "20"),
			"CREATE VIEW v AS SELECT id FROM pv(n = '[HIDDEN]')", "values hidden by canonical DDL",
		},
		{"comment", "v", view, "-- comment\n" + view, "CREATE VIEW v AS SELECT id FROM pv(n = '[HIDDEN]')", ""},
		{
			"equal-valued binding", "t", table + "${N}", table + "${M}",
			table + "300", "placeholder bindings without a migration",
		},
		{"visible ddl", "v", view, strings.ReplaceAll(view, "10", "20"), view, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &Engine{}
			path := "core/schema/" + tc.object + ".sql"
			scripts := []sqlfile.Script{{Path: path, Schema: true, Raw: tc.base}}
			pv := &provenance{e: e, scripts: scripts, origins: sqlfile.History(scripts, e.isVar)}
			p := &project.Project{Modules: []*project.Module{
				{Name: "core", Schema: []*project.File{{Path: path, Content: []byte(tc.head)}}},
				{Name: "reports", DependsOn: []string{"core"}},
			}}
			facts := &dumpFacts{
				graph:     &ddl.Graph{Objects: map[string]*ddl.Object{tc.object: {Name: tc.object}}},
				canonical: map[string]string{tc.object: tc.canonical},
			}
			if err := pv.checkUntouchedEdits(t.Context(), p, []string{"core", "reports"}, facts); err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if len(pv.problems) != 0 {
					t.Fatalf("unexpected problems: %+v", pv.problems)
				}
			} else if len(pv.problems) != 1 || !strings.Contains(pv.problems[0].Reason, tc.want) {
				t.Fatalf("want %s, got %+v", tc.want, pv.problems)
			}
		})
	}
}

// A migrations-only BASE executes its old migrations before HEAD. A forbidden
// placeholder in that history must not be silently frozen into server DDL.
func TestModeledChecksReplayedBaseMigrations(t *testing.T) {
	const prefix = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id"
	for _, tc := range []struct {
		name, sql         string
		schema, wantError bool
	}{
		{"replayed default", "CREATE TABLE t (id UInt64 DEFAULT ${N}) ENGINE = MergeTree ORDER BY id", false, true},
		{"recorded default", "CREATE TABLE t (id UInt64 DEFAULT ${N}) ENGINE = MergeTree ORDER BY id", true, false},
		{"replayed setting", prefix + " SETTINGS parts_to_throw_insert = ${N}", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mig := &project.Migration{File: project.File{Path: "m/migrations/1_init.sql", Content: []byte(tc.sql)}, Version: 1}
			bm := &project.Module{Name: "m", Migrations: []*project.Migration{mig}}
			if tc.schema {
				bm.Schema = []*project.File{{Path: "m/schema/t.sql", Content: []byte(prefix)}}
			}
			base := &project.Project{Modules: []*project.Module{bm}}
			head := &project.Project{Modules: []*project.Module{{Name: "m", Migrations: []*project.Migration{mig}}}}
			err := (&Engine{}).checkModeled(head, base, []string{"m"}, []string{"m"})
			if (err != nil) != tc.wantError {
				t.Fatalf("got %v, want error %v", err, tc.wantError)
			}
			if tc.wantError && !strings.Contains(err.Error(), "m/migrations/1_init.sql:1:") {
				t.Fatalf("missing migration location: %v", err)
			}
		})
	}
}

func TestModeledChecksHeadSchema(t *testing.T) {
	const prefix = "CREATE TABLE t (id UInt64 DEFAULT "
	const suffix = ") ENGINE = MergeTree ORDER BY id"
	p := func(value string) *Project {
		return &project.Project{Modules: []*project.Module{{Name: "m", Schema: []*project.File{
			{Path: "m/schema/t.sql", Content: []byte(prefix + value + suffix)},
		}}}}
	}
	err := (&Engine{}).checkModeled(p("${N}"), p("300"), []string{"m"}, []string{"m"})
	if err == nil || !strings.Contains(err.Error(), "m/schema/t.sql:1: ${N}") {
		t.Fatalf("expected HEAD placeholder refusal: %v", err)
	}
}

// A missing origin alone is not evidence of lost parameterization. Known
// inherited settings and TTL can be reconstructed; unresolved bindings cannot.
func TestIncompleteImportPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      bool
	}{
		{"attach", "ATTACH TABLE t", true},
		{"external copy", "CREATE TABLE t AS external.src", true},
		{"unknown local source", "CREATE TABLE t AS src", true},
		{"inherited setting", "CREATE TABLE src (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = ${N}; " +
			"CREATE TABLE t AS src", true},
		{"inherited ttl", "CREATE TABLE src (d Date) ENGINE = MergeTree ORDER BY d TTL d + INTERVAL ${N} DAY; " +
			"CREATE TABLE t AS src", true},
		{"inherited engine argument", "CREATE TABLE src (id UInt64) ENGINE = Distributed('${C}', db, local); " +
			"CREATE TABLE t AS src", false},
		{"replace with inherited setting", "CREATE TABLE src (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = ${N}; " +
			"REPLACE TABLE t AS src", false},
		{"new binding", "ATTACH TABLE t; ALTER TABLE t MODIFY SETTING a = ${N}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &Engine{}
			scripts := []sqlfile.Script{{Raw: tc.sql}}
			pv := &provenance{e: e, scripts: scripts, origins: sqlfile.History(scripts, e.isVar)}
			if got := pv.checkIncomplete("m", "t", pv.origins["t"]); got != tc.want {
				t.Fatalf("accepted %v, want %v: %+v", got, tc.want, pv.problems)
			}
		})
	}
}
