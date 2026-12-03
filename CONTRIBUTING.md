# Contributing

Thanks for your interest in ModHouse. The project is in early development; please open an
issue to discuss a change before sending a large pull request.

## Ground rules

- Behaviour follows the specification in [`docs/spec/`](docs/spec/). A change of
  behaviour changes the spec, and the guides in [`docs/guides/`](docs/guides/) where
  they describe it, in the same pull request. The spec describes behaviour only;
  reasons and history belong in `docs/DESIGN.md`, `docs/ROADMAP.md` and git. A change
  of a command changes its card in `docs/spec/CLI.md` too: what it changes, what it
  needs and its flags (a test checks the overview and the examples, not these lines).
- No vendor specifics in code: conventions of a particular company are configuration.
- Migrations are never generated; ModHouse analyses and warns.
- The product is **ModHouse** in prose (pages, headings, descriptions); `modhouse` stays
  for the wordmark, the binary, commands, file names, paths, URLs and configuration.
- Package boundaries in [`docs/DESIGN.md`](docs/DESIGN.md#dependency-boundaries) are
  enforced by `architecture_test.go`: a new package goes into a layer there, and
  `go test -update .` redraws the diagram of the layers in DESIGN.md.

## Workflow

Run `make security` to verify Go modules, check the CLI for known vulnerabilities,
scan Git history for secrets, and validate the Actions workflow files. CI repeats
these checks on changes, nightly, and before publishing a tag.

1. `make lint test` must pass. The groups of the CI also build the documentation site,
   which needs [uv](https://docs.astral.sh/uv/) (`uvx`).
2. Code touching ClickHouse has integration tests (build tag `integration`).
   - Run them against the single and the cluster topology:
     `make up-single test-integration down-single` and
     `make up-cluster test-integration TOPOLOGY=cluster down-cluster`, or one command per
     environment: `go run ./internal/ci env -topology cluster -version 26.8` (up, the
     suites, down).
   - The fault tests stop or pause servers and run alone
     (`make test-fault TOPOLOGY=cluster`; `env` runs them after the other integration
     tests): the partial `ON CLUSTER` test (build tags `integration,fault`) and the faults
     of a run of the binary, `TestFaults` (build tags `e2e,fault`: a signal, Keeper or a
     server paused, the lock taken over from a frozen run, a statement killed, the server
     restarted). A single server runs the faults of its lock (`make test-fault`): those of
     Keeper and replicas skip.
   - The replicated topology (a `Replicated` database, CONFIG.md "Replicated mode") runs
     its own tests only: `TestReplicated…` and the fault test `TestReplicaDown`
     (`go run ./internal/ci env -topology replicated -version 26.10`).
3. CLI behaviour has e2e tests in `e2e/` (build tag `e2e`).
   - Scripts in `e2e/testdata/*.txtar` (testscript: the commands, the files of the project
     and the expected output in one file; its own commands are listed in
     `script_e2e_test.go`); `go test -tags e2e ./e2e/ -run TestScripts -args -update`
     rewrites the expected output of `cmp`. Faults that need control of the server or the
     cluster stay Go tests.
   - The JSON document is a contract: `internal/cli/testdata/document.golden` lists its
     paths and types from the Go types (`TestDocumentShape`;
     `go test ./internal/cli -run TestDocumentShape -update` after a change, which is an
     addition or increments `format_version`), and `TestCommands` runs every command with
     every outcome against it; a new command is added to the tables of both.
   - `TestSecrets` runs the commands with a marker value as the password and as a
     variable, on success and the failure paths, and requires it in no output, report,
     written file or state table.
   - The examples of the rules in `docs/spec/RULES.md` run as such scripts too
     (`TestRuleExamples`, `e2e/examples_e2e_test.go`): a txtar block per rule, its
     terminal session compared with what the binary prints; a changed message fails it and
     prints the actual output, the example is updated by hand.
   - The examples have their e2e tests next to them, in `examples/*_e2e_test.go` (build
     tag `e2e`): the suite e2e runs them with `e2e/`, `make test-examples` on the
     ClickHouse of each example.
4. Unit tests build real module layouts with `t.TempDir()` or `fstest.MapFS`; no mock
   framework.
5. Commit messages: imperative mood, short summary line.

CI jobs are named by check zone (DESIGN.md, "Check zones"): `library: …` check ModHouse
against ClickHouse across schemas, `project: examples` runs a project's CI on the examples.
Every job of the library calls `go run ./internal/ci` (the environments, the suites,
the matrix of releases; `go run ./internal/ci` lists its commands); the Makefile has
shortcuts to it. A project never needs any of it: its CI is `modhouse check`.

| Job | Guards | When |
|---|---|---|
| `library: lint`, `library: unit` | style, dead code (`go run ./internal/ci deadcode`: a function nothing calls, not even a test), the unit tests (no ClickHouse) | every pull request |
| `library: integration (version, topology)` | everything that touches ClickHouse (`make test-integration`; with it the flow tests of H13a: a backlog in a FileLog stream before a fresh install, its control and the facts of streams and their views, `flow_integration_test.go`), the fault tests (`make test-fault`: the partial `ON CLUSTER` test and `TestFaults` on the cluster, the faults of the lock on a single server), the CLI (`make test-e2e`, also `examples/shop` on the two-replica cluster: its committed `schema.lock` must match every release); mutation tests take a random seed, logged as `MODHOUSE_TEST_SEED=…` (set it to repeat a run) | a pull request: 25.5 single, 26.10 cluster, 26.10 replicated; nightly: every release, single node and cluster, and replicated on 25.5, 26.3 and 26.10 |
| `library: corpus (version, topology)` | the foreign schemas of the corpus (`make test-corpus`, docs/research/CORPUS.md): dump, refresh and consistency of each history, its fresh install against the database of its own tool — DDL and the tables each view fires on, then the same generated rows in both (H13b), and consistency from the middle of the history (a random cut in the nightly run, `MODHOUSE_CORPUS_RANDOM_CUT=1`); its own job since H13b | a pull request: 26.10, single node and cluster; nightly: every release, single node and cluster, and GitLab on 26.3 replicated |
| `library: integration (…, server config …)` | the suite on servers configured unlike the defaults (`SERVER_CONFIG=odd` on 25.5 cluster, `SERVER_CONFIG=eager` on 26.10 single: `docker/odd`, `docker/eager`, DESIGN.md "Support") | every pull request; nightly |
| `library: cross-version schema.lock` | `schema.lock` written on every release of `CROSS_VERSIONS` and adopted on every other one (`make test-cross`, build tags `integration,cross`) | every pull request; nightly with the nightly releases |
| `library: fuzz` | the fuzz tests (`go run ./internal/ci fuzz`: each `Fuzz…` test 30 s with one worker; the lexer, the sections of a migration, the scan of references, the redaction of secrets, the config and the password of a DSN); `go test` runs their seeds and the inputs in `testdata/fuzz` everywhere, a failing input found here is committed there. Minimization is off: an input is written as found (minimize it by hand, or with `go test -fuzz` of that test), and a failure without an input is a target that hangs | the group full: nightly, `make ci-full` |
| `project: examples` | `modhouse check` on `examples/shop` and `examples/starter` exactly as a project's CI runs it (the ClickHouse of each `compose.yml`: a cluster of one, one server), then the e2e tests of the examples: the walkthrough of the starter's README, the whole history of the shop rolled back and installed again (`make ci-project`, `make test-examples`) | every pull request; nightly |
| `library: snapshot` | the release build (GoReleaser) | every pull request |
| `docs: site` | the documentation site from `docs/` (`zensical.toml`, Zensical pinned in `internal/ci/site.go`, run by `uvx`; the landing, the header and the stylesheets of the design in `theme/`): a broken link or anchor fails; the pages are kept as the artifact `site` (`make site`; `make site SERVE=1` serves it on localhost:8000) | every pull request |

After changing the example, regenerate `schema/` with `modhouse schema refresh` in
`examples/shop`; `modhouse check` and the e2e test compare with
`MODHOUSE_EXAMPLES_BASE_REF` (default `HEAD`).

The migrations of an example are templates with no installation behind them, so its
history may be rewritten while the example is improved (a real project never edits an
applied migration: `install` refuses it). When a migration of an example that the base
has is changed, removed or renamed, `project: examples` and the suite e2e compare that
example with `HEAD` instead and say so in their log; the e2e test of the shop proves the
rewritten history by rolling it back and installing it again.

### Supported ClickHouse versions

The tested releases are listed in
[docs/spec/VERSIONS.md](docs/spec/VERSIONS.md), with the CI group that runs each.


The rule: the matrix follows ClickHouse's support table
([SECURITY.md](https://github.com/ClickHouse/ClickHouse/blob/master/SECURITY.md)).

- The main releases (group `full`) are the two supported LTS releases, the latest stable
  and the oldest supported release.
- Nightly adds the other supported stable releases, the LTS before them and `head`.
- When a stable release comes out, it replaces the latest main one; the previous one moves
  to nightly while supported.
- When an LTS leaves upstream support, it moves to nightly for one more LTS cycle, then
  out.

The list lives in one place, `internal/ci/matrix.go` (the workflows read it through
`go run ./internal/ci matrix`, `local` runs it); a change updates `server.Tested` /
`server.MinVersion` (`internal/server/version.go`) with it — `TestTestedIsTheMatrix` fails
otherwise — and adds the probes of the new release to `docs/research/SERVER_FACTS.md`.
ModHouse refuses a server older than `MinVersion` and warns on a release not in `Tested`.

### The cluster of two shards

The cluster topology is one shard of two replicas (`docker/cluster`), except on the
releases of `shardedVersions` (`internal/ci/matrix.go`, now 26.10): there it is two shards
of two replicas (`docker/shards`, servers ch1–ch4, `MODHOUSE_TEST_SHARDS=2`), so that
`Distributed` tables and `replicas: one` / `one_per_shard` run where shards differ.
`make up TOPOLOGY=cluster CH_VERSION=26.10` starts it too. Tests read the shape from
`chtest.Env` (`Shards`, `Replicas()`); `@replicated(NAME)` keeps a table per shard.
The replicated topology is always two shards of two replicas, database `modhouse`
created again with engine `Replicated` once the servers answer; the DSNs of every
replica are in `MODHOUSE_TEST_REPLICA_DSNS` (`chtest.Env.ReplicaDSN`).

### Groups of the CI

| Group | When | What |
|---|---|---|
| `make ci-commit` | before a commit; the workflow of a pull request | lint, unit, the site, 25.5 single, 26.10 cluster, 26.10 replicated, the server configs (`odd` on 25.5 cluster, `eager` on 26.10 single), the corpus on 26.10 on both topologies, the example, cross-version |
| `make ci-full` | at the end of a stage, before a release | the site, every main release on both topologies, replicated on 25.5, 26.3 and 26.10, the server configs, the corpus on 26.3 and 26.10 on both topologies and on 26.3 replicated, the example, cross-version, fuzz |

The nightly workflow runs `full` with the nightly releases and the corpus on every
release. A change of documentation only needs `go test .`. The groups live in
`internal/ci/matrix.go`; `go run ./internal/ci local -group NAME` runs one, and the
workflows read theirs through `go run ./internal/ci matrix -group NAME`. The integration
suite takes `-race` in one environment of a group (26.10 cluster, or the first
environment of a narrowed run): races are in the Go code, not in the release.

Environments run in parallel, `CI_JOBS` (default 8; lower it on a small machine) at a
time, each with its own compose project and ports, logs in `.ci-local/`. The longest start
first, and clusters alternate with single servers: four clusters at once overload a
laptop. The ports start at offset 10, so `make up` can run beside a group.

Narrow a group while debugging: `CI_VERSIONS` and `CI_TOPOLOGIES` (e.g.
`make ci-commit CI_VERSIONS=26.10 CI_TOPOLOGIES=single`; the nightly releases:
`CI_VERSIONS="25.8 26.9 head"`), `CI_CONFIGS` and `CI_CORPUS` (an empty value skips them),
`CI_EXAMPLES=0`, `CI_CROSS=0`; every variable is also a flag of `local`.

Integration tests run with `t.Parallel()`: each test uses its own database; the test
cluster allows 8 concurrent `ON CLUSTER` queries per host (`distributed_ddl.pool_size`).

## GitHub repository setup

After the first push of `main`, confirm that the CI workflow succeeds on GitHub.
Where available, require pull requests and the **CI passed** status on `main`
and block force pushes. This status includes the Security workflow, the
ClickHouse test matrices, the examples, the site and the snapshot build. Enable
[private vulnerability reporting](https://docs.github.com/en/code-security/how-tos/report-and-fix-vulnerabilities/configure-vulnerability-reporting/configure-for-a-repository)
so that the link in [SECURITY.md](SECURITY.md) works.

Run **Nightly** on `main` after the first push if you want the coverage badge to
populate before the scheduled run. It shows the last percentage measured by
`make cover` with ClickHouse 26.8 on single and cluster. The workflow writes it to
`coverage-clickhouse.json` on the branch `badges` (one commit, replaced every night),
which the badge reads through shields.io; newer commits of `main` keep the last value.

## Publishing a release

Push the release tag after the full CI suite and the adoption rehearsal pass.
The release workflow runs Security, uploads the archives as a draft, attests
the archives and checksums on the public repository, then publishes the draft.
If attestation fails, rerun the workflow to finish the draft before publishing it.

To verify a downloaded public release archive, run
`gh attestation verify PATH_TO_ARCHIVE --repo gchernikov/modhouse`. The release
also includes `checksums.txt` and the third-party notices.

## License

Release archives include the licenses and notices of their dependencies in
[THIRD_PARTY_LICENSES.txt](THIRD_PARTY_LICENSES.txt). Update that file when the Go
toolchain, dependency versions, or release targets change.

By contributing you agree that your contributions are licensed under the
[Apache License 2.0](LICENSE).
