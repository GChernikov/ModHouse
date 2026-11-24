package check

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"testing/fstest"
)

// TestProjectNeedsScratch: without NewDatabase nothing runs.
func TestProjectNeedsScratch(t *testing.T) {
	if _, err := (&Project{}).Check(t.Context()); !errors.Is(err, ErrNoScratch) {
		t.Fatalf("want ErrNoScratch, got %v", err)
	}
}

// TestProjectStopsAfterAFailedStep: violations fail lint with its verdict, the steps
// after it do not run and no scratch database is created.
func TestProjectStopsAfterAFailedStep(t *testing.T) {
	fsys := fstest.MapFS{"core/migrations/bad_name.sql": {Data: []byte("SELECT 1")}}
	p := &Project{Base: fsys, Head: fsys, NewDatabase: func(context.Context) (*sql.DB, func() error, error) {
		t.Fatal("a scratch database after a failed lint")

		return nil, nil, nil
	}}
	rep, err := p.Check(t.Context())
	if !errors.Is(err, ErrLintFailed) || rep.Checks[0].Error == nil || rep.Checks[0].Error.Code != "lint_failed" {
		t.Fatalf("err %v", err)
	}
	got := make([]Status, 0, len(rep.Checks))
	for _, s := range rep.Checks {
		got = append(got, s.Status)
	}
	if want := []Status{StatusFailed, StatusNotRun, StatusNotRun, StatusNotRun}; !slices.Equal(got, want) {
		t.Fatalf("statuses %v, want %v", got, want)
	}
}
