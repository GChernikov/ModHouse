# CLAUDE.md

modhouse: a Go CLI for ClickHouse schemas organised as modules (schema files,
migrations, `schema.lock`, validation rules, tests, takeover from a previous migrator).
A binary only: every package is under `internal/`, no public Go API.

Read before changing anything: [docs/VISION.md](docs/VISION.md) (why),
[docs/DESIGN.md](docs/DESIGN.md) (how, decisions, dependency layers),
[docs/ROADMAP.md](docs/ROADMAP.md) (what is done, what is next: settled questions are
not re-asked), [docs/spec/](docs/spec/) (behaviour), [CONTRIBUTING.md](CONTRIBUTING.md).

## Commands

```sh
make lint                       # golangci-lint; after every change of code
make test                       # unit tests
go run ./internal/ci            # the library CI: lists its commands
make up TOPOLOGY=cluster        # a ClickHouse for development; make down
CI_JOBS=4 make ci-commit        # before a commit; the CI of a pull request
CI_JOBS=4 make ci-full          # every environment: end of a stage, before a release
go test -update .               # redraw the diagram of the layers in docs/DESIGN.md
```

## Rules

- **The server is the oracle.** Facts about objects, dependencies and canonical DDL
  come from ClickHouse, never from regexes over SQL text or guesses; a guess that
  remains is listed in docs/research/GUESSES.md.
- **Commit only after a green `CI_JOBS=4 make ci-commit`; end a stage and prepare a
  release with a green `CI_JOBS=4 make ci-full`** (under `caffeinate -i` on macOS). A
  change of documentation only needs `go test .`. While debugging, narrow a group (`CI_VERSIONS`, `CI_TOPOLOGIES`, `CI_CONFIGS`, `CI_CORPUS`,
  `CI_EXAMPLES=0`, `CI_CROSS=0`). More than 4 jobs, or another heavy load on the
  machine, times the clusters out (Keeper `Operation timeout`, FileLog waits): a failure
  under load says nothing until it repeats on an idle machine.
- Before a CI group stop the test containers of modhouse (`modhouse-*` compose
  projects); leave other containers alone. Never `make up` while a group runs.
- **Never push**, and never create GitHub repositories, issues, comments, pull requests
  or releases without an explicit request.
- A new package goes into a layer of `architecture_test.go`; a change of behaviour
  changes `docs/spec/` in the same commit.
- Never weaken a gate without an explicit request: `.golangci.yml` (thresholds,
  exclusions, the gocognit baseline), `architecture_test.go`, the `deadcode` check,
  golden files, the CI matrix.
- **This repository is public.** No names, hosts, schemas, versions, incidents or other
  facts of any company's or user's private project: a finding from a real project is
  written as a fact about ClickHouse or modhouse with invented objects (`orders`, `t`,
  `src`).
