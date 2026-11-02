// Package modhouse manages the schema of a ClickHouse data warehouse shared by several
// workloads: modules with dependencies and ownership, a desired state (schema/) plus
// human-written migrations proven equivalent to it, verification of live databases and
// cluster-aware execution.
//
// The API is not stable before v1.0.
package modhouse

// Version of modhouse; set at build time with
// -ldflags "-X github.com/gchernikov/modhouse.Version=...".
var Version = "dev"
