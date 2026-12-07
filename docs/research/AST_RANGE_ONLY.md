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
