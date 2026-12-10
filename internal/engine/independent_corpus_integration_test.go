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

// TestIndependentCorpusAdmission requires every pinned standalone schema to
// restore structurally and produce identical artifacts on repeat. The caller
// supplies masked fixture credentials explicitly; no migration history enters
// the generator.
func TestIndependentCorpusAdmission(t *testing.T) {
	assertCorpusIsolation(t)
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone corpus only")
	}
	selected := map[string]bool{"umami": true, "trench": true, "highlight": true, "plausible": true, "uptrace": true}
	for _, s := range corpus {
		if !selected[s.name] {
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
			fsys := fstest.MapFS{"c/module.yaml": file("")}
			attempts := 0
			newEngine := func(project fstest.MapFS) *engine.Engine {
				t.Helper()
				e, err := engine.New(a, project,
					engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}),
					engine.WithRuleLevel("idempotent_ddl", engine.LevelDisabled),
					engine.WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
						if err := scratchCtx.Err(); err != nil {
							return nil, nil, err
						}
						attempts++
						return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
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
				d, v, err := e.IndependentSchemasForCorpus(ctx, nil)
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
			structural, structuralVars, err := newEngine(structuralFS).IndependentSchemasForCorpus(ctx, supplied)
			if err != nil {
				if structural != nil || structuralVars != nil {
					t.Fatal("structural refusal returned partial artifacts")
				}
				t.Logf("STRUCTURAL_REFUSED project=%s scratch_attempts=%d reason=%v", s.name, attempts, err)
				t.Error("structural experiment could not restore corpus with required facts supplied")
			} else {
				if len(structural) != 1 || len(structural[0].Files) != len(tables) || len(structural[0].Lock.Objects) != len(tables) {
					t.Fatal("structural refresh omitted objects")
				}
				d := structural[0]
				repeat, _, err := newEngine(withDump(structuralFS, d)).IndependentSchemasForCorpus(ctx, structuralVars)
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
				if attempts != 2 {
					t.Fatalf("expected one scratch per generation, got %d", attempts)
				}
				t.Logf("STRUCTURAL_MATCH project=%s objects=%d scratch_attempts=%d stable=true", s.name, len(d.Files), attempts)
			}
		})
	}
}
