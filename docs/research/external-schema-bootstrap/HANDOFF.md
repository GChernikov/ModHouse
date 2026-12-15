# Handoff

- Base `2c8e9b6`. Lock format 6; 7 for a module with initial data.
- Build: `CGO_ENABLED=0 go build -trimpath -o modhouse ./cmd/modhouse`. Binaries are not in git.
- Use: [the guide](../../guides/EXTERNAL_MIGRATOR.md), run as a test. Documents: [OUTPUT.md](../../spec/OUTPUT.md).
- Where to read: `internal/engine/schemaonly.go` (both commands), `boundary.go`,
  `keepbindings.go`, `dump_write.go` (and `internal/publish`), `initialdata.go`; `TestSchemaOnly` and
  `TestExternalMigrator` show the expected result.
- The GitLab corpus alone takes about 7 GiB. With other containers on the machine run
  `ci-full` with `CI_JOBS=1`.
- Open: see [RELEASE_PLAN.md](RELEASE_PLAN.md).
