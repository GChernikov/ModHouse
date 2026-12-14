# Output and exit codes

What a command of `modhouse` prints and how it ends, for a CI job or a program that reads
the result. The commands themselves: [Commands](CLI.md).

## Exit codes

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | error: bad config, connection failure, SQL execution failure, internal error |
| 2 | findings: project errors and rules of level `error`, test failures, `verify` differences, consistency differences, failed adopt precondition |

## Output

Three channels: stdout holds the result only, stderr the logs and diagnostics, the exit
code the outcome. With `--format text` stdout is the text of the result; the final error
goes to stderr as `error: …`; for a statement the server refused or that lost its answer,
`run: <run_id>` (its statements carry it in their `log_comment`, [STATE_TABLES.md](STATE_TABLES.md), read back
as in [MIGRATION_PLAYBOOK.md, "If a deployment fails"](../guides/MIGRATION_PLAYBOOK.md#if-a-deployment-fails)); for an error of the server with a known
code, `hint: …`. With `--log-format json` the record of the error has `run` instead.

With `--format json` stdout holds exactly one JSON document for every outcome of every
command: success, findings, an error, an error of usage (an unknown command or flag, a
missing value, a bad `--log-level`, wherever `--format json` stands among the arguments).
The final error is in the document and on stderr. Help (`--help`, `help`, a command group
without a command) and shell completion print text of their own.

```json
{
  "format_version": 1,
  "command": "check consistency",
  "ok": false,
  "run_id": "3f9a0c1b2d4e",
  "result": {},
  "error": {"code": "sql_failed", "message": "…", "clickhouse_code": 60, "file": "…", "line": 3},
  "messages": [],
  "steps": []
}
```

- `format_version`: incremented by a change that is not an addition. Every path of the
  document of every command and its JSON type is listed in
  `internal/cli/testdata/document.golden`.
- `command`: the command path without `modhouse`; empty when no command was found.
- `ok`: the exit code is 0.
- `run_id`: 12 hex digits, one per run; the last part of the owner of the lock
  (`host:pid:run_id`, [STATE_TABLES.md](STATE_TABLES.md)).
- `result`: the report of the command, `null` when it stopped before one; the JSON of each
  command in [Commands](CLI.md) is this field.
- `error`: `null` on success, else the error that stopped the run: `code` ("Error
  codes"), `message` (its text, the values of variables hidden), `hint` for an exception
  of the server with a known code, `clickhouse_code` of that exception, and where known
  `module`, `version`, `file`, `statement` (index from 1) and `line` (empty fields
  omitted). A `file`, here and in `messages`, is relative to `modules_dir`.
- `messages`: every finding and warning of the run, each `{level, code, message}` with,
  where known, `module`, `object`, `file`, `line` and other attributes in `attrs`, in this
  order: the warnings of the run ("Warning codes"; listed whatever `--log-level`, which
  filters stderr only; the same warning twice once), the findings of `result` (a
  violation: the level and name of its rule; a note of `lint`: `info`, `note`; a failed
  test: `tests_failed`, a warning of `module_dependencies`; a problem of `check
  consistency`: `inconsistent`, a warning of `public_contract` or `down_roundtrip`;
  `verify_failed`; `databases_differ`; an applied version without a file of `plan`,
  `install` and `status`: `applied_newer_than_files`, `applied_file_missing`, both
  `warning`; the reports of the steps of `check`), then
  the project errors the final error carries and the final error itself, the last
  message. A fact is in `result` or in the log, never in both: `messages` is its one flat
  list, for the reports that annotate files.
- `steps`: the journal events the run recorded or tried to record, in order, kept on a
  failure: `{module, version, file, action, outcome, error, duration_ms}`; `action` as
  in the journal ([STATE_TABLES.md](STATE_TABLES.md)), `outcome` `applied`, `failed` or `unknown` (the
  answer of the server was lost: the statement may have run). Not the events of scratch
  databases (`check`, `test`, `schema refresh`); empty for a read-only command and
  `--dry-run`.

### Error codes

The `code` of an error is stable: a program tells the causes apart by it alone, never by
the text. The exit code follows from it: a finding exits 2, any other code 1. One code is
one thing a program does about it; the message says the rest. When an error has several
causes the outermost code wins: a statement cut by a lost lock is `outcome_unknown`, the
lock lost is in the message. `modhouse check` fails with the error of the step that did
not pass, so its code names the cause as for any command.

| Code | Exit | Cause |
|---|---|---|
| `usage` | 1 | fix the invocation: a command, a flag, an argument, `--module` naming no module |
| `config_invalid` | 1 | fix the environment: modhouse.yaml, the variables, `test_environment`, a setting ModHouse fixes; on connecting, credentials, the database or the access the server refuses (codes 516, 81, 497) |
| `git_ref_unknown` | 1 | `--base-ref` names no ref: in CI, fetch the base branch |
| `project_invalid` | 1 | fix the project: a file ModHouse cannot read |
| `project_errors` | 2 | project errors stop a change of the database: nothing was changed |
| `database_unavailable` | 1 | wait and run again: no connection, or it broke outside a statement, or the server could not reach another server or Keeper outside a statement (`clickhouse_code` 279, 999) |
| `lock_conflict` | 1 | wait: another run holds the lock after `lock.timeout` |
| `lock_lost` | 1 | another run took the lock over |
| `ddl_pending` | 1 | wait: unfinished distributed DDL of the database after `lock.timeout` |
| `interrupted` | 1 | canceled by a signal or a deadline outside a statement |
| `outcome_unknown` | 1 | find out first: the answer to a statement was lost (a broken connection, a cancel, a lost lock), the server keeps running it (`TIMEOUT_EXCEEDED`), it was killed (394), lost Keeper (999) or another server (279), or it ran and the journal did not take its event; it may have run ([STATE_TABLES.md, "Unknown outcome"](STATE_TABLES.md)) |
| `failed_meanwhile` | 1 | find out first: another run failed on a migration of this run while it waited for the lock; nothing was run ([STATE_TABLES.md, "Failed meanwhile"](STATE_TABLES.md)) |
| `server_setup` | 1 | the server or the cluster lacks what ModHouse needs (Keeper, macros, access, logs, a release) |
| `sql_failed` | 1 | the server refused a statement (`clickhouse_code`) |
| `unmanaged_schema` | 2 | no state tables but objects of schema/ exist: take the database over with `adopt` |
| `migration_order` | 2 | a pending migration older than the latest applied one |
| `migration_edited` | 2 | an applied migration was edited |
| `migration_unchanged` | 2 | `reapply` of a migration whose statements did not change |
| `schema_differs` | 2 | live objects differ from schema.lock |
| `adopt_refused` | 2 | `adopt` cannot run: a precondition, missing objects, the history of the previous migrator, a module installed or without schema/ |
| `rollback_refused` | 1 | `rollback` or `reapply` cannot run: not allowed here (`allow_rollback`), no state tables, nothing applied, the version to reapply not applied, no file or content of it |
| `no_down` | 2 | an applied version to roll back has no Down |
| `target_refused` | 1 | `install --to` cannot reach the target: a fresh database, a selected module not installed, the module of the target past it |
| `graph_invalid` | 2 | the object graph cannot order a fresh install |
| `refresh_refused` | 2 | `schema refresh` cannot write the schema the history gives, or the base ref is no base for HEAD |
| `dump_refused` | 2 | `schema dump` would write files that claim or name what they must not: a migration boundary nothing proves, an excluded object of a module with migrations, a reference to an excluded object, initial data that cannot be restored, a hidden value at no place it can make a variable, the dumped database, a database of another server in a query, placeholders that do not give the live objects; nothing was written |
| `artifact_refused` | 2 | `schema render` or `schema install`: the files and the values of the environment do not give the whole schema, or its initial data is missing, changed or unsupported; another command that would leave out the initial data of a module; nothing was changed |
| `target_not_empty` | 2 | `schema install`: the database has objects (detached ones and the state tables too); nothing was changed |
| `lint_failed` | 2 | the verdict of `lint` |
| `verify_failed` | 2 | the verdict of `verify` (also the verification after `install` and `adopt`); `schema install`: the rows restored are not those of the file |
| `tests_failed` | 2 | the verdict of `test` |
| `inconsistent` | 2 | the verdict of `check consistency` |
| `databases_differ` | 2 | the verdict of `diff` |
| `unexpected` | 1 | not classified: a cause from outside ModHouse (files, git) or a defect of ModHouse |

### Warning codes

A warning of the run is logged with its code (`code=` in the log), or is a fact of the
result; both are listed in `messages`. It never changes the exit code.

| Code | Warning |
|---|---|
| `server_untested` | the release of ClickHouse is not one ModHouse is tested on |
| `lock_other_major` | schema.lock was written by another major version: its graph was proven there |
| `lock_taken_over` | the stale lock of another run was taken over |
| `lock_heartbeat_failed` | the heartbeat of the lock failed once |
| `lock_release_failed` | the lock was not released within 10 s (the server or Keeper out of reach): the next run takes it over after `lock.ttl` ([MIGRATION_PLAYBOOK.md, "A lock left behind"](../guides/MIGRATION_PLAYBOOK.md#a-lock-left-behind)) |
| `scratch_left_over` | scratch databases of a run that was killed |
| `graph_workaround` | a reference of the object graph the order works around |
| `reference_unconfirmed` | a reference the server does not confirm |
| `probe_insert_failed` | the graph probe cannot insert into a table: not probed |
| `probe_no_views_log` | the server keeps no `system.query_views_log` |
| `probe_refresh_unfinished` | the first refresh of a view did not finish: not proven |
| `probe_reads_skipped` | the reads of a view are not probed: the server hides an argument of a parameterised view it calls, and the probe has no value of the right type for it, or its `SELECT` fails with that value (26.11+) |
| `replica_inactive` | an inactive replica of a `Replicated` database: the run does not wait for it, it applies the log of the database when it is back |
| `engine_not_replicated` | the SQL of the run creates tables of an engine that does not replicate in a `Replicated` database: each replica keeps its own data |
| `applied_newer_than_files` | an applied version without a file, newer than every file (a result of `plan`, `install`, `status`) |
| `applied_file_missing` | an applied version without a file, missing from the history (a result of `plan`, `install`, `status`) |
| `partly_verified` | `install --to` left migrations pending: the verification did not check that every object exists (a result of `install`) |

`--report json=PATH` writes the same document to a file: a readable text log and a
machine artifact from one run. A report that cannot be written is an error of the run.
