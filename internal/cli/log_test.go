package cli

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/gchernikov/modhouse/internal/errcode"
)

// The log names the four levels as --log-level does, in both formats.
func TestLevelNames(t *testing.T) {
	for format, want := range map[string]string{formatText: "level=warning", formatJSON: `"level":"warning"`} {
		var b bytes.Buffer
		h, err := newHandler(&b, format, slog.LevelDebug)
		if err != nil {
			t.Fatal(err)
		}
		slog.New(h).Warn("w") //nolint:forbidigo // the name of the level
		if !strings.Contains(b.String(), want) {
			t.Errorf("%s: %s", format, b.String())
		}
	}
}

// The document gets the warnings whatever --log-level, once each, with their code and
// attributes as JSON shows them.
func TestCollector(t *testing.T) {
	var b bytes.Buffer
	a := &app{flags: &globalFlags{LogLevel: "error", LogFormat: formatText}}
	if err := a.initLogger(&b); err != nil {
		t.Fatal(err)
	}
	log := a.logger.With("module", "core")
	for range 2 {
		errcode.Warning(context.Background(), log, "lock_taken_over", "taking over stale lock",
			"owner", "h:1:x", "heartbeat_age", 3*time.Second, "error", errors.New("e"))
	}
	a.logger.Info("not collected")
	got := a.messages.all()
	if b.Len() != 0 || len(got) != 1 {
		t.Fatalf("stderr %q, messages %+v", b.String(), got)
	}
	m := got[0]
	if m.Level != "warning" || m.Code != "lock_taken_over" || m.Module != "core" || m.Attrs["owner"] != "h:1:x" ||
		m.Attrs["heartbeat_age"] != "3s" || m.Attrs["error"] != "e" {
		t.Errorf("%+v", m)
	}
}
