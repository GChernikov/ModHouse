# Benchmarks

2026-12-13, ClickHouse 26.8.36.3, single server, in a container without a network on a
laptop (Apple M4 Pro, 8 CPUs for Docker) with other containers running. 360 objects: 160
tables of 42 columns, 80 target tables, 80 materialized views, 40 views. Each line: a new
database per run, one warm-up, then 7 runs; no failures.

| What | Median, ms | Range, ms |
|---|---|---|
| `schema render` only | 331 | 313–378 |
| the rendered file, `clickhouse-client --multiquery` | 1422 | 1318–1528 |
| `schema install`, parallel 1 | 2541 | 2110–3220 |
| `schema install`, parallel 4 | 1664 | 1543–1757 |
| `install`, parallel 1 | 1529 | 1322–2086 |
| `install`, parallel 4 | 732 | 692–823 |

- Parallel 4 is 1.5 times faster than 1 for `schema install`, 2.1 times for `install`.
- **`schema install` is not faster than the rendered file here**: 1.7 s against 1.4 s. It
  compares every object with `schema.lock` afterwards, which `install` and the file do not:
  the difference to `install` is about 0.9 s, 2.6 ms per object. Choose it for the proof,
  not for the speed.
- Not measured: a cluster (distributed DDL dominates there), dictionaries that load data, a
  replay of years of migrations, which is what a caller replaces. The relation depends on
  the schema: measure your own.
- The machine was not idle; the ranges show it.
