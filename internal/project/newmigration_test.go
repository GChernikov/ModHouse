package project

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// migrations returns a project with the migrations (module → versions, all named
// <version>_m<i>.sql) and an invalid file in core.
func migrations(versions map[string][]int64) *Project {
	p := &Project{}
	for _, name := range []string{"core", "reports"} {
		m := &Module{Name: name, Dir: name}
		for i, v := range versions[name] {
			desc := "m" + strconv.Itoa(i)
			m.Migrations = append(m.Migrations, &Migration{
				File:    File{Path: name + "/migrations/" + strconv.FormatInt(v, 10) + "_" + desc + ".sql"},
				Version: v, Description: desc, Valid: true,
			})
		}
		p.Modules = append(p.Modules, m)
	}
	core := p.Modules[0]
	core.Migrations = append(core.Migrations, &Migration{File: File{Path: "core/migrations/bad.sql"}})

	return p
}

func TestNewMigration(t *testing.T) {
	p := migrations(map[string][]int64{"core": {20260101120000}})
	now := time.Date(2026, 1, 2, 15, 4, 5, 0, time.FixedZone("x", 3*3600))
	f, err := p.NewMigration(p.Modules[1], "add_daily", now)
	if err != nil {
		t.Fatal(err)
	}
	if f.Path != "reports/migrations/20260102120405_add_daily.sql" ||
		!strings.HasPrefix(string(f.Content), "-- reports: add_daily\n") {
		t.Fatalf("%s:\n%s", f.Path, f.Content)
	}
	// goose takes every comment line containing "+goose" for an annotation.
	if strings.Contains(string(f.Content), "+goose") {
		t.Fatalf("header:\n%s", f.Content)
	}

	for _, desc := range []string{"", "a/b", `a\b`, "a b", "a\tb"} {
		if _, err := p.NewMigration(p.Modules[1], desc, now); !errors.Is(err, ErrInvalidDescription) {
			t.Errorf("description %q: %v", desc, err)
		}
	}
	taken := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if _, err := p.NewMigration(p.Modules[1], "x", taken); !errors.Is(err, ErrVersionTaken) ||
		!strings.Contains(err.Error(), "module core") {
		t.Errorf("version of another module: %v", err)
	}
}

func TestRebase(t *testing.T) {
	p := migrations(map[string][]int64{
		"core":    {20260101000000, 20260301000000},
		"reports": {20260101000001, 20260101000002},
	})
	b, c := "reports/migrations/20260101000001_m0.sql", "reports/migrations/20260101000002_m1.sql"
	now := time.Date(2026, 2, 1, 0, 0, 0, 500, time.UTC)

	// Ordered by version whatever the order of the arguments, after the newest other
	// migration, which is newer than now; a duplicate argument counts once.
	got, err := p.Rebase([]string{c, b, c}, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []Rename{
		{From: b, To: "reports/migrations/20260301000001_m0.sql"},
		{From: c, To: "reports/migrations/20260301000002_m1.sql"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// From now when it is newer than every other migration.
	later := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	if got, err := p.Rebase([]string{b}, later); err != nil || got[0].To != "reports/migrations/20260501100000_m0.sql" {
		t.Fatalf("from now: %v %v", got, err)
	}

	// Ported migrations with short versions (not timestamps) are older than any.
	ported := migrations(map[string][]int64{"core": {18500}, "reports": {20260101000001}})
	if got, err := ported.Rebase([]string{"reports/migrations/20260101000001_m0.sql"}, now); err != nil ||
		got[0].To != "reports/migrations/20260201000000_m0.sql" {
		t.Fatalf("after ported: %v %v", got, err)
	}

	for _, f := range []string{"core/migrations/bad.sql", "../modhouse.yaml", "reports/migrations/none.sql"} {
		if _, err := p.Rebase([]string{f}, now); !errors.Is(err, ErrNotMigration) {
			t.Errorf("%s: %v", f, err)
		}
	}
}
