# FAQ

## Does ModHouse generate migrations?

No. You write every migration by hand, in SQL. On ClickHouse an innocent-looking change
can rewrite a huge table, stop a stream or drop data a view was collecting; the right
migration depends on the data and on the moment, which a diff of two schemas does not
know. ModHouse checks what you wrote instead: it proves that the migrations give the
schema of `schema/`, runs the rules, and tests the result. See
[Migration playbook](guides/MIGRATION_PLAYBOOK.md) for patterns.

## Why both migrations and `schema/`?

They answer different questions. Migrations change the databases that already run, in
order. `schema/` is the schema as it is now, readable without replaying the history, and
what a fresh database is installed from. ModHouse writes `schema/` from the migrations
(`schema refresh`) and proves on every pull request that both ways give an equivalent
schema, so the files cannot drift apart. It compares schemas, not data, and it checks
the repository, not production: [Concepts](CONCEPTS.md#two-paths-one-schema) lists what
the proof covers.

## Can I edit a file in `schema/`?

Not in a module that is installed somewhere: there `schema/` is what `schema refresh`
writes from the migrations. Write a migration, then run `schema refresh`. A file edited
by hand fails `schema refresh` and `check` as edited without a migration, and refresh
does not overwrite it; an edit of an object that a migration changes too is not seen
as such: refresh rewrites the file from the history.

Two exceptions, both before a module is installed anywhere: you may write the first
`schema/` of a new module by hand ([Policy](guides/POLICY.md#what-goes-where)), and
after `schema dump` you put the placeholders of variables and passwords into the files
([Moving to ModHouse](guides/MIGRATING.md#2-dump-the-schema)). `schema.lock` is never
edited by hand: `schema refresh` or `schema dump` writes it.

## Does it need a ClickHouse to run?

`lint` reads files only. `schema refresh`, `check` and `check consistency` need a
ClickHouse on which they may create scratch databases (`test_environment: true`): your
laptop or the CI, never production. `install`, `plan`, `verify` and `status` run against
the environment you deploy to.

## Does it support ClickHouse Cloud?

Not yet: `install` refuses a server in Cloud mode before it changes anything. ModHouse
supports self-hosted ClickHouse 25.5 and newer; the tested releases are in
[Supported versions](spec/VERSIONS.md).

## What does it keep in my database?

Two tables, next to your objects: `modhouse_versions`, the journal of what was applied,
and `modhouse_lock`, the lock of a deployment. See [State tables](spec/STATE_TABLES.md).
ModHouse runs no service: there is nothing else to install or keep running.

## Can two deployments run at the same time?

They run one at a time: a deployment that changes something takes a lock, and the others
wait, plan again and find nothing left to do. A cluster locks in Keeper, a single server
with a table.

## Can a rule stop a deployment?

No. Rules run in `lint` and `modhouse check`, on the pull request; `install` never runs
them. It stops before any change on a project error (something certain to fail) or
when its preflight finds the environment unfit (grants, macros, topology). See
[Rules](spec/RULES.md).

## Can I take over a database that already exists?

Yes. `schema dump` writes the modules from the live database, `schema install` and
`diff` prove that a fresh install reproduces its catalog, and `adopt` records each
environment at baseline version 0 without replaying migrations. See [Moving to ModHouse](guides/MIGRATING.md).

## I use Goose. What happens to my migrations?

You can [keep Goose as your migrator](guides/EXTERNAL_MIGRATOR.md) and use ModHouse
only as your schema manager and validator. If you choose to switch, you can reuse
compatible [Goose SQL migration files](guides/FROM_GOOSE.md#the-file-format).
Follow [Moving to ModHouse](guides/MIGRATING.md#from-another-migration-tool) to switch an
existing database.

## Are Down migrations required?

No. A Down section is optional. `rollback` runs it where the configuration allows
rollback (`allow_rollback`, off by default: meant for development and test databases),
and rule `down_roundtrip` checks that the Down sections of the new migrations bring the
schema back.

## Does it replace dbt?

No, they cover different ground. dbt builds models defined by `SELECT` statements; ModHouse manages
the objects of a ClickHouse database and their changes: tables, materialized views,
streaming engines, dictionaries, refreshable views, with the order of an install and
the cluster. A project can use both.

## Can I use ModHouse alongside Airflow?

Yes. ModHouse verifies and deploys changes to your ClickHouse data model. Airflow can
continue to schedule and run the data pipelines that use it.

## Is there a Go library?

No: ModHouse is a binary with text and JSON output. A Go API opens only when a use needs
it.

## How stable is it?

ModHouse is under development (v0.x): commands and file formats may change until v1.0.
