//go:build integration && corpus

package engine_test

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/server"
)

// TestIndependentCorpusAdmission measures the actual production independent
// algorithm, not the old migration-free Dump + Install experiment. No native
// migrations or authored schema are passed to the engine on the first attempt.
// Refusal is a diagnostic outcome, not a successful round trip. A refusal must
// return no candidate. Successful cases must reproduce their artifacts on repeat.
// Previously admitted projects are mandatory regressions, not optional diagnostics.
func TestIndependentCorpusAdmission(t *testing.T) {
	assertCorpusIsolation(t)
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone corpus only")
	}
	// These are the five standalone projects restored in the earlier research.
	// The bool records proven independent admission, not old Dump + Install success.
	required := map[string]bool{"umami": true, "trench": true, "highlight": true, "plausible": false, "uptrace": false}
	for _, s := range corpus {
		mustAdmit, selected := required[s.name]
		if !selected {
			continue
		}
		t.Run(s.name, func(t *testing.T) {
			ctx := t.Context()
			a := chtest.Database(t, env)
			var version string
			if err := a.QueryRowContext(ctx, "SELECT version()").Scan(&version); err != nil {
				t.Fatal(err)
			}
			if (s.since != "" && server.Older(version, s.since)) ||
				(s.refusedFrom != "" && !server.Older(version, s.refusedFrom)) {
				t.Skipf("unsupported upstream schema on %s", version)
			}
			migrations := s.migrations(t, corpusVars{db: dbName(t, a), password: "modhouse"})
			isolatedStreams := s.name == "trench"
			if isolatedStreams {
				// No external broker is necessary for admission/DDL proof.
				// Override only the fixture's endpoint, not its table structure.
				for _, f := range migrations {
					f.Data = []byte(strings.ReplaceAll(string(f.Data), "kafka:9092", "127.0.0.1:1"))
				}
			}
			execMigrations(t, a, migrations)
			tables, err := ddl.Tables(ctx, a)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("CORPUS_INPUT project=%s commit=%s version=%s objects=%d", s.name, s.commit, version, len(tables))
			// Record every engine-level blocker, even though the production
			// algorithm intentionally returns on the first failed preflight.
			var unsupported int
			for _, table := range tables {
				admitted := engine.IndependentEngineForCorpus(table.Engine)
				t.Logf("CORPUS_OBJECT name=%s engine=%s engine_admitted=%t", table.Name, table.Engine, admitted)
				if !admitted {
					unsupported++
				}
			}
			t.Logf("CORPUS_ENGINE_INVENTORY project=%s admitted=%d refused=%d", s.name, len(tables)-unsupported, unsupported)
			// Compare the same source and scope with the existing concrete
			// schema path. Only the independent path attempts portability.
			concreteCorpusRoundtrip(t, env, a, s.name, "", len(tables))
			if s.module != "" {
				// Explicit existing corpus policy is a separate experiment.
				// Do not count it as automatic dependency discovery.
				concreteCorpusRoundtrip(t, env, a, s.name, s.module, len(tables))
			}
			fsys := fstest.MapFS{"c/module.yaml": file("")}
			attempts := 0
			newEngine := func(project fstest.MapFS) *engine.Engine {
				t.Helper()
				e, err := engine.New(a, project,
					engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}),
					engine.WithRuleLevel("idempotent_ddl", engine.LevelDisabled),
					engine.WithScratch(func(context.Context) (*sql.DB, func() error, error) {
						attempts++
						return chtest.Database(t, env), func() error { return nil }, nil
					}))
				if err != nil {
					t.Fatal(err)
				}
				return e
			}
			e := newEngine(fsys)
			structuralFS := fsys
			var supplied engine.Vars
			if s.name == "plausible" {
				// The caller, not the catalog, knows this fixture password.
				// First prove refusal without it, before scratch creation.
				d, v, err := e.StructuralSchemasForCorpus(ctx, nil, isolatedStreams)
				if d != nil || v != nil || err == nil || !strings.Contains(err.Error(), "declare source.password") || attempts != 0 {
					t.Fatalf("expected missing credential refusal before scratch: %v", err)
				}
				raw, err := e.Dump(ctx, "c")
				if err != nil {
					t.Fatal(err)
				}
				// Supply only the dictionary definition carrying the
				// authored binding. Do not seed the rest of the model.
				structuralFS = fstest.MapFS{"c/module.yaml": file("")}
				found := false
				for _, f := range raw.Files {
					if f.Object != "location_data_dict" {
						continue
					}
					bound, bindErr := ddl.Bind(string(f.Content), map[string]string{"source.password": "'${CORPUS_DICT_PASSWORD}'"}, false)
					if bindErr != nil {
						t.Fatal(bindErr)
					}
					structuralFS["c/schema/"+f.Path] = file(bound)
					found = true
				}
				if !found {
					t.Fatal("expected masked dictionary in Plausible fixture")
				}
				supplied = engine.Vars{"CORPUS_DICT_PASSWORD": "modhouse"}
			}
			structural, structuralVars, err := newEngine(structuralFS).StructuralSchemasForCorpus(ctx, supplied, isolatedStreams)
			if err != nil {
				if structural != nil || structuralVars != nil {
					t.Fatal("structural refusal returned partial artifacts")
				}
				t.Logf("STRUCTURAL_REFUSED project=%s scratch_attempts=%d reason=%v", s.name, attempts, err)
				t.Error("structural experiment could not restore corpus with required facts supplied")
			} else {
				if len(structural) != 1 || len(structural[0].Files) != len(tables) {
					t.Fatal("structural refresh omitted objects")
				}
				d := structural[0]
				repeat, _, err := newEngine(withDump(structuralFS, d)).StructuralSchemasForCorpus(ctx, structuralVars, isolatedStreams)
				if err != nil {
					t.Fatalf("structural repeat: %v", err)
				}
				if len(repeat) != 1 || len(repeat[0].Files) != len(d.Files) ||
					!bytes.Equal(d.Lock.Marshal(), repeat[0].Lock.Marshal()) {
					t.Fatal("structural lock changed on repeat")
				}
				for i, f := range d.Files {
					if f.Path != repeat[0].Files[i].Path || !bytes.Equal(f.Content, repeat[0].Files[i].Content) {
						t.Fatalf("structural file changed: %s", f.Path)
					}
				}
				if supplied != nil {
					if d.Portable == nil {
						t.Fatal("missing required credential declaration")
					}
					found := false
					for _, v := range d.Portable.Variables {
						if v.Name == "CORPUS_DICT_PASSWORD" && v.Object == "location_data_dict" && v.Place == "source.password" && v.Required {
							found = true
						}
					}
					if !found {
						t.Fatal("missing masked credential binding metadata")
					}
					t.Log("STRUCTURAL_CREDENTIAL supplied=true hidden_equivalence=unverified")
				}
				t.Logf("STRUCTURAL_MATCH project=%s objects=%d scratch_attempts=%d stable=true", s.name, len(d.Files), attempts)
			}
			attempts = 0
			dumps, vars, err := e.IndependentSchemasForCorpus(ctx, nil, isolatedStreams)
			if err != nil {
				if dumps != nil || vars != nil {
					t.Fatal("refused corpus returned partial artifacts")
				}
				if unsupported != 0 && attempts != 0 {
					t.Fatal("unsupported source engine reached scratch creation")
				}
				t.Logf("CORPUS_REFUSED project=%s objects=%d unsupported_engines=%d scratch_attempts=%d reason=%v", s.name, len(tables), unsupported, attempts, err)
				if mustAdmit {
					t.Fatal("previously admitted corpus regressed")
				}
				return
			}
			if unsupported != 0 {
				t.Fatal("successful refresh bypassed engine admission")
			}
			if len(dumps) != 1 || len(dumps[0].Files) != len(tables) {
				t.Fatal("successful corpus refresh omitted objects")
			}
			d := dumps[0]
			repeated, _, err := newEngine(withDump(fsys, d)).IndependentSchemasForCorpus(ctx, vars, isolatedStreams)
			if err != nil {
				t.Fatalf("repeat of admitted corpus failed: %v", err)
			}
			if len(repeated) != 1 || len(repeated[0].Files) != len(d.Files) ||
				!bytes.Equal(d.Lock.Marshal(), repeated[0].Lock.Marshal()) {
				t.Fatal("admitted corpus lock changed on repeat")
			}
			for i, f := range d.Files {
				if f.Path != repeated[0].Files[i].Path || !bytes.Equal(f.Content, repeated[0].Files[i].Content) {
					t.Fatalf("admitted corpus changed %s on repeat", f.Path)
				}
			}
			t.Logf("CORPUS_ADMITTED project=%s objects=%d scratch_attempts=%d stable=true", s.name, len(tables), attempts)
		})
	}
}

// concreteCorpusRoundtrip is deliberately test-only: it compares the existing
// concrete dump/install path with independent admission, not a new production
// algorithm. Run only on the pinned disposable corpus fixtures. The test's
// known fixture credentials are supplied separately and never called verified
// secrets. No generic safety claim about unknown engines or remote scratch.
func concreteCorpusRoundtrip(t *testing.T, env chtest.Env, a *sql.DB, name, policy string, count int) {
	t.Helper()
	ctx := t.Context()
	fsys := fstest.MapFS{"c/module.yaml": file(policy)}
	opts := []engine.Option{engine.WithRuleLevel("idempotent_ddl", engine.LevelDisabled)}
	refuse := func(stage string, err error) {
		t.Logf("CONCRETE_REFUSED project=%s explicit_policy=%t stage=%s reason=%v", name, policy != "", stage, err)
	}
	source := testEngine(t, env, a, fsys, opts...)
	d, err := source.Dump(ctx, "c")
	if err != nil {
		refuse("dump", err)
		return
	}
	if len(d.Files) != count || len(d.Lock.Objects) != count {
		t.Fatalf("concrete dump omitted objects: %d files, %d lock entries, want %d", len(d.Files), len(d.Lock.Objects), count)
	}
	repeated, err := source.Dump(ctx, "c")
	if err != nil {
		t.Fatal(err)
	}
	if len(repeated.Files) != len(d.Files) || !bytes.Equal(d.Lock.Marshal(), repeated.Lock.Marshal()) {
		t.Fatal("concrete dump unstable")
	}
	masked := 0
	for i, f := range d.Files {
		if f.Path != repeated.Files[i].Path || !bytes.Equal(f.Content, repeated.Files[i].Content) {
			t.Fatalf("concrete dump changed %s", f.Path)
		}
		if strings.Contains(string(f.Content), "[HIDDEN]") {
			masked++
		}
	}
	// Existing fixture-only helper used by native corpus tests. Supplying a
	// known password is not recovering it from the catalog.
	restorePasswords(d)
	b := chtest.Database(t, env)
	target := testEngine(t, env, b, withDump(fsys, d), opts...)
	if _, err := target.Install(ctx); err != nil {
		refuse("install", err)
		return
	}
	if err := target.CheckSchemaLock(ctx); err != nil {
		refuse("target-lock", err)
		return
	}
	report, err := engine.Diff(ctx, a, b)
	if err != nil {
		refuse("diff", err)
		return
	}
	if !report.OK() {
		t.Logf("CONCRETE_REFUSED project=%s explicit_policy=%t stage=diff only_source=%v only_target=%v different=%d fires=%d", name, policy != "", report.OnlySource, report.OnlyTarget, len(report.Different), len(report.Fires))
		return
	}
	t.Logf("CONCRETE_MATCH project=%s explicit_policy=%t objects=%d matching=%d masked_objects=%d unverified=%d stable=true", name, policy != "", count, report.Matching, masked, len(report.Unverified))
}
