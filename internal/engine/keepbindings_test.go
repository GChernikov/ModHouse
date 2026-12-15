package engine

import (
	"reflect"
	"testing"
)

func TestWholeVariable(t *testing.T) {
	for text, want := range map[string]bool{
		"'${BROKERS}'": true, "${N}": true, "'${TOPIC_PREFIX}orders'": false, "'a${X}'": false,
		"'kafka:9092'": false, "toIntervalDay(${N})": false,
	} {
		if _, got := wholeVariable(text); got != want {
			t.Errorf("%s: got %v, want %v", text, got, want)
		}
	}
}

func TestExcludeObjects(t *testing.T) {
	keep := map[string]bool{"schema_migrations": true, "orders": true, "orders_tmp": false}
	excluded, err := excludeObjects(keep, []string{"schema_migrations", "schema_*", "*_tmp"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(excluded, []string{"schema_migrations"}) {
		t.Errorf("excluded %v: an object the dump did not take is not excluded", excluded)
	}
	want := map[string]bool{"schema_migrations": false, "orders": true, "orders_tmp": false}
	if !reflect.DeepEqual(keep, want) {
		t.Errorf("got %v, want %v", keep, want)
	}
	if _, err := excludeObjects(keep, []string{"["}); err == nil {
		t.Error("a bad pattern is no error")
	}
}
