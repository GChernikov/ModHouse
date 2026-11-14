//go:build integration

package engine_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/gchernikov/modhouse/internal/engine"
)

// TestStatus: every migration pending on a fresh database; after install an edited and a
// deleted migration file, a changed and a new repeatable are reported; a database with
// one of the two state tables is refused.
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
	f.fs[daily] = file(string(f.fs[daily].Data) + "\n-- edited\n")
	f.fs["core/migrations/repeatable/users_v.sql"] = f.sql("CREATE OR REPLACE VIEW users_v%s AS SELECT id, name FROM users")
	f.fs["core/migrations/repeatable/names_v.sql"] = f.sql("CREATE OR REPLACE VIEW names_v%s AS SELECT name FROM users")
	st = status()
	if st.Mode != engine.ModeManaged || !st.Modules[0].Installed {
		t.Fatalf("installed: %+v", st)
	}
	if a := st.Modules[1].Applied; len(a) != 1 || !a[0].Edited || a[0].MissingFile {
		t.Fatalf("edited: %+v", a)
	}
	reps := make([]string, 0, len(st.Modules[0].Repeatables))
	for _, r := range st.Modules[0].Repeatables {
		reps = append(reps, fmt.Sprintf("%s changed=%t recorded=%t", r.Name, r.Changed(), r.RecordedChecksum != ""))
	}
	want(t, "repeatables", reps, []string{
		"names_v.sql changed=true recorded=false", "users_v.sql changed=true recorded=true",
	})

	delete(f.fs, daily)
	if a := status().Modules[1].Applied; len(a) != 1 || a[0].Edited || !a[0].MissingFile {
		t.Fatalf("deleted: %+v", a)
	}

	f.exec(t, "DROP TABLE modhouse_repeatables"+f.env.OnCluster()+" SYNC")
	_, err := f.engine(t).Status(t.Context())
	var inconsistent *engine.InconsistentStateError
	if !errors.As(err, &inconsistent) || !inconsistent.Versions || inconsistent.Repeatables {
		t.Fatalf("one state table: want InconsistentStateError, got %v", err)
	}
}
