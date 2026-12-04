package chsql

import (
	"context"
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

// A refusal is an exception of the server about the query; a lost connection, a done
// context, a timeout, a cancel and an unreachable Keeper are failures to run it.
func TestRefused(t *testing.T) {
	ctx := t.Context()
	ex := func(code int32) error { return fmt.Errorf("describe: %w", &clickhouse.Exception{Code: code}) }
	if !Refused(ctx, ex(47)) {
		t.Error("an unknown identifier is not a refusal")
	}
	for _, err := range []error{errors.New("connection reset"), ex(TimeoutExceeded), ex(QueryWasCancelled), ex(KeeperException)} {
		if Refused(ctx, err) {
			t.Errorf("%v is a refusal", err)
		}
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if Refused(done, ex(47)) {
		t.Error("an exception after the context is done is a refusal")
	}
}
