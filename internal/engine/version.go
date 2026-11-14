// Package engine manages the schema of a ClickHouse data warehouse shared by several
// workloads: modules with dependencies and ownership, a desired state (schema/) plus
// human-written migrations proven equivalent to it, verification of live databases and
// cluster-aware execution. The CLI (internal/cli) is its only user: modhouse has no
// public Go API yet (docs/ROADMAP.md, "Public API").
package engine

// Version of modhouse; set at build time with
// -ldflags "-X github.com/gchernikov/modhouse/internal/engine.Version=...".
var Version = "dev"
