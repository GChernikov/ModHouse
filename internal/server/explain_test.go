package server

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// TestExplain: an error of the server with a known code, wrapped, gets its hint; other
// errors none.
func TestExplain(t *testing.T) {
	err := fmt.Errorf("install: %w", &clickhouse.Exception{Code: 344, Message: "Support for x is disabled"})
	if h := Explain(err); !strings.Contains(h, "names the setting") {
		t.Errorf("344: %q", h)
	}
	for _, err := range []error{
		&clickhouse.Exception{Code: 60}, errors.New("plain"), nil,
	} {
		if h := Explain(err); h != "" {
			t.Errorf("%v: %q", err, h)
		}
	}
}
