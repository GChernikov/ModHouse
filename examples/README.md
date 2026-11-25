# Examples

Run by this repository's CI (`make test-examples`, job `project: examples`, and the e2e
tests of the matrix).

| Example | Shows |
|---|---|
| [`starter/`](starter/) | The project to start from: two modules on one server, a contract and a scenario, the CI of a pull request for GitHub and GitLab. The bash block after `<!-- e2e -->` in its README is run as it is by `TestExampleStarter` |
| [`shop/`](shop/) | A modhouse project for a ClickHouse cluster: two modules, every object kind, migrations with Down, tests; a one-container cluster for local development |
