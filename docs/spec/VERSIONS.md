# Supported ClickHouse versions

ModHouse supports **ClickHouse 25.5 and newer**, self-hosted. It refuses an older server
before it changes anything (exit 1), and it logs a warning for a release it was not
tested on, then goes on. **ClickHouse Cloud is not supported:** `install` refuses a
server with `cloud_mode = 1` before any change ([CLI.md, "install"](CLI.md#install)).

## Tested releases

The CI of ModHouse runs its test suites on these releases, on single servers, clusters
and `Replicated` databases; which release runs in which topology is in
[CONTRIBUTING.md](https://github.com/gchernikov/modhouse/blob/main/CONTRIBUTING.md#groups-of-the-ci).
A test keeps this table equal to the list in the code (`server.Tested`).

| release | why | where |
|---|---|---|
| 26.3 | previous LTS | group `full` |
| 26.8 | current LTS; default of `make up` and of the example | group `full`; the example and cross-version on every pull request |
| 26.10 | latest stable (an exact tag, never `latest`) | every group |
| 25.5 | oldest supported release, still run in production (unsupported upstream) | groups `commit` and `full` |
| 26.11 | stable, newer than the latest main release | nightly, and its own cross-version set (25.5, 26.10, 26.11) |
| 26.9 | stable, still supported upstream | nightly (`.github/workflows/nightly.yml`) |
| 25.8 | previous LTS, out of upstream support, still common in production | nightly |
| `head` | early warning | nightly, failures do not fail the run |

The list follows ClickHouse's own support table
([SECURITY.md](https://github.com/ClickHouse/ClickHouse/blob/master/SECURITY.md)): the
two supported LTS releases, the latest stable and the oldest release still common in
production run on every pull request or at the end of a stage; the other supported
releases run nightly. The rule for updating it is in
[CONTRIBUTING.md](https://github.com/gchernikov/modhouse/blob/main/CONTRIBUTING.md#supported-clickhouse-versions).

## What changes between releases

- A module's `schema.lock` records the version of the server that wrote it; a lock of
  another major version is logged as a warning ([CLI.md, "install"](CLI.md#install)).
- Facts of ClickHouse that differ between releases, and how ModHouse handles each, are
  kept in [research/SERVER_FACTS.md](https://github.com/gchernikov/modhouse/blob/main/docs/research/SERVER_FACTS.md).
