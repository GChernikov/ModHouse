//go:build integration && corpus && astresearch

package engine_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Export the exact prepared foreign migrations used by TestCorpus, without
// starting ClickHouse. This measures parser coverage, not schema equivalence.
func TestExportASTResearchCorpus(t *testing.T) {
	path := os.Getenv("MODHOUSE_AST_CORPUS_JSONL")
	if path == "" {
		t.Fatal("set MODHOUSE_AST_CORPUS_JSONL")
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, s := range corpus {
		t.Run(s.name, func(t *testing.T) {
			migrations := s.migrations(t, corpusVars{db: "mh_ast_research", password: "synthetic_password"})
			for _, p := range sortedPaths(migrations) {
				src := string(migrations[p].Data)
				for i, st := range sqlfile.Statements(src) {
					if len(st.Tokens) == 0 {
						continue
					}
					q := src[st.Tokens[0].Off:st.Tokens[len(st.Tokens)-1].End]
					if err := enc.Encode(map[string]any{
						"suite": s.name, "path": p, "index": i, "sql": q,
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
}
