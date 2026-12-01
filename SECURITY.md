# Security policy

## Supported versions

Security fixes go to `main` while the first release is in development. Supported releases
will be listed here when the first version ships.

## Reporting a vulnerability

Use [GitHub private vulnerability reporting](https://github.com/gchernikov/modhouse/security/advisories/new).
Include the ModHouse and ClickHouse versions, the affected command, and the impact
you observed. Remove access credentials and private schema details before sending
the report. Keep sensitive information out of public issues and Actions logs.

## Running ModHouse

- Review migrations, test queries and configuration before giving ModHouse a database
  connection. These files are trusted inputs that can request SQL operations.
- Run checks from pull requests against an isolated test ClickHouse instance. Give each
  deployment only the grants its operations need and keep its credentials in the
  deployment environment.
- Put credentials in environment variables and keep them out of committed DSNs,
  migrations, and test files. Review generated schema, reports and any output produced
  with `--show-values` before sharing them.
- Use TLS for remote ClickHouse connections. Set `connection.http_url` to the final
  ClickHouse endpoint used for scenario data and results.
- Verify the release archive against its published `checksums.txt` before installing it.
