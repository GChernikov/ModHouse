package engine

import (
	"reflect"
	"testing"

	"github.com/gchernikov/modhouse/internal/state"
)

// An applied version without its file is newer than every file (an older release over a
// newer database) or missing from the middle of the history; the bootstrap marker and
// versions not applied are not listed.
func TestWithoutFile(t *testing.T) {
	m := &Module{Migrations: []*Migration{{Version: 1}, {Version: 3}}}
	ms := &state.ModuleState{Latest: map[int64]state.Event{
		0: {Action: state.Bootstrap}, 1: {Action: state.Executed}, 2: {Action: state.Executed, File: "2_b.sql"},
		3: {Action: state.Executed}, 4: {Action: state.Rollback}, 5: {Action: state.Executed, File: "5_e.sql"},
	}}
	want := []WithoutFile{{Version: 2, File: "2_b.sql"}, {Version: 5, File: "5_e.sql", NewerThanFiles: true}}
	if got := withoutFile(m, ms); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}
