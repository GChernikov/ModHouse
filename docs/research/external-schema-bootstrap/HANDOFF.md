# Handoff

- Base `2c8e9b6`; the production code is at `3006c2f`; later commits change a test, the Go patch release and documentation. Lock format v6.
- Build: `CGO_ENABLED=0 go build -trimpath -o modhouse ./cmd/modhouse`. Binaries are not in git.
- Use: [the guide](../../guides/EXTERNAL_MIGRATOR.md), run as a test. Documents: [OUTPUT.md](../../spec/OUTPUT.md).
- Where to read: `internal/engine/schemaonly.go` (both commands), `boundary.go`,
  `keepbindings.go`, `dump_write.go`; `TestSchemaOnly` shows the expected result.
- The GitLab corpus alone takes about 7 GiB. With other containers on the machine run
  `ci-full` with `CI_JOBS=1`.
- Open: see [RELEASE_PLAN.md](RELEASE_PLAN.md).
