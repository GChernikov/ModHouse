package sqlfile

import (
	"reflect"
	"testing"
)

func TestQueryParams(t *testing.T) {
	src := `SELECT {a:UInt64}, '{s:String}', {b : Array(Tuple(x UInt8, y String))} -- {c:Date}
FROM v(from = {from:Date}, to = {to:Date}) WHERE id = {a:UInt64} AND m = map('k', 1)['k'] /* {d:Date} */`
	got := QueryParams(src)
	want := []QueryParam{
		{"a", "UInt64"}, {"b", "Array(Tuple(x UInt8, y String))"}, {"from", "Date"}, {"to", "Date"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := QueryParams("SELECT {x:}, {:T}, {y:UInt8"); got != nil {
		t.Errorf("malformed: got %v", got)
	}
}
