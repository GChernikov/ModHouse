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
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone corpus only")
	}
	// These are the five standalone projects restored in the earlier research.
	// The bool records proven independent admission, not old Dump + Install success.
	required := map[string]bool{"umami": true, "trench": true, "highlight": false, "plausible": false, "uptrace": false}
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
