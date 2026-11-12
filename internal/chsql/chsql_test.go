package chsql

import (
	"errors"
	"fmt"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestException(t *testing.T) {
	err := fmt.Errorf("drop t: %w", &clickhouse.Exception{Code: HaveDependentObjects, Message: "t has dependents"})
	if ex, ok := Exception(err, HaveDependentObjects); !ok || ex.Message != "t has dependents" {
		t.Fatalf("got %v %v", ex, ok)
	}
	if Is(err, KeeperException) || Is(errors.New("plain"), HaveDependentObjects) {
		t.Fatal("matched another code or a plain error")
	}
}
