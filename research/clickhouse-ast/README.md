# ClickHouse AST research (not production)

Base: main 8fb7c27; comparison oracle PR #19 a8c9f77.
Pin the official ClickHouse master parser CI artifact to 79416bcb2e7ae36b59adf4679b96586e99966462.
The Node harness is a control for WASM ABI/coverage, not proof of embedded Go runtime compatibility.
The corpus exporter reuses the prepared, pinned TestCorpus migrations without executing them.

Run from repository root:
```sh
curl -fL --retry 3 -o /tmp/parser.wasm https://clickhouse-builds.s3.amazonaws.com/REFs/master/79416bcb2e7ae36b59adf4679b96586e99966462/build_wasm_parser/parser.wasm
MODHOUSE_AST_CORPUS_JSONL=/tmp/mh-corpus.jsonl go test -tags integration,corpus,astresearch ./internal/engine -run '^TestExportASTResearchCorpus$' -count=1 -timeout=20m
node research/clickhouse-ast/probe.mjs /tmp/parser.wasm /tmp/mh-corpus.jsonl /tmp/ast-report.json
```

Use Node 24+ with JSON.rawJSON; preserve integers exactly. Do not run against private DDL.
The JSON report distinguishes parser refusal, missing AST, formatter failure, formatting differences,
AST stability, and focused address matches. AST equality is a conservative diagnostic, not an execution proof.

Next gates:
- validate extracted addresses against the full PR #19 Places oracle (including placeholders, @on,
  duplicate slots, mixed query settings, aliases, dictionary SOURCE).
- add mutation tests (Bind/portable dump) and the updated PR #19 migration regression suite;
  compare fresh install vs upgrade on 25.5, 26.3, 26.8, 26.10 and 26.11 with multiple values.
- investigate CustomType/FieldFromAST loss in JSON roundtrip; use synthetic SQL markers only for parsing,
  never infer provenance by comparing concrete values.
- Go runtime: test upstream WASM exception/stack handling; compare native Go embedding vs subprocess.
  Do not add a runtime dependency until compatibility, size and timing are measured.
- do not change production code, format of schema.lock, or minimum supported server version before these gates.
