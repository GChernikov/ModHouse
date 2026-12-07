# ClickHouse AST experiment — status and next gates

## Reproducible inputs

- ModHouse base: 8fb7c27dce56b7758b28ebc325d2fb44d612771a.
- PR #19 comparison: a8c9f773a45cc392ab6fd5dfd0fa81bf72fa6dc6.
- ClickHouse parser: 79416bcb2e7ae36b59adf4679b96586e99966462.
- Go runtime probe: wazero v1.12.0, isolated module.
- CI run: https://github.com/GChernikov/ModHouse/actions/runs/47841232879

As observed during the run on 2026-12-07, both corpus export (including actual
PR19 Places output) and Go probe compilation passed. The unstripped Linux amd64
probe is 8,128,643 bytes, excluding the WASM module; this is not incremental
ModHouse binary size. Parser build and runtime/round-trip tests had not completed.

The pinned upstream build job was skipped, so a missing/403 S3 object falls back
to building the upstream standalone parser, not the whole ClickHouse server.

## Important boundaries

The WASM producer itself validates its serialized AST by deserializing it before
returning it. See utils/wasm-parser/wasm_parser.cpp in the pinned upstream commit.
A successful SQL parse can therefore return ast: null with ast_error. Count
this separately from syntax refusal; do not silently fall back and report it as
AST support.

The current corpus exports prepared migrations, not server-generated final DDL.
Address comparison with Places is diagnostic, not an independent correctness
oracle. The first probe deliberately has a preliminary slot walker. An address
match alone cannot establish value preservation, allowed placement, or provenance.

## Gate 2: AST Bind / portable export

Start only after obtaining the first parser report, to avoid adapting around
guessed JSON shapes. Work on synthetic DDL and public corpus only.

1. Record AST node shape for settings (Field), engine positional arguments,
   dictionary Pair, identifiers and TTL. Preserve integer precision (json.Number
   or RawMessage in Go); reject ambiguous/duplicate addresses.
2. Implement slot traversal with policy equivalent to PR19: restrict value
   kinds, distinguish CREATE TABLE from VIEW/MV and CREATE AS/REPLACE, reject
   nonliteral expressions where the current contract rejects them. Treat
   named collections and nested SOURCE keys explicitly. Compare addresses AND
   extracted values, not only address sets. Test unsupported forms separately.
3. For each supported slot, mutate only that Field or AST node using synthetic
   values (including quoted composite templates and numeric literals). Render,
   parse again, assert exactly the intended slot changed and no other semantic
   nodes changed. Restore ModHouse templates with collision-free markers only
   at known positions; do not reconstruct provenance by matching real values.
4. Run both original and AST-generated SQL on real target ClickHouse versions
   25.5, 26.3, 26.8, 26.10, 26.11. Verify same schema and typed values across
   at least two environments. Compare actual SHOW CREATE and dump output, not
   only migration input. Test masked secrets with synthetic credentials.
5. Compare with PR19 TestPlaces, TestMisplaced, Bind/LockEntry tests and portable
   dump tests. Preserve refusal behavior unless a change is explicitly justified.
   Validate zero unintended schema changes and repeatable output.
6. Measure Go binary delta with/without embedded parser, cold start, repeated
   parse throughput, memory, errors/recovery and supported OS/architecture.
   Use the existing probe to determine whether compiler or interpreter can run
   the unmodified upstream WASM before introducing dependencies into main.

## Gate 3: History / refresh

Only if Gate 2 works: substitute the AST extraction layer in the history,
without rewriting the last-writer logic. Keep real ClickHouse execution and
proof, the current schema.lock format, goose splitting, @on and envsub.
Run the full updated TestRefreshParams suite with alternate values and repeated
refresh. Separately measure code removed/added (including adapters, policies,
error handling, and distribution/build maintenance).

AST supplies grammar, not executed DDL semantics or parameter provenance.
If unsupported cases require a second full SQL parser, or if version drift
makes the coverage unacceptable, do not adopt the AST backend for production.

## Results, 2026-12-07

- Original and exnref WASM outputs matched on the corpus; both wazero compiler
  and interpreter passed, including recovery from parser errors:
  https://github.com/GChernikov/ModHouse/actions/runs/47843783441
- Compiler cold compilation 540 ms, 100 parses 72 ms; interpreter 64 ms and
  712 ms respectively. Single runner measurements, not benchmarks.
- 11 focused Bind cases passed (7 transformations, 4 expected refusals):
  https://github.com/GChernikov/ModHouse/actions/runs/47845015693
- 24 fresh-install vs upgrade comparisons passed (4 MergeTree cases, 2
  parameter sets, 3 server release lines):
  https://github.com/GChernikov/ModHouse/actions/runs/47845314126
- Go embedded portable prototype (docs/research/ast-portable) passed 13 fixtures
  (9 transformations, 4 expected refusals), built with CGO_ENABLED=0, no
  external WASM file at runtime. 10,301,083 bytes unstripped on Linux amd64;
  not incremental ModHouse size:
  https://github.com/GChernikov/ModHouse/actions/runs/47846584853
- Portable classification oracle uses PR19 head
  3e5ae8c9dda88621a0a1f97053da4cf1838579e0. Address corpus oracle remains
  pinned to a8c9f77, for reproducibility.

### Corpus diagnosis

Of 1109 inputs, 1067 strictly stable, 32 formatter spelling differences
with identical reparsed AST, 9 AST changes only in is_operator flags,
1 unsupported inline INSERT. Thus no structural difference beyond those
flags was observed by this diagnostic; this is not a semantic proof.
https://github.com/GChernikov/ModHouse/actions/runs/47846658623

7 residual address differences: 5 CREATE OR REPLACE DICTIONARY cases
excluded by the experimental replace_table filter, 2 clustered Langfuse
ALTER MODIFY SETTING statements where the pinned Places oracle misses
enable_block_offset_column after enable_block_number_column. Verify the
second discrepancy against latest PR and distinguish CREATE OR REPLACE
from bare REPLACE. Never train the AST extractor simply to reproduce a bug.

PortableOf oracle reports a named_collection dependency "Authorization"
for nested HTTP HEADERS(HEADER(NAME 'Authorization' VALUE ...)).
This is a false positive in classification, not a demonstrated complete
dump failure. The Go prototype deliberately refuses nested headers and
unclassified engines, and marks known cleartext passwords required even
when not masked. Those are policy choices, not capabilities of AST itself.
Prototype is NOT a general-purpose secret sanitizer: unknown literals,
external functions, engine/settings roles, and arbitrary SQL require
separate review and tests before production use.

### Next gate

Live portable Dictionary (including dictGet before/after credential rotation)
and Kafka metadata export/restore on 25.5, 26.8, 26.11:
https://github.com/GChernikov/ModHouse/actions/runs/47847037824
All three jobs passed: six live export/restore cases in total. Dictionary
lookup returned the expected value before and after credential rotation;
Kafka was restored with the changed broker, preserving topic and group.
Kafka test uses loopback addresses and no consumer view; it cannot prove
message delivery. Then move to a Go AST Places/Bind backend behind a narrow
interface and run updated PR19 history/refresh tests with alternate values.
No production package or dependency was modified.
