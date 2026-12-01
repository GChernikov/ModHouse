package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gchernikov/modhouse/internal/config"
)

func TestProjectWriterStoresSnapshotsInModulesDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := projectWriter(&config.Config{ModulesDir: dir})
	const name = "expected.csv"
	const fixture = "id\n1\n"
	if err := write(name, []byte(fixture)); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || string(got) != fixture {
		t.Fatalf("snapshot = %q, %v", got, err)
	}
}
