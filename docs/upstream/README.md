# Upstream work in ClickHouse

Status (2026-11-11): task statements; nothing in progress. Task 01 step A is done: the
user posted the review comment on #92472 (inline, `StorageSystemTables.cpp`, the
description of `dependencies_table`; text in [drafts/](drafts/)). The other tasks are on
hold until the user starts them. Each file in this folder is one piece of work in the
ClickHouse repository (an issue, a review comment, a pull request) with the context an
agent needs to do it without the rest of modhouse's docs.
Read this file first, then the task file.

| # | File | Kind | Priority | Expected outcome |
|---|---|---|---|---|
| 1 | [01-dependencies-table-semantics.md](01-dependencies-table-semantics.md) | review of an open PR, then an RFC issue | **urgent**: PR #92472 is close to merge | `dependencies_table` keeps meaning "views an insert fires", or the change is announced; an RFC for typed edges |
| 2 | [02-rename-mv-source.md](02-rename-mv-source.md) | issue + bug-fix PR | high | `RENAME TABLE` of an MV source no longer loses data silently |
| 3 | [03-contract-tests.md](03-contract-tests.md) | PR with stateless tests only | medium | the server behaviour modhouse relies on is pinned by ClickHouse's own CI |
| 4 | [04-ddl-queue-keeper-race.md](04-ddl-queue-keeper-race.md) | verification, probably no PR | low | already fixed by #86848 (25.10, backported to 25.8 LTS): a confirmation run, no PR |

Candidates 05–07 (a stream created paused, an offline schema through `clickhouse-local`,
an atomic MV backfill), recorded 2026-11-14 and not decided:
[research/SERVER_AND_RULES_IDEAS.md](../research/SERVER_AND_RULES_IDEAS.md).

Not taken (decided 2026-11-11): a stable "canonical DDL" format (printing changes between
releases by design), a server-side statement splitter (modhouse needs its own lexer
offline anyway; `parseQueryToJSON` exists from 26.8), the migration lock (atomic
`KeeperMap` delete exists from 26.8), a persistent `SYSTEM PAUSE` for streams (v0.2;
watch #125235 / #125247).

## Who the work is for: modhouse

modhouse (`github.com/gchernikov/modhouse`, Go) installs and migrates ClickHouse schemas:

- **Modules of SQL files.** A project is a set of modules with `CREATE` statements
  (tables, views, MVs, refreshable MVs, dictionaries, Kafka / FileLog / S3Queue tables)
  and goose-style migrations.
- **Fresh install in dependency order.** modhouse orders the objects by their
  dependencies: passive objects first, then the MVs that fire on inserts, then one tail
  of streaming sources and their views.
- **Lock files.** It records the objects and their edges in `schema.lock`. The edges
  include `fires_on`: the tables whose inserts fire an MV, read from
  `system.tables.dependencies_table`.
- **Consistency check.** It checks that replayed migrations and a fresh install give the
  same schema: the same DDL, the same `fires_on` edges, and the same data on a corpus of
  real open-source schemas.

The design principle is "the server is the oracle". Every fact about the server is:

1. asked from the server when it can tell;
2. otherwise a config default;
3. otherwise a guess pinned by a test against every release of the version matrix.

Because ClickHouse has no complete source for the dependency graph, modhouse:

- **probes the server:** `DESCRIBE (SELECT …)` with `system.query_log.tables`, test
  inserts with `system.query_views_log`, and `DROP` with
  `check_referential_table_dependencies = 1` (code 630);
- **parses DDL itself** for the rest.

The facts behind this were probed on real servers and are quoted in each task file.

**Version matrix** (CI on every PR, single node and a cluster of two replicas with
Keeper):

- 25.5 — the oldest supported; out of upstream support;
- 26.3 LTS;
- 26.8 LTS;
- 26.10 stable.

Nightly runs also cover `head`.

**What follows from the matrix.** An upstream feature never removes modhouse code before
the oldest release of the matrix has it, which is late 2027 at best. The value of this
work is:

- correctness for everyone on new releases;
- bug fixes backported to the supported LTS branches;
- tests that make ClickHouse changes to relied-on behaviour deliberate.

## Prior art found (GitHub search of 2026-11-11)

The task files cite these where they matter. Read them before writing anything; the
state may have changed since.

| # | State on 2026-11-11 | What |
|---|---|---|
| #92472 | open PR, AI review approved, waiting for a maintainer | "Show views in dependencies in `system.tables`": `dependencies_table` lists plain views too (closes #67601) |
| #67601 | open issue | views missing from `dependencies_table` |
| #36260 | open issue | show all MVs connected to a table |
| #76303 | open issue | `RENAME TABLE` does not rewrite view definitions; a ClickHouse expert (den-crane) replied that the name binding is a feature for schema evolution |
| #98779 | merged 2026-05-08 (26.5) | re-keys source-view edges on `RENAME TABLE`; caused #105021 |
| #105021 / #105029 | fixed 2026-05-18 | `EXCHANGE TABLES` keeps source-view edges at the name |
| #124177 / #124217 | fixed 2026-10-08 | system log rotation (`RENAME`) keeps the edges at the name, "user `RENAME TABLE` is unchanged" |
| test `04241_rename_table_mv_source_dependencies` | on master | pins the silent loss after `RENAME TABLE` of an MV source as a known bug |
| #124509 | open PR | `RENAME DATABASE` rewrites the references stored in views (closes #72380) |
| #122826 | open PR | forbid renaming the source of an incremental refreshable MV (#120082) |
| #117784 | open PR | `--dump-schema` of `clickhouse-client` in dependency order |
| #86848 | merged 2025-09-09 | `system.distributed_ddl_queue` tolerates nodes removed while it reads (25.10, 25.8 LTS); 25.5 lacks it |
| #95963 | open issue | idempotency key for DDL (modhouse's "unknown outcome" of a lost connection) |
| #125235 / #125247 | open | show `SYSTEM STOP` / `PAUSE` state in `system.tables` |

## Rules for the agent

- **Two phases in every task.**
  - *Phase 0* reviews the task statement against current master and the linked
    issues and PRs. Its output is a short review note: what still holds, what changed,
    what the task should become. Phase 0 can end the task: "already fixed",
    "duplicate of #N", or "the maintainers chose otherwise".
  - *Phase 1* (code) starts only after the review note is accepted by the user.
- **Nothing goes to GitHub without the user's explicit approval.** That covers issues,
  comments, reviews, PRs and pushes to a fork. Prepare the texts in a local file next to
  the work (`upstream-drafts/<task>.md`) and report.
- **ClickHouse repository conventions.** Check them in the repository itself, they
  change:
  - the PR template (changelog category, changelog entry);
  - `docs/changelog_entry_guidelines.md`;
  - the CLA;
  - stateless tests in `tests/queries/0_stateless/NNNNN_name.sql` (or `.sh`) with a
    `.reference`: take a number above the highest one on master, use tags (`-- Tags:`)
    when a test needs them;
  - integration tests in `tests/integration/test_*/` (pytest, docker compose).
- **Bug-fix PRs get the category "Bug Fix (user-visible misbehavior in an official
  stable release)"**, which is what makes them candidates for backports to the
  supported releases.
- **Source references in the task files are to master `5252bd2`** (2026-11-11) unless
  they name a tag; line numbers drift, so search by the function name.
- **Building ClickHouse** takes long. Follow the build guide in the repository's docs and
  run tests with `tests/clickhouse-test <test name>` against a server built from the
  branch. For behaviour checks before writing code, the released images are enough:
  `docker run clickhouse/clickhouse-server:<tag>`, with `head` for master.
