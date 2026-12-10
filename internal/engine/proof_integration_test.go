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
		"m/migrations/20260101000000_init.sql": {Data: []byte("SELECT throwIf(1)")},
	}
	dump := func(t *testing.T) (*Engine, *Project, *Dump, *dumpFacts) {
		t.Helper()
		eng, err := New(chtest.Database(t, env), fsys, opts...) //nolint:contextcheck // lives as long as the test
		if err != nil {
			t.Fatal(err)
		}
		head, err := eng.installScratch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		p, err := head.Load()
		if err != nil {
			t.Fatal(err)
		}
		facts, err := head.dumpFacts(ctx, p, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		values := Vars{"N": "300"}
		prior, _, err := readPriorModel(p, "", values, env.OnCluster())
		if err != nil {
			t.Fatal(err)
		}
		dumps, err := head.generateCatalog(ctx, p, facts, prior, values, "m")
		if err != nil {
			t.Fatal(err)
		}
		d := dumps[0]
		if d.Lock.Migration != 0 {
			t.Fatal("catalog generation must not attach a native migration boundary")
		}
		// A structurally correct catalog needs no migration boundary.
		staged, err := writtenFS(head.fsys, p, dumps)
		if err != nil {
			t.Fatal(err)
		}
		source := &Engine{db: head.db, fsys: staged, opts: head.opts}
		if err := source.checkCatalogLock(ctx, Modules("m")); err != nil {
			t.Fatalf("structural lock check: %v", err)
		}
		var stale *SchemaLockError
		if err := source.CheckSchemaLock(ctx, Modules("m")); !errors.As(err, &stale) || len(stale.Stale) != 1 {
			t.Fatalf("native lock check must still detect a stale migration: %v", err)
		}
		// An unrelated, invalid migration must not even enter validation of
		// the restored schema. Keep it in the staged filesystem deliberately.
		staged["m/migrations/foreign.sql"] = &fstest.MapFile{Data: []byte("SELECT ${UNDECLARED_PROOF_VAR}")}
		head.fsys = staged
		// Restore must not execute the deliberately failing migration or
		// require its version in the lock.
		if _, ok := facts.canonical["t"]; !ok {
			t.Fatal("dump must populate the shared canonical snapshot")
		}
		if err := head.proveCatalog(ctx, p, []*Dump{d}, facts, nil); err != nil {
			t.Fatalf("the candidate files: %v", err)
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
		d.Files[0].Content = []byte(strings.Replace(string(d.Files[0].Content), "parts_to_throw_insert = ${N}", "parts_to_throw_insert = 400", 1))
		err := head.proveCatalog(ctx, p, []*Dump{d}, facts, nil)
		wantProof(t, err, "m/t")
	})
	t.Run("kept file", func(t *testing.T) {
		t.Parallel()
		// A file kept as it is that does not create the object of the history was edited
		// without a migration: the error says so.
		head, p, d, facts := dump(t)
		d.Files[0].Content = []byte(strings.Replace(string(d.Files[0].Content), "parts_to_throw_insert = ${N}", "parts_to_throw_insert = 400", 1))
		d.Files[0].Verbatim = true
		err := head.proveCatalog(ctx, p, []*Dump{d}, facts, nil)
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
		err := head.proveCatalog(ctx, p, []*Dump{d}, facts, nil)
		var lockErr *SchemaLockError
		if !errors.As(err, &lockErr) || len(lockErr.Diffs) != 1 || lockErr.Diffs[0].Object != "m/t" ||
			!strings.Contains(err.Error(), "source lock") {
			t.Fatalf("expected source lock mismatch: %v", err)
		}
	})
}
