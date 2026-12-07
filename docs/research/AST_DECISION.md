# Decision record: official ClickHouse AST for ModHouse refresh

Status: research only; recommendation is **do not merge the embedded parser
architecture into the initial release**. No main or PR19 changes.

## Verified evidence

- Official ClickHouse WASM runs in Go/wazero without CGO after conversion from
  legacy exception handling to exnref (47843783441). Patched source-range
  parser is pinned to upstream 79416bcb2e7ae36b59adf4679b96586e99966462.
- Original corpus: 1109 statements; 1067 strict round trips, 32 spelling-only
  differences with identical reparsed AST, 9 is_operator flag differences,
  1 unsupported inline INSERT. This is syntactic, not execution equivalence.
- Patched parser supplies exact original byte ranges for settings, TTL,
  literal engine arguments and top-level dictionary source values;
  10/10 focused cases and 2/2 upstream tests (47857556999).
- Standalone portable dictionary credential rotation and Kafka metadata
  restore passed on 25.5/26.8/26.11 (47847037824); Kafka delivery not tested.
- Full unit + selected 78-case refresh matrix green after architecture
  layer fix (47864313064). 234 cases across three versions.
- Replacing EXPLAIN AST locally is possible but only removes a small
  component: keep the canonical lexical guard, hidden-value matching and
  environment normalization. AST flags are compared strictly.
- Full integration first exposed six failures that targeted regressions
  missed. Qualified database template was substituted with a numeric marker.
  Identifier marker fix 49b9d31: full integration green on 26.8 and 26.11,
  on 25.5 only TestUnknownCreateKind remained red (47868217310). The
  legacy LIVE VIEW syntax is absent from newer parser grammar.
- A conservative compatibility change accepts unsupported single-statement
  SQL without string delimiters, escape, template or URL syntax; otherwise
  formatter refuses and display hides the unverified SQL. It is not a
  general secret scanner. Follow-up 9f6da23, run 47869051527 pending at writing.

## Measured cost

Formatted non-test Go lines under internal/ and cmd/:
PR19 30,443; single-path 31,108; local AST comparison 31,098;
no-legacy-places with qualified identifier fix 30,831 (+388 / +1.27%).
The last measured build is stripped Linux amd64, 18,301,090 bytes
versus earlier baseline 13,914,274 bytes (+4,386,816 bytes / +31.5%);
not a same-commit release binary benchmark. The C++ patch, workflows,
tests, release packaging and dependency maintenance are excluded from LOC.

Relevant file groups, PR19 -> experimental code:
- bind.go + bind_spans.go: 131 -> 193 (+62).
- history.go + history_ast.go: 517 -> 657 (+140).
- places.go + places_ast.go: 403 -> 346 (-57).
- roles.go: 230 -> 148 (-82).
- canonical.go + canonical_ast.go: 591 -> 589 (-2).
- runtime.go: 0 -> 144.
- inspect_ast.go: 0 -> 79.
- placement adapter: 0 -> 38.
Remaining deltas in engine, portable, lint, and CI account for the total.

## Why this is not a simplification yet

ClickHouse can parse *a concrete SQL statement* and report its syntax.
ModHouse needs to preserve SQL with its own templates, resolve history and
no-op operations, track last writers and object lifecycle, manage
environment-dependent values, and validate equivalence on a real server.
The embedded parser removes some grammar work but does not remove those
responsibilities. The source-range adapter adds mapping and proof work.
New grammar can refuse syntax accepted by older supported servers.
Missing AST serialization is also distinct from a syntax error.

## Final bounded validation

Branch research/ast-validation, from 9f6da23. Workflow ast-final-validation:
26.3 single and cluster corpus; 26.10 cluster and replicated integration.
Pinned original and converted WASM hashes checked before build. Existing
repository suites invoked, no selected parameter-test regex. These jobs
are an additional sample, not the full release matrix. Security, e2e,
race, fault, cross-version and all server configurations remain separate
production gates. Results pending at writing.

## Suggested path

1. Release the PR19 approach only after its own review and release gates.
   It is smaller, uses no private patched parser and already validates
   supported schemas on the real server. This record does not establish
   that PR19 is free of known provenance or classification bugs.
2. Keep the official unmodified WASM as a potential offline research/
   independent test oracle; compare it with the target server grammar.
   Do not bundle it merely to replace two occasional EXPLAIN AST requests.
3. Consider upstream source mapping as an independent contribution. The
   prototype stores ranges in IAST and ASTSetQuery; that adds per-node
   overhead even outside mapping calls and exposes ModHouse-specific
   addresses. For an upstream proposal use opt-in mapping, generic
   AST paths/occurrence IDs, byte offsets, explicit unavailable/synthetic
   nodes and no provenance persistence. Settings need mapping before
   temporary AST values are converted to Field. Test duplicate occurrences,
   nested expressions, parser rollback, UTF-8, whitespace, and cloning.
   No claim of upstream acceptance, and no upstream PR submitted.
4. Reconsider production adoption only if an official stable source
   mapping contract exists, supported grammar differences are addressed,
   and the end-to-end approach demonstrably reduces maintenance risk.
   No more parallel experimental implementations solely to reduce LOC.
