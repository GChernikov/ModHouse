# Migrator-independent schema extraction

Status: exploratory; no production behavior changes. Experimental tests have been authored but not yet executed.

## Question

Can a schema installed by an arbitrary external migrator be turned into a reproducible, portable schema without reading that migrator's filesystem, version history, or source language?

## Protocol

1. Install the pinned external corpus using its own fixture preparation. Give the dump engine only the live database and a minimal module configuration. Restore the generated files and lock into an empty database without migrations; compare source and target. A known fixture password is supplied out of band, not recovered from metadata. Record failures per schema and topology.
2. For each failure, determine whether another catalog field, executed DDL, an explicitly supplied value, or a scope restriction is required. Only then add a query-log-assisted experiment. Capture only isolated scratch executions; never publish raw queries or secrets. Validate logging completeness, ordering and truncation rather than assuming query_log is authoritative.
3. Exercise current portable dump classification with two independent Kafka objects sharing a broker but differing in topics and consumers. Do not infer shared parameter identity from equal values. Evaluate explicit object/address bindings, shared variable rules, partial expressions, secret handling and unknown fields.
4. Re-dump unchanged and changed schemas; check file and lock stability, parameter name collisions, new/deleted/renamed objects and user-defined bindings. Distinguish equality at known values from portability across environments.
5. Install through a minimal external program (not a ModHouse migration reader) and compare the resulting artifact. Evaluate excluding external migration bookkeeping tables.
6. Compare guarantees with native refresh. Keep the native path unless evidence supports replacement.

## Initial code observations (not experiment results)

- Engine.Dump already reads a live database without provenance, but requires project loading and a module. It sets lock Migration using LastMigration.
- PortableDump names variables by object and address/role; equal values do not imply identity. Existing portable integration tests demonstrate broker and password classification, URL handling, required secrets and a round trip.
- Existing corpus tests dump from an independently installed database, but retain migration files during subsequent validation. The new experiment removes those files from both dump and restore inputs.
- Current native refresh preserves authored placeholders from source history. Executed SQL cannot identify whether a literal was authored, interpolated or computed.
- Metadata-only means no source migration history supplied by the caller; audit catalog/graph internals before claiming no query_log reads anywhere.
- Schema equivalence is not equivalent to data migration, external side effects, production deployment safety, or preservation of masked secrets.

## Results

Pending execution. Report each stage with exact ClickHouse version, topology, test name, pass/fail/skip, counterexample and required information. Start with one standalone server and expand only where the evidence justifies it.

Tests: `internal/engine/independent_schema_research_test.go`, tags `integration,corpus,research`. Do not open a PR or launch the full CI matrix during exploratory work.
