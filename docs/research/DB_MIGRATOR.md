# db-migrator.go

Research of 2026-11-16: what modhouse can take from
[raoptimus/db-migrator.go](https://github.com/raoptimus/db-migrator.go) (v1.9, about
10 000 lines of Go) and its article ("How I wrote my migrator for ClickHouse", Habr,
article 1075014). Decisions are in the [roadmap](../ROADMAP.md).

## What it is

A migrator for ClickHouse, PostgreSQL, MySQL, Tarantool and Iceberg in the style of Yii
migrations: pairs `YYMMDD_HHMMSS_name[.safe].up.sql` / `.down.sql`; the history in a
table `migration` (on ClickHouse `ReplicatedReplacingMergeTree(apply_time)` with
`is_deleted`, read through a `Distributed` table on a cluster); placeholders `{cluster}`,
`{username}` / `{password}` from the DSN, one `{placeholder_custom}`; commands `up [N]`,
`down [N]`, `redo [N]`, `to VERSION`, `release` / `rollback` (a batch with one
`apply_time`), `history`, `new`, `create`; dry run; an interactive confirmation; a CLI
and a Go library; Homebrew, deb / rpm / apk, a Docker image, a Helm chart.

For ClickHouse it is simpler than modhouse: statements split at `;` without regard to
string literals; no checksums, no lock, no wait for `ON CLUSTER` on every host, no
journal of events, no modules, checks or tests; a Keeper path of the history table
fixed in the code. A mode for databases with engine `Replicated` (no `ON CLUSTER`).

## Taken

| Idea | There | In modhouse | When |
|---|---|---|---|
| A run as a unit | `release` writes one `apply_time` | `run_id` in the journal and in the marker of every statement: a deploy is identified and read back from the server | v0.1 (M2) |
| Install up to a version | `to VERSION`, `up N` | `install --to VERSION` | v0.1 (M3) |
| Databases with engine `Replicated` | `MIGRATION_REPLICATED` | `topology.mode: replicated`; refused by preflight today | v0.1 (M7) |
| Distribution | Homebrew cask, nfpms packages, image, Helm chart with a Job as hook | GoReleaser nfpms and image; tap and chart with consent | stage 10 |

Its history is a lesson for `adopt.previous` from any tool (MIGRATING.md, "Without a
freeze"): `is_deleted` is a column, not a parameter of the engine, and the table is
partitioned by month: its own read, `WHERE is_deleted = 0` after `OPTIMIZE … FINAL`,
which merges within a partition only, keeps a version applied when it was rolled back
in a later month; the history is
sharded by version behind a `Distributed` table; it has a row of its own
(`000000_000000_base`). A guide for moving from it was planned (M4) and dropped on
2026-11-25: nobody moves from it.

## Not taken

- Rolling a release back as a unit (`rollback` of the batch with the latest
  `apply_time`; planned 2026-11-16, dropped 2026-11-25). It rests on a transaction: the
  README promises an atomic `release` and `rollback`, which ClickHouse cannot give (its
  DDL is not transactional; the README makes the caveat for Iceberg only). Without it a
  failed release leaves a state Down was not written for, and Down loses data. modhouse
  goes forward after a failure (roadmap, M2).
- Waiting for the server at start (`MAX_CONN_ATTEMPTS`, 1–100, 1 s apart): planned on
  2026-11-16, dropped on 2026-11-23. Waiting is a step of the pipeline (a healthcheck,
  `docker compose up --wait`, a restart policy), and `install` fails at once.
- `.safe` (a migration in one transaction): ClickHouse has none; modhouse's model is
  idempotent statements and a failed event.
- `{username}` / `{password}` from the DSN: `vars`, values hidden in errors.
- The interactive `[y/n]`: `plan` and `--dry-run`; a prompt gets in the way of CI and
  entrypoints.
- Tracking of statements: it has none (the history holds applied versions, a failure is
  only in its log). modhouse's trace reads the server (roadmap, M2).
- A public Go library and several databases: modhouse is a binary for ClickHouse
  (DESIGN.md, "Public API").

## For the README

The article says that no tool makes ClickHouse migrations atomic. Next to that, what
modhouse does should be plain in the README: waiting for `ON CLUSTER` on every host, the
journal of events with checksums, the Keeper lock, the server as the oracle of
references, taking over from another migrator without a freeze. Its "awesome-go
readiness" (badges, coverage) is a checklist for stage 10.
