package engine

import (
	"reflect"
	"testing"

	"github.com/gchernikov/modhouse/internal/project"
)

// keepConfirmed: a reference of an unchanged object confirmed by the server of the old
// entry stays confirmed (a target before ClickHouse 26.8); one neither confirmed, or new,
// stays unconfirmed.
func TestKeepConfirmed(t *testing.T) {
	old := project.LockObject{
		After:          map[string]string{"t": "fires_on", "raw": "to", "d": "dict"},
		Unconfirmed:    []string{"d"},
		TableFunctions: []string{"numbers"},
	}
	lo := project.LockObject{
		After:       map[string]string{"t": "fires_on", "raw": "to", "d": "dict", "e": "dict"},
		Unconfirmed: []string{"d", "e", "raw"},
	}
	keepConfirmed(&lo, old)
	if !reflect.DeepEqual(lo.Unconfirmed, []string{"d", "e"}) || !reflect.DeepEqual(lo.TableFunctions, old.TableFunctions) {
		t.Fatalf("%+v", lo)
	}
	lo = project.LockObject{After: old.After, Unconfirmed: []string{"raw"}}
	if keepConfirmed(&lo, old); lo.Unconfirmed != nil {
		t.Fatalf("%v", lo.Unconfirmed)
	}
}
