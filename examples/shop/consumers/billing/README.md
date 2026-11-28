# billing — an application that reads the reports of the shop

This folder stands for another repository: the billing application, which reads the
revenue of the shop from ClickHouse. It keeps its queries as files in `queries/`, and runs
them as they are, with the values of their parameters (`{from:Date}`) passed by the
ClickHouse client.

Each query is also a contract of the shop project (docs/spec/TESTS_FORMAT.md, "Contracts
of consumers"): the project brings this folder in — in a real setup as a git submodule —
and `modules/reports/tests/contracts/billing` is a symlink to `queries/`. A pull request of
the shop that breaks a query of billing, or changes a column it reads, fails
`modhouse test` and `modhouse check`, before billing breaks in production.

- `<name>.sql` is the query, one statement, as billing runs it.
- `<name>.csv` (`name,type`) lists the columns billing reads, with their exact types.
