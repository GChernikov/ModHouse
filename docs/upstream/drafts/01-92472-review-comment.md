Thanks for this, the view → table edges have been missing for a long time (#67601, #36260).

One note: until now `dependencies_table` meant exactly the materialized views an `INSERT` into the table fires (`getDependentViews`, and the column description says so). With this PR it also lists plain views, which are display-only:

```sql
CREATE TABLE src (id UInt64) ENGINE = MergeTree ORDER BY id;
CREATE TABLE dst (id UInt64) ENGINE = MergeTree ORDER BY id;
CREATE VIEW v AS SELECT id FROM src;
CREATE MATERIALIZED VIEW mv TO dst AS SELECT id FROM src;
SELECT dependencies_table FROM system.tables WHERE database = currentDatabase() AND name = 'src';
-- before: ['mv']    with this PR: ['mv','v']
```

Tools that read the column as "what does an insert into this table trigger" (lineage, drop-safety checks, migration tools, "one consumer view per Kafka table" checks) will silently get a wider answer. Could the changelog entry go under "Backward Incompatible Change" (or mention the new meaning explicitly), so their authors learn about it from the release notes? If you would rather keep the old meaning, plain views could also go into separate columns, but the changelog note alone would already help.
