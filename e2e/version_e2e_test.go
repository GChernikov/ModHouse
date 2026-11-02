//go:build e2e

package e2e_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func binary(t *testing.T) string {
	t.Helper()

	bin := os.Getenv("MODHOUSE_BIN")
	if bin == "" {
		t.Skip("MODHOUSE_BIN is not set; run `make test-e2e`")
	}

	return bin
}

func TestVersion(t *testing.T) {
	out, err := exec.CommandContext(context.Background(), binary(t), "version").CombinedOutput()
	if err != nil {
		t.Fatalf("modhouse version: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) == "" {
		t.Fatal("empty version output")
	}
}
