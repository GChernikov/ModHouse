package engine

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// orderFS is a project of two modules with schema.lock: core reads a Kafka topic into
// raw (an initiator MV), refreshes raw into proj (an initiator RMV) and has views named
// against their order; reports aggregates proj by a trigger and has a view over an RMV
// without TO.
func orderFS() fstest.MapFS {
	table := func(name, engine string) string {
		return "CREATE TABLE " + name + " (a UInt8) ENGINE = " + engine
	}
	type obj struct{ file, kind, ddl, after string }
	modules := map[string][]obj{
		"core": {
			{"tables/raw.sql", "table", table("raw", "MergeTree ORDER BY a"), ""},
			{"tables/proj.sql", "table", table("proj", "MergeTree ORDER BY a"), ""},
			{"kafka/queue.sql", "table", table("queue", "Kafka"), ""},
			{
				"kafka/mv_queue.sql", "mv", "CREATE MATERIALIZED VIEW mv_queue TO raw AS SELECT a FROM queue",
				"queue:fires_on raw:to",
			},
			{
				"rmv.sql", "rmv", "CREATE MATERIALIZED VIEW rmv REFRESH EVERY 1 HOUR TO proj AS SELECT a FROM raw",
				"proj:to raw:ref",
			},
			{"a_view.sql", "view", "CREATE VIEW a_view AS SELECT a FROM z_view", "z_view:ref"},
			{"z_view.sql", "view", "CREATE VIEW z_view AS SELECT a FROM raw", "raw:ref"},
		},
		"reports": {
			{"agg.sql", "table", table("agg", "SummingMergeTree ORDER BY a"), ""},
			{"mv_agg.sql", "mv", "CREATE MATERIALIZED VIEW mv_agg TO agg AS SELECT a FROM proj", "proj:fires_on agg:to"},
			{
				"inner.sql", "rmv", "CREATE MATERIALIZED VIEW inner REFRESH EVERY 1 HOUR ENGINE = Memory AS SELECT a FROM agg",
				"agg:ref",
			},
			{"b_over_inner.sql", "view", "CREATE VIEW b_over_inner AS SELECT a FROM inner", "inner:ref"},
		},
	}
	fsys := fstest.MapFS{"reports/module.yaml": file("depends_on: [core]\n")}
	for m, objs := range modules {
		lock := &project.Lock{Version: project.LockVersion, Objects: map[string]project.LockObject{}}
		for _, o := range objs {
			fsys[m+"/schema/"+o.file] = file(o.ddl)
			lo := project.LockObject{Kind: o.kind, File: o.file, DDL: o.ddl}
			for kv := range strings.FieldsSeq(o.after) {
				to, kind, _ := strings.Cut(kv, ":")
				if lo.After == nil {
					lo.After = map[string]string{}
				}
				lo.After[to] = kind
			}
			name := strings.TrimSuffix(o.file[strings.LastIndex(o.file, "/")+1:], ".sql")
			lock.Objects[name] = lo
		}
		fsys[m+"/schema.lock"] = &fstest.MapFile{Data: lock.Marshal()}
	}

	return fsys
}

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func orderRun(t *testing.T, fsys fstest.MapFS, ro ...RunOption) *run {
	t.Helper()
	e, err := New(nil, fsys)
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}

	return &run{e: e, p: p, ro: newRunOptions(ro)}
}

func names(objs []*object) []string {
	out := make([]string, len(objs))
	for i, o := range objs {
		out[i] = o.name
		if o.skipped != "" {
			out[i] += " (skipped)"
		}
	}

	return out
}

// Order C: per module passive objects then triggers in reference order, ties by name;
// one tail of the initiators and of what references them, by module.
func TestBootstrapOrder(t *testing.T) {
	r := orderRun(t, orderFS())
	body, tail, err := r.bootstrapOrder([]string{"core", "reports"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"core":    {"proj", "queue", "raw", "z_view", "a_view"},
		"reports": {"agg", "mv_agg"},
	}
	for m, w := range want {
		if got := names(body[m]); !reflect.DeepEqual(got, w) {
			t.Errorf("%s: %v, want %v", m, got, w)
		}
	}
	if got, w := names(tail), []string{"mv_queue", "rmv", "inner", "b_over_inner"}; !reflect.DeepEqual(got, w) {
		t.Errorf("tail %v, want %v", got, w)
	}
	classes := map[string]string{}
	for n, o := range r.objects().byName {
		classes[n] = string(o.class.Class)
	}
	for n, c := range map[string]string{
		"queue": "passive", "mv_queue": "initiator", "rmv": "initiator", "mv_agg": "trigger", "inner": "initiator",
		"b_over_inner": "passive",
	} {
		if classes[n] != c {
			t.Errorf("%s: class %s, want %s", n, classes[n], c)
		}
	}
}

// Skipping a tag skips its objects and everything that references them; groups tag the
// objects of a folder.
func TestSkipTags(t *testing.T) {
	r := orderRun(t, orderFS(), SkipTags("external"))
	body, tail, err := r.bootstrapOrder([]string{"core", "reports"})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(body["core"]); !slices.Contains(got, "queue (skipped)") {
		t.Errorf("core: %v", got)
	}
	if got := names(tail); !slices.Contains(got, "mv_queue (skipped)") || slices.Contains(got, "rmv (skipped)") {
		t.Errorf("tail: %v", got)
	}

	// Every folder of a schema file is a tag of its object.
	r = orderRun(t, orderFS(), SkipTags("tables"))
	var skipped []string
	for _, o := range r.objects().byName {
		if o.skipped != "" {
			skipped = append(skipped, o.name)
		}
	}
	slices.Sort(skipped)
	want := []string{"a_view", "mv_agg", "mv_queue", "proj", "raw", "rmv", "z_view"}
	if !reflect.DeepEqual(skipped, want) {
		t.Errorf("skipped %v, want %v", skipped, want)
	}
}

// Without schema.lock (a scratch install) the order comes from the references of the
// schema files.
func TestSourceOrder(t *testing.T) {
	fsys := orderFS()
	delete(fsys, "core/schema.lock")
	delete(fsys, "reports/schema.lock")
	r := orderRun(t, fsys, sourceOrder())
	body, tail, err := r.bootstrapOrder([]string{"core", "reports"})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(body["core"]); !reflect.DeepEqual(got, []string{"proj", "queue", "raw", "z_view", "a_view"}) {
		t.Errorf("core: %v", got)
	}
	if got := names(tail); !reflect.DeepEqual(got, []string{"mv_queue", "rmv", "inner", "b_over_inner"}) {
		t.Errorf("tail: %v", got)
	}
}

func TestReferenceCycle(t *testing.T) {
	fsys := fstest.MapFS{
		"m/schema/a.sql": file("CREATE VIEW a AS SELECT 1 FROM b"),
		"m/schema/b.sql": file("CREATE VIEW b AS SELECT 1 FROM a"),
	}
	_, _, err := orderRun(t, fsys, sourceOrder()).bootstrapOrder([]string{"m"})
	if err == nil || !strings.Contains(err.Error(), "m/a, m/b") {
		t.Fatalf("got %v", err)
	}
}

// The level of an object in its group (a module's part, the tail) is 1 + the highest
// level of the objects of the group it references; byLevel splits a group by level.
func TestLevels(t *testing.T) {
	r := orderRun(t, orderFS())
	body, tail, err := r.bootstrapOrder([]string{"core", "reports"})
	if err != nil {
		t.Fatal(err)
	}
	levels := func(objs []*object) [][]string {
		files, err := r.filePlans(objs)
		if err != nil {
			t.Fatal(err)
		}
		split := byLevel(files)
		out := make([][]string, 0, len(split))
		for _, level := range split {
			var names []string
			for _, f := range level {
				names = append(names, f.Object)
			}
			out = append(out, names)
		}

		return out
	}
	for name, tc := range map[string]struct {
		objs []*object
		want [][]string
	}{
		"core":    {body["core"], [][]string{{"proj", "queue", "raw"}, {"z_view"}, {"a_view"}}},
		"reports": {body["reports"], [][]string{{"agg"}, {"mv_agg"}}},
		// The tail references objects of the modules' parts, done before it.
		"tail": {tail, [][]string{{"mv_queue", "rmv", "inner"}, {"b_over_inner"}}},
	} {
		if got := levels(tc.objs); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// A newly ready higher-priority node must precede an already ready lower-priority
// node; external dependencies and duplicate edges do not affect readiness.
func TestTopoReadyPriority(t *testing.T) {
	nodes := []*object{
		{name: "z"},
		{name: "a", after: []string{"b", "b", "outside"}},
		{name: "b"},
		{name: "c", after: []string{"a"}},
	}
	got, err := topo(nodes, func(a, b *object) int { return cmp.Compare(a.name, b.name) })
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"b", "a", "c", "z"}; !slices.Equal(names(got), want) {
		t.Fatalf("order %v, want %v", names(got), want)
	}
}

// A cycle reports all blocked objects, including descendants, but no ready object.
func TestTopoBlocked(t *testing.T) {
	nodes := []*object{
		{module: "m", name: "a", after: []string{"b"}},
		{module: "m", name: "b", after: []string{"a"}},
		{module: "m", name: "c", after: []string{"a"}},
		{module: "m", name: "z"},
	}
	_, err := topo(nodes, func(a, b *object) int { return cmp.Compare(a.name, b.name) })
	if err == nil || !strings.HasSuffix(err.Error(), "m/a, m/b, m/c") {
		t.Fatalf("got %v", err)
	}
}

func BenchmarkTopo(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			nodes := make([]*object, n)
			for i := range nodes {
				o := &object{name: fmt.Sprintf("t%06d", n-i)}
				if i > 0 {
					o.after = []string{nodes[i-1].name}
				}
				nodes[i] = o
			}
			b.ResetTimer()
			for range b.N {
				if _, err := topo(nodes, func(a, b *object) int { return cmp.Compare(a.name, b.name) }); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Closure traverses reverse edges, handles cycles and multiple seeds, and does
// not cross the boundary of the selected modules.
func TestDependentClosure(t *testing.T) {
	nodes := map[string]*object{
		"a": {name: "a", after: []string{"c"}},
		"b": {name: "b", after: []string{"a"}},
		"c": {name: "c", after: []string{"b", "x"}},
		"d": {name: "d", after: []string{"c"}},
		"x": {name: "x", after: []string{"outside"}},
		"z": {name: "z", after: []string{"x"}},
	}
	want := map[string]int{"a": 1, "x": 1, "b": 2, "c": 2, "d": 3, "z": 2}
	if got := dependentClosure(nodes, nil, []string{"a", "x", "a", "outside"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("closure %+v, want %+v", got, want)
	}
	selected := map[string]bool{"a": true, "b": true, "c": true, "d": true, "z": true}
	want = map[string]int{"a": 1, "b": 2, "c": 3, "d": 4}
	if got := dependentClosure(nodes, selected, []string{"a", "x"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("selected closure %+v, want %+v", got, want)
	}
}

func TestSkipReasonShortestPath(t *testing.T) {
	nodes := map[string]*object{
		"a": {name: "a", tags: []string{"external"}},
		"b": {name: "b", tags: []string{"external"}},
		"c": {name: "c", after: []string{"a", "b"}},
		"d": {name: "d", after: []string{"c", "b"}},
	}
	r := &run{ro: newRunOptions([]RunOption{SkipTags("external")})}
	r.skip(&objectSet{byName: nodes})
	for n, want := range map[string]string{
		"a": "tag external", "b": "tag external",
		"c": "references skipped a", "d": "references skipped b",
	} {
		if got := nodes[n].skipped; got != want {
			t.Errorf("%s: %q, want %q", n, got, want)
		}
	}
}

// Dump selection uses declarations and migration ownership, not the install
// plan. In particular, a declared object wins over recorded migration ownership.
func TestDumpSelectionWithoutInstallGraph(t *testing.T) {
	r := orderRun(t, orderFS())
	tables := []ddl.Table{{Name: "raw"}, {Name: "agg"}, {Name: "new_core"}, {Name: "new_reports"}, {Name: "unowned"}}
	recorded := map[string]string{"raw": "reports", "new_core": "core", "new_reports": "reports"}
	owners := r.e.dumpOwners(r.p, recorded)
	if owners["raw"] != "core" || owners["agg"] != "reports" || recorded["raw"] != "reports" {
		t.Fatalf("resolved owners %+v, recorded %+v", owners, recorded)
	}
	got, err := dumpObjects(r.p.Module("core"), tables, owners, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"raw": true, "new_core": true, "unowned": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("selection %+v, want %+v", got, want)
	}
	got, err = dumpObjects(r.p.Module("core"), tables, owners, []string{"new_*"})
	if err != nil {
		t.Fatal(err)
	}
	want = map[string]bool{"raw": false, "new_core": true, "unowned": false}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pattern selection %+v, want %+v", got, want)
	}
}

// A partial refresh must use the full executed plan, including the tail of
// dependency modules, rather than re-planning only the refreshed locks.
func TestProofDropsFromExecutedPlan(t *testing.T) {
	plan := &Plan{
		Modules: []*ModulePlan{
			{Name: "core", Schema: []*FilePlan{{Module: "core", Object: "raw"}}},
			{Name: "reports", Schema: []*FilePlan{{Module: "reports", Object: "agg"}}},
		},
		Tail: &TailPlan{Objects: []*FilePlan{
			{Module: "core", Object: "initiator"},
			{Module: "reports", Object: "a_view"},
		}},
	}
	lock := &SchemaLock{Objects: map[string]project.LockObject{
		"agg":    {Kind: "table"},
		"a_view": {Kind: "view", After: map[string]string{"initiator": "ref", "agg": "ref"}},
	}}
	dumps := []*Dump{{Module: "reports", Lock: lock}}
	got, err := proofDrops(plan, dumps)
	want := []ddl.Dropped{{Name: "a_view", Kind: "view"}, {Name: "agg", Kind: "table"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("drops %v, want %v: %v", got, want, err)
	}
	// The dependency is not refreshed, but an incorrect order still fails.
	slices.Reverse(plan.Tail.Objects)
	if _, err := proofDrops(plan, dumps); err == nil {
		t.Fatal("backward dependency into an unrefreshed module")
	}
	plan.Tail.Objects = plan.Tail.Objects[1:]
	if _, err := proofDrops(plan, dumps); err == nil {
		t.Fatal("refreshed object missing from the executed plan")
	}
}

// Preflight and history see the same executed plan: skipped files and recorded
// migrations are absent; source text is retained only for history.
func TestPlanHistory(t *testing.T) {
	p := &Plan{Modules: []*ModulePlan{
		{Name: "a", Action: ActionBootstrap, hasSchema: true, Schema: []*FilePlan{
			{Module: "a", Path: "a.sql", Source: "raw a", SQL: "expanded a"},
			{Module: "a", Path: "skip.sql", Skipped: true},
		}, Migrations: []*MigrationPlan{
			{Path: "record.sql", Step: StepRecord},
			{Path: "late.sql", Step: StepExecute, Source: "raw late", SQL: "expanded late"},
		}},
		{Name: "b", Migrations: []*MigrationPlan{{Path: "b.sql", Step: StepExecute, Source: "raw b", SQL: "expanded b"}}},
	}, Tail: &TailPlan{Objects: []*FilePlan{{Module: "a", Path: "tail.sql", Source: "raw tail", SQL: "expanded tail"}}}}
	history := []sqlfile.Script{{Path: "base.sql"}}
	p.appendHistory(&history)
	want := []sqlfile.Script{
		{Path: "base.sql"},
		{Module: "a", Path: "a.sql", Raw: "raw a", Schema: true},
		{Module: "b", Path: "b.sql", Raw: "raw b"},
		{Module: "a", Path: "tail.sql", Raw: "raw tail", Schema: true},
		{Module: "a", Path: "late.sql", Raw: "raw late"},
	}
	if !reflect.DeepEqual(history, want) {
		t.Fatalf("history %+v, want %+v", history, want)
	}
	wantSQL := []script{
		{"expanded a", sqlfile.Up},
		{"expanded b", sqlfile.Up},
		{"expanded tail", sqlfile.Up},
		{"expanded late", sqlfile.Up},
	}
	if got := p.scripts(); !reflect.DeepEqual(got, wantSQL) {
		t.Fatalf("preflight %+v", got)
	}
}

func TestDeferredDependencyOrder(t *testing.T) {
	r := orderRun(t, orderFS())
	r.p.Module("core").Migrations = []*Migration{{
		File: File{Path: "core/migrations/2_late.sql"}, Version: 2, Valid: true,
	}}
	r.p.Module("core").Lock.Migration = 1
	core := &ModulePlan{
		Name:       "core",
		Action:     ActionBootstrap,
		hasSchema:  true,
		Migrations: []*MigrationPlan{{Step: StepExecute}},
	}
	reports := &ModulePlan{
		Name:       "reports",
		Action:     ActionMigrate,
		Migrations: []*MigrationPlan{{Step: StepExecute}},
	}
	plan := &Plan{Modules: []*ModulePlan{core, reports}}
	if err := r.checkDeferredOrder(plan); err == nil || !strings.Contains(err.Error(), "before dependency core") {
		t.Fatalf("unsafe dependency order: %v", err)
	}
	reports.Action, reports.hasSchema = ActionBootstrap, true
	if err := r.checkDeferredOrder(plan); err != nil {
		t.Fatalf("both execute after tail: %v", err)
	}
	reports.Action, reports.hasSchema = ActionMigrate, false
	reports.Migrations = nil
	if err := r.checkDeferredOrder(plan); err != nil {
		t.Fatalf("no dependent migrations: %v", err)
	}
}

func TestBootstrapStepMatchesRefresh(t *testing.T) {
	migs := []*Migration{{Version: 1}, {Version: 2}, {Version: 3}}
	for _, tc := range []struct {
		name   string
		schema []*File
		lock   *project.Lock
		want   []int64
	}{
		{"migration only", nil, nil, []int64{1, 2, 3}},
		{"schema without lock", []*File{{}}, nil, nil},
		{"current lock", []*File{{}}, &project.Lock{Migration: 3}, nil},
		{"stale lock", []*File{{}}, &project.Lock{Migration: 2}, []int64{3}},
		{"zero lock", []*File{{}}, &project.Lock{}, []int64{1, 2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Module{Schema: tc.schema, Lock: tc.lock, Migrations: migs}
			var executed, refreshed []int64
			for _, mig := range migs {
				if bootstrapStep(m, mig) == StepExecute {
					executed = append(executed, mig.Version)
				}
			}
			for _, mig := range newMigrations(m, nil) {
				refreshed = append(refreshed, mig.Version)
			}
			if !slices.Equal(executed, tc.want) || !slices.Equal(refreshed, tc.want) {
				t.Fatalf("bootstrap %v, refresh %v, want %v", executed, refreshed, tc.want)
			}
		})
	}
}
