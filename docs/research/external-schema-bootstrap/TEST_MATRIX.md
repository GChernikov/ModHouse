# Test matrix

Levels: V0 the files and the lock agree; V1 a real install finished; V2 the result equals the
source by something other than the generator; V3 other values in the target; V4 behaviour.

## CI

| Group | Result |
|---|---|
| GitHub Actions at `0222c59`, the last change of code | green, every job of the pull request |
| `make ci-full` with two jobs, on the code of `0222c59` | 19 of 21, then the two others alone: green |
| `make ci-commit` at `3006c2f` | green, 9 of 9 environments |
| `make ci-full` with one job, at `abe0f19` | **green, 21 of 21** |
| `make ci-full` with two jobs, three runs before | 19, 20 and 20 of 21: GitLab on 26.3 replicated failed in each, a 25.5 cluster in the first |

The two of the last run: GitLab on 26.3 replicated (a server killed for memory, `oom=true`), and
`TestExternalMigrator` on the server that loads dictionaries at `CREATE`, where the test read one
that was loaded before its rows; only the test changed.

The failures of the runs before were the memory of the machine: four servers of GitLab next to another job and
other containers, a server killed by the system. The new corpus step added to the peak and now
runs before the parallel ones. Measured once each on one server: 3.80 GB at the peak, 4.14 GB
on the base commit. The new commands are not among the heaviest queries.

The tests of `internal/engine` by name (26.8, single server): none of the base commit is
missing at `3006c2f`, 48 are new, all 106 cases of `TestRefreshParams` are there.

## Proof without a network

A container with `--network none`, the linux binary and the real `clickhouse-client`; the
oracle is `system.tables` and `system.columns` read without ModHouse. 47 checks a release, on
a single server, all pass: at `0222c59` on 25.5.11.15, 26.3.62.3, 26.8.36.3, 26.10.3.7 and
26.11.8.18, at `3006c2f` on 25.5.11.15, 26.3.62.3, 26.8.36.3 and 26.11.8.18,
at `fee9d66` on 25.5.11.15, 26.3.62.3, 26.8.36.3 and 26.10.30.10. The CI matrix of the repository is another thing: it names its releases itself.

| Level | Checks |
|---|---|
| V1 | the rendered file by the client; `schema install`; no state tables |
| V2 | the catalog of both targets equals the source; the two targets equal each other |
| V3 | another database, user, password and broker; no source value left |
| V4 | the dictionary reads the target with its own password, a view over it, a materialized view fires; the source is unchanged |

Negative controls, each seen: a missing object, a wrong type, a wrong broker, a dictionary
of the source database, a broken statement, a stale lock, a migration the lock lacks, the
profile of another database, a missing variable, an unknown subcommand. A wrong password is
**not** seen by `diff`, as expected; the read of the dictionary fails.

## Tests in the repository

| Subject | Tests |
|---|---|
| Boundary, base without the module, exclusion | `TestDumpBoundary`, `TestRefreshNewModule`, `TestDumpExclude` |
| Boundary: edited, failed, rolled back, partly applied, a partial dump | `TestDumpBoundary`, `TestDumpBoundaryManaged`, `TestDumpWritePartialBoundary` |
| Sources of dictionaries, placeholders | `TestPortableSourceNames`, `TestPortableKeepsBindings`, `TestPortableForeignDatabase`, `TestPortableSecondServer` (two servers with other rows) |
| Writing of a dump, also killed between two renames and two writers at once | `TestWriteReplaces`, `TestWriteFailure`, `TestWriteKilled`, `TestWriteBusy` (`internal/publish`) |
| Render and install: result, order, refusals | `TestSchemaOnly`, `TestSchemaOnlyOrder`, `TestSchemaOnlyRefused`, `TestSchemaOnlyNested` |
| Install: not empty (also on one replica), incomplete, grants | `TestSchemaInstallNotEmpty`, `TestSchemaInstallIncomplete`, `TestSchemaInstallGrants` |
| Replicas: one that does not answer, an object of one only | `TestReplicaDDL`, `TestProveSchemaReplicas`, `TestSchemaInstallReplicas` |
| Initial data: types, duplicates, order | `TestInitialData`, `TestInitialDataReplacing`, `TestInitialDataTinyLog`, `TestInitialDataReplicatedDatabase` |
| Initial data: refusals, a changed artifact, a failed restore, other commands, grants | `TestInitialDataDumpRefused`, `TestInitialDataShards`, `TestDataProblems`, `TestInitialDataArtifact`, `TestInitialDataIncomplete`, `TestInitialDataOtherCommands`, `TestInitialDataGrants` |
| A real external migrator (Goose v3.29.0, the released command) | `TestExternalMigrator`, `TestExternalMigratorRefused` |
| The guide as written | `TestExternalMigratorGuide` |
| Public schemas: a portable dump, then both ways equal the source | `TestCorpus`, step 10 |

The corpus step ran for trench, plausible, langfuse, laminar and highlight (168 objects) on
a single server, and for GitLab on a `Replicated` database.

## Not run

- Kafka with a broker: tables and their order only.
- Goose in a cluster: the journal it creates there does not replicate, and the dump refuses it.
  Other migrators.
- The pilot ([PILOT_RUNBOOK.md](PILOT_RUNBOOK.md)).
- Two `schema install` at once: unsupported, not tested as a feature.
- 26.3.2.3, another patch release than the one tested. The linux/amd64 binary: built only.
