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
CI_JOBS=4 make ci-local         # the whole CI of a pull request on this machine
go test -update .               # redraw the diagram of the layers in docs/DESIGN.md
```

## Rules

- **The server is the oracle.** Facts about objects, dependencies and canonical DDL
  come from ClickHouse, never from regexes over SQL text or guesses; a guess that
  remains is listed in docs/research/GUESSES.md.
- **Commit only after a full green `CI_JOBS=4 make ci-local`** (under `caffeinate -i`
  on macOS; about 25 minutes, 16 environments). While debugging, narrow it
  (`CI_VERSIONS`, `CI_TOPOLOGIES`, `CI_CONFIGS`, `CI_CORPUS`, `CI_EXAMPLES=0`,
  `CI_CROSS=0`); the full run once before the commit. More than 4 jobs, or another
  heavy load on the machine, times the clusters out (Keeper `Operation timeout`, FileLog
  waits): a failure under load says nothing until it repeats on an idle machine.
- Before ci-local stop the test containers of modhouse (`modhouse-*` compose projects);
  leave other containers alone. Never `make up` while ci-local runs.
- **Never push**, and never create GitHub repositories, issues, comments, pull requests
  or releases without an explicit request.
- A new package goes into a layer of `architecture_test.go`; a change of behaviour
  changes `docs/spec/` in the same commit.
- **This repository is public.** No names, hosts, schemas, versions, incidents or other
  facts of any company's or user's private project: a finding from a real project is
  written as a fact about ClickHouse or modhouse with invented objects (`orders`, `t`,
  `src`).
