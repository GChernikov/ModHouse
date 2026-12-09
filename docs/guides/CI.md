# CI

ModHouse runs in two places of a pipeline: on every pull request, where `modhouse check`
proves the change on a disposable ClickHouse, and in the deployment of each environment,
where `modhouse install` applies it. Both are one binary and plain commands, so they fit
any CI; the files below are from
[`examples/starter`](https://github.com/gchernikov/modhouse/tree/main/examples/starter),
which the CI of ModHouse itself runs.

## The pull request

```bash
modhouse check --base-ref "$BASE"      # --skip-tag external when no broker is available
```

`$BASE` is the commit the pull request is based on, so the CI needs the history of git
(a full clone). Locally the commands take the base from `base_ref` of `modhouse.yaml`
(`base_ref: main`) and need no flag ([CLI](../spec/CLI.md#base-revision)); in CI the
flag passes the exact commit. `check` runs, in order, and stops at the first step that does not pass:

1. **lint**: the rules, on the files and `schema.lock`, compared with the base;
2. **consistency**: the base schema plus the new migrations equals `schema/` of the
   branch, and the tests of the new migrations pass on that upgrade path;
3. **install**: a fresh install of the branch into a scratch database, as production
   gets it (plan, state tables, lock, verify);
4. **test**: smoke, contracts, scenarios, the dependencies between modules, and the
   consumer contracts.

It needs a ClickHouse it may create scratch databases on (`test_environment: true`),
best with the topology and the release of production (a
[cluster of one](CONFIGURATION.md#cluster-of-one) for a cluster project). Exit 2 means
the project has problems (violations, failed cases, inconsistencies), exit 1 that a step
could not run, e.g. a migration the server refuses; an error of the server with a known
code comes with a `hint:` line. Before an upgrade of ClickHouse, run it on the target
release too: newer releases refuse some statements older ones accepted.

The steps are also commands of their own, for a pipeline that wants them apart:

```bash
modhouse lint --base-ref "$BASE"
modhouse check consistency --base-ref "$BASE"
modhouse install    # into the database of MODHOUSE_DSN: a disposable one of the CI
modhouse test       # scenarios truncate its tables
```

Unlike `check`, which works in scratch databases of its own, `install` and `test` here
act on the database of the DSN: in this pipeline it must be a dedicated, disposable
database of the CI, never an environment. The checks before a deployment, below, are
the ones that only read.

### GitHub Actions

ClickHouse from the project's `compose.yml`; the findings appear on the lines of the pull
request. [`.github/workflows/schema.yml`](https://github.com/gchernikov/modhouse/blob/main/examples/starter/.github/workflows/schema.yml):

```yaml
--8<-- "examples/starter/.github/workflows/schema.yml"
```

### GitLab CI

ClickHouse as a service; the findings appear in the merge request as Code Quality.
[`.gitlab-ci.yml`](https://github.com/gchernikov/modhouse/blob/main/examples/starter/.gitlab-ci.yml):

```yaml
--8<-- "examples/starter/.gitlab-ci.yml"
```

The `modhouse.yaml` of the starter takes everything that differs between environments
from the environment: `MODHOUSE_DSN`, `test_environment: "${MODHOUSE_TEST_ENVIRONMENT}"`,
the HTTP endpoint of the scenarios. In a subfolder of a repository, `--arg dir` of the CI
files is the path of `modules/` from the root of the repository.

### Using a released container image

The container image is available from the first tagged release. On a Linux
GitHub Actions runner, with a disposable ClickHouse reachable on the host and
the checkout's full Git history, replace the `go install` and check steps with
the following invocation (pin the released version in your own pipeline):

```bash
docker run --rm --network host --user "$(id -u):$(id -g)" \
  -e MODHOUSE_DSN -e CLICKHOUSE_HTTP_URL -e MODHOUSE_TEST_ENVIRONMENT \
  -v "$PWD:/workspace" \
  ghcr.io/gchernikov/modhouse:v0.1.0 \
  check --base-ref "$BASE" --report json=modhouse.json
```

`modhouse.json` is written to the checkout and can be processed by the existing
annotation step. In a GitLab job using the image directly, set
`entrypoint: [""]` and make sure the runner user can access the checkout; use
the ClickHouse service hostname for the connection. The image contains the
CLI and Git, not extra CI reporting utilities such as jq. Install or run those
separately if needed. See [container usage](../GET_STARTED.md#container-image)
for mounts, ownership and network configuration.

### Findings on the lines of a change

ModHouse writes text and a JSON document ([Output](../spec/OUTPUT.md#output)); `--report json=PATH` writes
the document on a failure too. Its `messages` carry the level, code, file and line of
every finding, which `jq` turns into the formats a CI shows on the lines of a change:
[`ci/codequality.jq`](https://github.com/gchernikov/modhouse/blob/main/examples/starter/ci/codequality.jq)
(GitLab Code Quality) and
[`ci/annotations.jq`](https://github.com/gchernikov/modhouse/blob/main/examples/starter/ci/annotations.jq)
(GitHub annotations). Their `$dir` is `modules_dir` from the root of the repository: the
`file` of a message is relative to `modules_dir`.

- A finding without a file (a difference of `check consistency`, of `verify`, the final
  error) is no Code Quality entry and an annotation without a line; all of them stay in
  the log and the document.
- The fingerprint has the line: two equal findings in one file stay two, and a finding
  whose line moved counts as new.
- GitHub shows a limited number of annotations per step and job; the rest are in the
  log.
- Results of tests stay in the log and the document: there is no JUnit report.

## Before a deployment

Against the target environment, read-only (no `test_environment` needed):

```bash
modhouse plan                 # what install will do; plan --adopt for a database ModHouse does not manage yet
modhouse verify               # every object of schema/ is there, on every replica
modhouse test --no-scenarios  # smoke, contracts, module dependencies; no data touched
```

## The deployment

The deployment job of each environment runs one command with the connection of that
environment:

```bash
export MODHOUSE_DSN=…                 # the database of the environment, from the secrets of the CI
export MODHOUSE_TEST_ENVIRONMENT=false
export CLICKHOUSE_HTTP_URL=           # the scenarios run in CI only
modhouse install
```

`install` checks the project errors, runs a preflight when it has something to apply
(topology, grants, macros, the objects of other databases a module needs), takes the
deployment lock by default, and chooses the path for each module:

- A new module with `schema/` creates its objects in dependency order, activates
  data flows last, and records the migrations as applied without running them.
  This avoids replaying historical statements that may no longer be compatible
  with newer ClickHouse releases.
- An existing managed module gets its pending migrations, executed in order.
- A migration-only module (without `schema/`) executes all its migrations on its
  first installation, then only the pending ones on later deployments.

Afterwards it verifies the deployed objects unless verification is disabled. A
deployment that has nothing to apply only verifies (when enabled). See
[Lock](CONFIGURATION.md#lock) for the deployment locking behavior.

`install` does not check schema equivalence or run the rules or tests. Those checks
belong to the pull request's CI (see [The pull request](#the-pull-request) and
[Concepts](../CONCEPTS.md#two-paths-one-schema)). Deploy the version that passed CI;
a deployment of a commit that skipped CI skips those checks too. It does not make a migration safe or atomic: a migration that
locks a table or loses data on a live database does so under `install` as well. An environment that
installs a subset of modules selects them ([CLI.md, "Module selection flags"](../spec/CLI.md#module-selection-flags)). How to
write a migration that is safe on a live database:
[Migration playbook](MIGRATION_PLAYBOOK.md).

`--format json` gives one machine-readable document for every command and outcome
([Output](../spec/OUTPUT.md#output)).
