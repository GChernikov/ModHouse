package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/gchernikov/modhouse/internal/state"
)

// TestMeanwhile: a later snapshot of a run refuses a failed or unknown event another run
// wrote meanwhile, in the modules of the run (install: the selection with its
// dependencies; rollback, reapply: every module of the journal), and nothing else.
func TestMeanwhile(t *testing.T) {
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	ev := func(module string, version int64, action state.Action, run string, sec int) state.Event {
		return state.Event{Module: module, Version: version, Action: action, RunID: run, EventAt: at.Add(time.Duration(sec) * time.Second)}
	}
	before := state.Journal{ev("a", 1, state.Executed, "x", 0), ev("b", 1, state.Failed, "x", 1)}
	for name, tc := range map[string]struct {
		after       state.Journal
		journalWide bool
		refused     bool
	}{
		"nothing new":           {before, false, false},
		"failed meanwhile":      {append(before, ev("a", 2, state.Failed, "other", 5)), false, true},
		"unknown meanwhile":     {append(before, ev("a", 2, state.Unknown, "other", 5)), false, true},
		"executed meanwhile":    {append(before, ev("a", 2, state.Executed, "other", 5)), false, false},
		"failed by this run":    {append(before, ev("a", 2, state.Failed, "self", 5)), false, false},
		"failed before the run": {before, false, false},
		"failed again":          {append(before, ev("b", 1, state.Failed, "other", 5)), true, true},
		"module out of the run": {append(before, ev("b", 2, state.Failed, "other", 5)), false, false},
		"module of the journal": {append(before, ev("b", 2, state.Failed, "other", 5)), true, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := &run{e: &Engine{opts: options{runID: "self"}}, order: []string{"a"}, journalWide: tc.journalWide}
			if err := r.meanwhile(before); err != nil {
				t.Fatal(err)
			}
			err := r.meanwhile(tc.after)
			if refused := errors.Is(err, ErrFailedMeanwhile); refused != tc.refused {
				t.Fatalf("refused %v, want %v: %v", refused, tc.refused, err)
			}
		})
	}
}
