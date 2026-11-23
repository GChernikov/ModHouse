# Contributing

Thanks for your interest in modhouse. The project is in early development; please open an
issue to discuss a change before sending a large pull request.

## Ground rules

- Behaviour follows the specification in [`docs/spec/`](docs/spec/). A change of
  behaviour changes the spec, and the guides in [`docs/guides/`](docs/guides/) where
  they describe it, in the same pull request. The spec describes behaviour only;
  reasons and history belong in `docs/DESIGN.md`, `docs/ROADMAP.md` and git.
- No vendor specifics in code: conventions of a particular company are configuration.
- Migrations are never generated; modhouse analyses and warns.
- Package boundaries in [`docs/DESIGN.md`](docs/DESIGN.md#dependency-boundaries) are
  enforced by `architecture_test.go`: a new package goes into a layer there, and
  `go test -update .` redraws the diagram of the layers in DESIGN.md.

## Workflow

1. `make lint test` must pass.
2. Code touching ClickHouse has integration tests (build tag `integration`); run them
   against both topologies:
   `make up-single test-integration down-single` and
   `make up-cluster test-integration TOPOLOGY=cluster down-cluster`, or one command per
   environment: `go run ./internal/ci env -topology cluster -version 26.8` (up, the
   suites, down). The partial `ON CLUSTER` test stops a server of the cluster and runs
   alone (`make test-fault TOPOLOGY=cluster`, build tags `integration,fault`; `env`
   runs it after the other integration tests).
3. CLI behaviour has e2e tests in `e2e/` (build tag `e2e`).
4. Unit tests build real module layouts with `t.TempDir()` or `fstest.MapFS`; no mock
   framework.
5. Commit messages: imperative mood, short summary line.

CI jobs are named by check zone (DESIGN.md, "Check zones"): `library: …` check modhouse
against ClickHouse across schemas, `project: shop` runs a project's CI on the example.
Every job of the library calls `go run ./internal/ci` (the environments, the suites,
the matrix of releases; `go run ./internal/ci` lists its commands); the Makefile has
shortcuts to it. A project never needs any of it: its CI is `modhouse check`.

| Job | Guards | When |
|---|---|---|
| `library: lint`, `library: unit` | style, the unit tests (no ClickHouse) | every pull request |
| `library: integration (version, topology)` | everything that touches ClickHouse (`make test-integration`; with it the flow tests of H13a: a backlog in a FileLog stream before a fresh install, its control and the facts of streams and their views, `flow_integration_test.go`), the partial `ON CLUSTER` test on the cluster (`make test-fault`), the CLI (`make test-e2e`, also `examples/shop` on the two-replica cluster: its committed `schema.lock` must match every release); mutation tests take a random seed, logged as `MODHOUSE_TEST_SEED=…` (set it to repeat a run) | every pull request on the releases below, single node and cluster; nightly on the nightly releases |
| `library: corpus (version, topology)` | the foreign schemas of the corpus (`make test-corpus`, docs/research/CORPUS.md): dump, refresh and consistency of each history, its fresh install against the database of its own tool — DDL and the tables each view fires on, then the same generated rows in both (H13b), and consistency from the middle of the history (a random cut in the nightly run, `MODHOUSE_CORPUS_RANDOM_CUT=1`); its own job since H13b, ci-local runs it on `CI_CORPUS` | every pull request on the releases below, single node and cluster; nightly on the nightly releases |
| `library: integration (…, server config …)` | the suite on servers configured unlike the defaults (`SERVER_CONFIG=odd` on 25.5 cluster, `SERVER_CONFIG=eager` on 26.10 single: `docker/odd`, `docker/eager`, DESIGN.md "Support") | every pull request |
| `library: cross-version schema.lock` | `schema.lock` written on every release of `CROSS_VERSIONS` and adopted on every other one (`make test-cross`, build tags `integration,cross`) | every pull request; nightly with the nightly releases |
| `project: shop` | `modhouse check` on `examples/shop` exactly as a project's CI runs it (the cluster of one of its `compose.yml`), then the e2e test of the example (`make ci-project`, `make test-examples`) | every pull request |
| `library: snapshot` | the release build (GoReleaser) | every pull request |

After changing the example, regenerate `schema/` with `modhouse schema refresh` in
`examples/shop`; `modhouse check` and the e2e test compare with
`MODHOUSE_EXAMPLES_BASE_REF` (default `HEAD`).

### Supported ClickHouse versions

| release | why | where |
|---|---|---|
| 26.3 | previous LTS | every pull request |
| 26.8 | current LTS; default of `make up` and of the example | every pull request |
| 26.10 | latest stable (an exact tag, never `latest`) | every pull request |
| 25.5 | oldest supported release, still run in production (unsupported upstream) | every pull request |
| 26.9 | stable, still supported upstream | nightly (`.github/workflows/nightly.yml`) |
| 25.8 | previous LTS, out of upstream support, still common in production | nightly |
| `head` | early warning | nightly, failures do not fail the run |

The rule: the matrix follows ClickHouse's support table
([SECURITY.md](https://github.com/ClickHouse/ClickHouse/blob/master/SECURITY.md)) — on
pull requests the two supported LTS releases, the latest stable and the oldest
supported release; nightly the other supported stable releases, the LTS before them
and `head`. When a stable release comes out it replaces the latest one on pull requests
(the previous one moves to nightly while supported); when an LTS leaves upstream
support it moves to nightly for one more LTS cycle, then out. The list lives in one
place, `internal/ci/matrix.go` (the workflows read it through `go run ./internal/ci
matrix`, ci-local runs it); a change updates `server.Tested` / `server.MinVersion`
(`internal/server/version.go`) with it — `TestTestedIsTheMatrix` fails otherwise — and adds the probes of the new release to
`docs/research/SERVER_FACTS.md`. modhouse refuses a server older than `MinVersion` and
warns on a release not in `Tested`.

`make ci-local` runs the same pipeline locally (Docker required): lint, the unit tests,
then `go run ./internal/ci local`; `make ci-library` and `make ci-project` run one zone
each. The environments of the matrix run in parallel, `CI_JOBS` (default 8; lower it on
a small machine) at a time, each with its own compose project and ports, plus the
server-config environments (`CI_CONFIGS`, default `odd:25.5:cluster
eager:26.10:single`; empty skips them), the corpus (`CI_CORPUS`, default 26.3 and 26.10
on both topologies; empty skips it), the examples (`CI_EXAMPLES=0` skips them) and
test-cross (`CI_CROSS=0`); every variable is also a flag of `local`. Their logs are in
`.ci-local/`. The longest environments start
first (the corpus, then the clusters), so that none is left running alone at the end, and
clusters alternate with single servers: four clusters at once overload a laptop. The ports
of ci-local start at offset 10, so `make up` can run beside it. Narrow the matrix while debugging with
`CI_VERSIONS` and `CI_TOPOLOGIES` (the nightly matrix: `CI_VERSIONS="25.8 26.9 head"`; e.g. `make ci-local CI_VERSIONS=26.10
CI_TOPOLOGIES=single`) and run the full matrix before committing. Integration tests run
with `t.Parallel()`: each test uses its own database; the test cluster allows 8
concurrent `ON CLUSTER` queries per host (`distributed_ddl.pool_size`).

## License

By contributing you agree that your contributions are licensed under the
[Apache License 2.0](LICENSE).
