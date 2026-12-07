# Source-range integration experiment

Base: research/ast-pr19 4c2acb992753557e41b1042a95f3bdbf269bd22f.
Both original AST History and Bind are green on the 26.8 single-topology
78-case regression suite after correcting two SQL-invalid unit fixtures:
https://github.com/GChernikov/ModHouse/actions/runs/47852982773

The first patched parser built successfully; upstream tests 2/2 and source
range fixtures 6/6 passed: https://github.com/GChernikov/ModHouse/actions/runs/47852765477

## Integration scope

MODHOUSE_AST_SPANS=1 activates an explicitly hybrid backend.
History uses exact source ranges for SETTINGS and TTL, translating byte
offsets from marked SQL back to the original script and rejecting boundaries
inside synthetic tokens. It retains existing marker-based scalar extraction
for engine/dictionary arguments. Bind directly splices source ranges for
objects whose bindings are all SETTINGS/TTL, verifies the resulting marked
SQL matches the independently intended AST, and retains the existing AST
render backend for other address classes. No retry or fallback on a failed
span operation. Existing lexical Places, lint and lifecycle handling remain.
The exact-byte preservation unit test and duplicate setting refusal are
included in https://github.com/GChernikov/ModHouse/actions/runs/47857341628
(in progress at writing).

## Expanded sidecar

The new patched parser build adds all literal engine positional arguments
and top-level dictionary source literals, including arguments that are not
parameterizable under ModHouse policy. The Go policy must filter them.
Nested SOURCE pairs are not promoted to top-level keys.
https://github.com/GChernikov/ModHouse/actions/runs/47857556999
Compilation/fixtures pending. ON CLUSTER/identifier source mapping is not
implemented. No stable upstream API is assumed.

## Cost and decision

Current source sizes (non-gofmt physical lines): runtime.go 106,
history_ast.go 202, bind_ast.go 136, bind_spans.go 59, places.go 403.
This is additive research code, NOT evidence of net savings. Next compare
a range-only implementation without the parallel render/history paths,
retain only necessary template lexing, policy and state machine.
Measure formatted non-test lines and full regression outcomes, and report
any retained lexical consumers. The experimental upstream patch is not
a proposal to ship a fork: an upstream-quality design must use generic
node/occurrence paths and avoid adding unconditional per-node overhead.
