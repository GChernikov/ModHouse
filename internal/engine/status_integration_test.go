//go:build integration

package engine_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestStatus: every migration pending on a fresh database; after install an edited and a
// deleted migration file are reported. A table modhouse_repeatables left by an earlier
// release is neither read nor dropped.
func TestStatus(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	status := func() *engine.Status {
		t.Helper()
		st, err := f.engine(t).Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		return st
	}
	st := status()
	if st.Mode != engine.ModeFresh || len(st.Modules) != 2 || len(st.Modules[0].Pending) != 2 ||
		len(st.Modules[1].Pending) != 1 || st.Modules[0].Installed {
		t.Fatalf("fresh: %+v", st)
	}

	install(t, f.engine(t))
	const daily = "reports/migrations/20260103000000_daily.sql"
	f.fs[daily] = file(strings.Replace(string(f.fs[daily].Data), "(d Date)", "(d Date32)", 1))
	st = status()
	if st.Mode != engine.ModeManaged || !st.Modules[0].Installed {
		t.Fatalf("installed: %+v", st)
	}
	if a := st.Modules[1].Applied; len(a) != 1 || !a[0].Edited || a[0].MissingFile {
		t.Fatalf("edited: %+v", a)
	}
	delete(f.fs, daily)
	if a := status().Modules[1].Applied; len(a) != 1 || a[0].Edited || !a[0].MissingFile {
		t.Fatalf("deleted: %+v", a)
	}

	f.exec(t, "CREATE TABLE modhouse_repeatables"+f.env.OnCluster()+" (module String) ENGINE = Memory")
	if st := status(); st.Mode != engine.ModeManaged {
		t.Fatalf("with a leftover modhouse_repeatables: %+v", st)
	}
	if !slices.Contains(chtest.Strings(t, f.db, "SELECT name FROM system.tables WHERE database = currentDatabase()"),
		"modhouse_repeatables") {
		t.Fatal("modhouse_repeatables dropped")
	}
}
