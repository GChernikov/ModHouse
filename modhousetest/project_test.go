package modhousetest

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"testing/fstest"
)

// TestProjectWorst: an error is worse than a failure, a step not run follows one of them.
func TestProjectWorst(t *testing.T) {
	for _, c := range []struct {
		statuses []Status
		want     Status
	}{
		{[]Status{StatusOK, StatusOK}, StatusOK},
		{[]Status{StatusOK, StatusFailed, StatusNotRun}, StatusFailed},
		{[]Status{StatusFailed, StatusNotRun, StatusError}, StatusError},
	} {
		rep := &ProjectReport{}
		for _, s := range c.statuses {
			rep.Steps = append(rep.Steps, Step{Status: s})
		}
		if got := rep.Worst(); got != c.want || rep.OK() != (c.want == StatusOK) {
			t.Errorf("%v: %s", c.statuses, got)
		}
	}
}

// TestProjectNeedsScratch: without NewDatabase nothing runs.
func TestProjectNeedsScratch(t *testing.T) {
	if _, err := (&Project{}).Check(t.Context()); !errors.Is(err, ErrNoScratch) {
		t.Fatalf("want ErrNoScratch, got %v", err)
	}
}

// TestProjectStopsAfterAFailedStep: violations fail validate, the steps after it do not
// run and no scratch database is created.
func TestProjectStopsAfterAFailedStep(t *testing.T) {
	fsys := fstest.MapFS{"core/migrations/bad_name.sql": {Data: []byte("SELECT 1")}}
	p := &Project{Base: fsys, Head: fsys, NewDatabase: func(context.Context) (*sql.DB, func() error, error) {
		t.Fatal("a scratch database after a failed validate")

		return nil, nil, nil
	}}
	rep, err := p.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := make([]Status, 0, len(rep.Steps))
	for _, s := range rep.Steps {
		got = append(got, s.Status)
	}
	if want := []Status{StatusFailed, StatusNotRun, StatusNotRun, StatusNotRun}; !slices.Equal(got, want) {
		t.Fatalf("statuses %v, want %v", got, want)
	}
}
