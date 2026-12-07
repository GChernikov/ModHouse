# Single source-range backend experiment

Base: research/ast-spans 90a4b1aea4932c64d4f2cd059559662b2d2bba42.
The earlier hybrid SETTINGS/TTL backend passed 78/78 parameter regressions and
the exact-byte/duplicate tests (run 47857341628).

This branch removes the experimental whole-tree rendering Bind implementation.
Both experimental History and Bind now consume sqlfile.ASTPlaces: a shared
policy adapter associating eligible AST occurrences with source ranges. It
requires a range per eligible occurrence, checks overlap, and preserves
repeated occurrences. History maps rewritten SQL offsets back to source
bytes. Bind splices ranges and checks the reparsed AST against independently
modified nodes; it never retries using the old renderer.

Legacy Places, legacy Bind and History are retained for the ordinary build
and A/B baseline. Lint, redaction and portable classification still have
lexical consumers; replacing those requires explicit error propagation,
not treating parse failures as absence of parameters. ON CLUSTER and
identifiers are not supplied by the experimental range API.

Selected experimental implementation physical lines, before gofmt:
hybrid (runtime 106 + history 202 + render Bind 136 + span Bind 59) = 503.
range-only (runtime 106 + history 121 + shared adapter 99 + Bind 59) = 385.
Difference -118 (-23.5%); excludes tests, legacy files, and upstream patch.
This is a reduction of research duplication, NOT a reduction versus PR19.
CI measures gofmt line counts including the retained core baseline files.

Expanded source mapping build: https://github.com/GChernikov/ModHouse/actions/runs/47857556999
Range-only integration: https://github.com/GChernikov/ModHouse/actions/runs/47858985420
The latter waits for a successful former run in CI (bounded timeout);
neither expanded parser support nor range-only parity was confirmed at writing.
Tests add same-valued engine and dictionary arguments and exact untouched bytes.
No production branch or upstream repository was modified.

## Verified range-only and checked consumers

Expanded parser run 47857556999: 10/10 targeted source-range fixtures and
2/2 upstream tests. Engine argument and top-level dictionary value ranges
work, including same-valued literals and nested HTTP HEADERS separation.

Range-only run 47858985420: 78/78 refresh cases, single 26.8, unit tests passed.
Formatted LOC for selected core files: PR19 1051, hybrid 1951, range-only
1705. This measures retained legacy plus research implementation and not a
production deletion. Reduction versus hybrid is 246, increase versus PR19
654.

Run 47859813010: 78/78 refresh cases plus existing TestPortableDump,
TestURLQueryCompared, TestLockErrorHidesValues and
TestRefreshKeepsSchemaPlaceholders passed. TestPortableDumpHiddenViewArg
skipped on 26.8 because that server shows the argument. Portable inspection
uses the same checked AST source mapping and preserves existing classification
policy, refuses nested SOURCE (rather than misidentifying headers or claiming
to sanitize them), and propagates errors before writing files. Redaction
remains the original implementation. LOC including portable files:
PR19 1259, hybrid 2159, range-only with portable 2040.

Added checked lint and refresh preflight mode using the same adapter and
original source. Lexical command scope and ON CLUSTER detection retained.
On AST refusal, pending relevant placeholders are rejected with a diagnostic,
never treated as absent. New targeted tests and a 25.5/26.8/26.11 matrix
were committed; not yet verified. Existing provenance.lost and URL masking
still use legacy Places. A complete deletion has not been demonstrated.

Decision gate: measure a single-path implementation, including parser
distribution/patch maintenance, not just the core algorithm. Do not ship a
custom parser fork by default. A green single topology does not prove all
cluster/replicated behavior.
