# AST integration experiment on PR #19

Base: 3e5ae8c9dda88621a0a1f97053da4cf1838579e0.
The original PR and main are not changed. The previously validated parser
(exnref SHA256 c58d221c8e23b97d8720d30be87d0bf682e8fab47d10ec4026888a118428c36e)
is obtained from the research workflow artifacts and embedded only in the
astresearch build. The CI adds the pinned wazero v1.12.0 dependency locally.

## A/B scope

Same TestRefreshParams and TestRefreshKeepsSchemaPlaceholders, same repository
environment (26.8 single), same code outside Bind. Legacy uses the existing
source splice. Render uses AST slots, rejects absent/duplicate addresses,
respects whole-value masks, and checks AST stability before and after mutation.
There is no fallback to legacy. Both variants retain the existing placeholder
grammar and LockEntry's server canonicalization. History and Places remain
unchanged; this is intentionally not an end-to-end replacement of the lexer.

CI: https://github.com/GChernikov/ModHouse/actions/runs/47848526334

## Evaluation

- Compare test outcomes (including expected refusals) and alternate-value
  schema/lock equivalence. The tests already verify repeated refresh and
  byte-identical files on the second run.
- Compare size of stripped normal vs astresearch CLI binaries on the same runner.
- Count implementation lines only after gofmt and deletion of genuinely
  obsolete code; at this stage the prototype adds source code rather than
  removing it.
- Investigate failure classes rather than reproducing the existing parser's bugs.
  Whole-tree rendering can alter formatting, quoted identifiers, and operator
  spelling even if the resulting AST is equivalent. An existing placeholder
  in an identifier or an unsupported server AST is not yet handled.
- For a later step, compare a span-based design (if official parser can expose
  reliable offsets) against whole-AST rendering. It must preserve the exact
  original template text, including quoted/escaped placeholders, command order
  and file bytes. AST values alone cannot recover source spelling or DDL
  execution semantics.

## Boundaries

The experimental runtime serializes calls around a single WASM result buffer.
It does not yet have cancellation/timeouts, pool sizing, resource lifecycle or
cross-platform CI. No production dependency change or release is proposed.
The AST API's unsupported Field CustomType and inline INSERT cases remain
known upstream issues. The runtime artifact is pinned by checksum but CI
artifact retention is not a release distribution strategy.

## First integration results

Run 47848526334: legacy 78/78 TestRefreshParams subtests; render 77/78.
TestRefreshKeepsSchemaPlaceholders passed in both jobs. The sole render
failure was the author-spelling assertion in
alter_ttl:a_rename_of_its_column,_the_TTL_written_again:
`d2 + INTERVAL ${N} DAY` became `d2 + toIntervalDay(${N})`.
The prior schema and lock checks in that test succeeded. No test is relaxed.

Stripped Linux amd64 CLI: baseline 13,914,274 bytes, AST 18,296,994 bytes
(+4,382,720 bytes, +31.5%). This is measured total binary overhead, not
just the WASM payload.

Follow-up 2cc893d: replace whole AST slot with a unique temporary literal,
render, splice the original author text at the unique marker, and verify the
reparsed marked SQL equals the independently constructed intended AST.
The marker is only used in parser/formatter output; never executed. This
preserves the binding's full source spelling without needing parser offsets.
It does not preserve all unrelated source formatting or replace History.
Run 47850009744 validates the unchanged tests; results pending at writing.

## Whole-slot Bind result

Run https://github.com/GChernikov/ModHouse/actions/runs/47850009744
passed 78/78 parameter regression cases in both legacy and render modes,
plus TestRefreshKeepsSchemaPlaceholders in both. The original TTL text is
preserved. This is still only 26.8 single topology, not the full CI matrix.

## History write extraction experiment

The astresearch build can now enable MODHOUSE_AST_HISTORY=1 alongside
MODHOUSE_AST_BIND=render. AST extracts settings/engine/source writes,
ordered RESET SETTING, REMOVE TTL and RENAME COLUMN events. Scalar template
tokens are temporarily marked to recover their exact author text. TTL uses
the original lexical range verified independently against the AST; no claim
that the lexer can be deleted. The existing object lifecycle state machine,
command classification, placement lint and import-loss checks are retained.
Unsupported AST input aborts refresh via Trace.Err; no fallback.

Run 47851337316: legacy and render jobs passed, including the nine new
direct TestASTHistoryWrites fixtures. Full AST history mode failed two
existing unit tests (TestHistory and TestHistoryPlaces) with parser refusal
on compound ALTER input. Existing tests now explicitly report Trace.Err
rather than dereference partial history. The CI test stages are split so
the real server regression runs even when AST compatibility tests fail;
unit failures still fail the job. Parser diagnostics enabled for synthetic
unit tests only. One intermediate workflow edit was invalid YAML due to
JS replacement expansion of a regex end anchor and was corrected.

Latest run: https://github.com/GChernikov/ModHouse/actions/runs/47851713242
Results pending at writing. Do not accept generic parser failure in place of
the specifically intended provenance refusal without investigating it.

No source reduction measured yet. The experiment adds code and retains
lexical range discovery for TTL and other consumers of Places; production
adoption depends on making source mapping and failure handling simpler
than the original code rather than layering two complete parsers.
