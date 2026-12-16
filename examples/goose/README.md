# ModHouse next to goose

goose keeps the migrations and their journal (`goose_db_version`); ModHouse keeps the
schema they give as a snapshot, `modules/shop/schema/` and `schema.lock`, with the
versions of goose that snapshot includes in `baseline.txt`. A new database starts from
the snapshot instead of the whole history:

1. `modhouse schema install` creates the schema of the snapshot in an empty database;
2. the project writes the journal of goose for the versions of `baseline.txt`;
3. `goose up` applies only the migrations after them.

`dump.exclude` keeps the journal of goose out of the snapshot and out of `diff`.
`TestGooseBaseline` (`goose_e2e_test.go`) runs the flow of two merge requests:
[Use ModHouse with an external migrator](../../docs/guides/EXTERNAL_MIGRATOR.md).
