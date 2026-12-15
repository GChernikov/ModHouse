//go:build integration && corpus

package engine_test

import (
	"net"
	"os"
	"testing"
	"time"
)

// TestIndependentCorpusPrefetch acquires only the pinned inputs before the
// offline experiment. It needs neither a ClickHouse connection nor a Docker
// socket. The cache is mounted read-only for the subsequent test binary.
func TestIndependentCorpusPrefetch(t *testing.T) {
	if os.Getenv("MODHOUSE_CORPUS_PREFETCH") != "1" {
		t.Skip("explicit prefetch only")
	}
	for _, s := range corpus {
		switch s.name {
		case "highlight", "umami", "plausible", "uptrace", "trench":
			t.Run(s.name, func(t *testing.T) {
				paths := s.paths(t)
				for _, path := range paths {
					s.fetch(t, path)
				}
				t.Logf("prefetched %d files at %s", len(paths), s.commit)
			})
		}
	}
}

// assertCorpusIsolation verifies the network namespace that the test runner
// shares with the disposable ClickHouse server. It is not a general proof of
// isolation for arbitrary scratch factories or a hostile Docker host.
func assertCorpusIsolation(t *testing.T) {
	t.Helper()
	if os.Getenv("MODHOUSE_ISOLATED_CORPUS") != "1" {
		t.Skip("run through the offline corpus runner")
	}
	if os.Getenv("GITHUB_TOKEN") != "" {
		t.Fatal("GitHub token must not enter the isolated runner")
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	loopback := false
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback == 0 {
			t.Fatalf("unexpected non-loopback interface %s", iface.Name)
		}
		loopback = true
	}
	if !loopback {
		t.Fatal("loopback interface missing")
	}
	// RFC 5737 documentation address; no real external service is probed.
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(t.Context(), "tcp", "192.0.2.1:80")
	if err == nil {
		_ = conn.Close()
		t.Fatal("unexpected external connectivity")
	}
	t.Log("ISOLATION_OK loopback_only=true external_dial_failed=true token_absent=true")
}
