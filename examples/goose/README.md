# ModHouse next to goose

Goose keeps the migrations and deploys existing environments. ModHouse snapshots
the resulting schema and the current rows of `goose_db_version`, configured in
`dump.initial_data`. A new database starts from the snapshot instead of the whole history:

1. `modhouse schema install` creates the schema and restores the captured journal.
2. `goose up` applies only the migrations after that snapshot.

`TestGooseBaseline` (`goose_e2e_test.go`) exercises three consecutive merge requests,
including a data-only migration. See
[Use ModHouse with an external migrator](../../docs/guides/EXTERNAL_MIGRATOR.md).
