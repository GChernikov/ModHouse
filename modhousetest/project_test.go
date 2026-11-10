package modhousetest

import (
	"errors"
	"testing"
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
