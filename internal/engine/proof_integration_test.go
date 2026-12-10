//go:build integration

package engine

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// TestProofFailsOnAWrongFile: the proof of schema refresh installs the written files
// into a second scratch database; a file that does not create what the history created,
// or a lock entry that does not expand to it, fails the refresh naming the object.
func TestProofFailsOnAWrongFile(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	on := env.OnCluster()
	opts := []Option{
		WithAppliedBy("test"), WithVars(Vars{"N": "300"}),
		WithScratch(func(context.Context) (*sql.DB, func() error, error) {
			//nolint:contextcheck // the database lives as long as the test
			return chtest.Database(t, env), func() error { return nil }, nil
		}),
	}
	if env.IsCluster() {
		opts = append(opts, WithTopology(Topology{Cluster: "{cluster}", InsertQuorum: 2}))
	}
	fsys := fstest.MapFS{
		"m/schema/t.sql": {Data: []byte("CREATE TABLE IF NOT EXISTS t" + on +
			" (id UInt64, s String) ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = ${N}")},
		"m/migrations/20260101000000_init.sql": {Data: []byte("SELECT 1")},
	}
	dump := func(t *testing.T) (*Engine, *Project, *Dump, *dumpFacts) {
		t.Helper()
		eng, err := New(chtest.Database(t, env), fsys, opts...) //nolint:contextcheck // lives as long as the test
		if err != nil {
			t.Fatal(err)
		}
		var scripts []sqlfile.Script
		head, err := eng.installScratch(ctx, &scripts)
		if err != nil {
			t.Fatal(err)
		}
		pv := &provenance{
			e: head, scripts: scripts, origins: sqlfile.History(scripts, head.isVar),
		}
		p, err := head.Load()
		if err != nil {
			t.Fatal(err)
		}
		facts, err := head.dumpFacts(ctx, p, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		d, err := head.dump(ctx, p, facts, "m", runOptions{}, head.historyEmitter(ctx, pv, p.Module("m"), facts))
		if err != nil || len(pv.problems) > 0 {
			t.Fatalf("dump: %v %+v", err, pv.problems)
		}
		if _, ok := facts.canonical["t"]; !ok {
			t.Fatal("dump must populate the shared canonical snapshot")
		}
		if _, err := head.proveWritten(ctx, p, []*Dump{d}, facts); err != nil {
			t.Fatalf("the files of the history: %v", err)
		}

		return head, p, d, facts
	}
	wantProof := func(t *testing.T, err error, object string) {
		t.Helper()
		var pe *ProofError
		if !errors.As(err, &pe) || len(pe.Diffs) != 1 || pe.Diffs[0].Object != object || !errcode.IsFinding(errcode.Code(err)) {
			t.Fatalf("want a ProofError of %s, got %v", object, err)
		}
	}

	t.Run("file", func(t *testing.T) {
		t.Parallel()
		head, p, d, facts := dump(t)
		d.Files[0].Content = []byte(strings.Replace(string(d.Files[0].Content), "ORDER BY id", "ORDER BY (id, s)", 1))
		_, err := head.proveWritten(ctx, p, []*Dump{d}, facts)
		wantProof(t, err, "m/t")
	})
	t.Run("kept file", func(t *testing.T) {
		t.Parallel()
		// A file kept as it is that does not create the object of the history was edited
		// without a migration: the error says so.
		head, p, d, facts := dump(t)
		d.Files[0].Content = []byte(strings.Replace(string(d.Files[0].Content), "ORDER BY id", "ORDER BY (id, s)", 1))
		d.Files[0].Verbatim = true
		_, err := head.proveWritten(ctx, p, []*Dump{d}, facts)
		wantProof(t, err, "m/t")
		if !strings.Contains(err.Error(), "m/schema/t.sql does not create what the migrations give: "+EditHint) {
			t.Errorf("no hint: %v", err)
		}
	})
	t.Run("lock", func(t *testing.T) {
		t.Parallel()
		head, p, d, facts := dump(t)
		lo := d.Lock.Objects["t"]
		if !strings.Contains(lo.DDL, "parts_to_throw_insert = ${N}") {
			t.Fatalf("lock entry without the placeholder:\n%s", lo.DDL)
		}
		lo.DDL = strings.Replace(lo.DDL, "parts_to_throw_insert = ${N}", "parts_to_throw_insert = 400", 1)
		d.Lock.Objects["t"] = lo
		_, err := head.proveWritten(ctx, p, []*Dump{d}, facts)
		wantProof(t, err, "m/t (schema.lock)")
	})
}
