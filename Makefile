V := @

OUT_DIR    := ./bin
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LD_FLAGS   := -s -w -X github.com/gchernikov/modhouse/internal/engine.Version=$(VERSION)

GORELEASER_VERSION ?= v2.12.0
GOVULNCHECK_VERSION ?= v1.10.0
GITLEAKS_VERSION ?= v8.30.1
ACTIONLINT_VERSION ?= v1.7.12
COVER_PROFILE ?=

# The environments of the library CI (ClickHouse in Docker, the suites of go test against
# it, the matrix of releases) are run by internal/ci: `go run ./internal/ci` lists its
# commands. The targets below are its shortcuts; CH_VERSION, TOPOLOGY (single | cluster | replicated),
# SERVER_CONFIG (odd | eager) and PORT_OFFSET select the environment.
CH_VERSION    ?= 26.8
TOPOLOGY      ?= single
SERVER_CONFIG ?=
PORT_OFFSET   ?= 0
CI         = go run ./internal/ci
ENV_FLAGS  = -version $(CH_VERSION) -topology $(TOPOLOGY) -offset $(PORT_OFFSET) \
	$(if $(SERVER_CONFIG),-config $(SERVER_CONFIG))

.DEFAULT_GOAL := build

.PHONY: build clean deps lint test security snapshot
build:
	$(V)CGO_ENABLED=0 go build -ldflags "$(LD_FLAGS)" -o $(OUT_DIR)/modhouse ./cmd/modhouse
clean:
	$(V)rm -rf $(OUT_DIR) dist .ci-local .cover coverage.out
deps:
	$(V)go mod tidy
lint:
	$(V)golangci-lint run
	$(V)$(CI) deadcode
test:
	$(V)go test -race $(if $(COVER_PROFILE),-coverpkg=./... -coverprofile=$(COVER_PROFILE)) ./...
security:
	$(V)go mod verify
	$(V)CGO_ENABLED=0 go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./cmd/modhouse
	$(V)go run github.com/zricethezav/gitleaks/v8@$(GITLEAKS_VERSION) git --redact=100 --verbose --no-banner --log-opts='--all --full-history -m' .
	$(V)go run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)
	$(V)go run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION) examples/starter/.github/workflows/schema.yml
snapshot:
	$(V)go run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION) release --snapshot --clean

# An environment for development: `make up TOPOLOGY=cluster`, the suites against it,
# `make down`.
.PHONY: up down up-single up-cluster down-single down-cluster
up:
	$(V)$(CI) up $(ENV_FLAGS)
down:
	$(V)$(CI) down $(ENV_FLAGS)
up-single up-cluster:
	$(V)$(CI) up $(ENV_FLAGS) -topology $(subst up-,,$@)
down-single down-cluster:
	$(V)$(CI) down $(ENV_FLAGS) -topology $(subst down-,,$@)

.PHONY: test-integration test-fault test-e2e test-corpus
test-integration test-fault test-e2e test-corpus:
	$(V)$(CI) test $(ENV_FLAGS) -suite $(subst test-,,$@)

# Jobs that bring their own environments up and down.
# The documentation site (uv required): .site/, broken links fail; SERVE=1 serves it.
.PHONY: site
site:
	$(V)$(CI) site $(if $(SERVE),-serve)

.PHONY: test-examples test-cross ci-commit ci-full ci-project cover
test-examples ci-project:
	$(V)$(CI) examples
test-cross:
	$(V)$(CI) cross $(if $(CROSS_VERSIONS),-versions "$(CROSS_VERSIONS)")
# The groups of the CI (Docker required): lint, unit tests, then the environments in
# parallel, logs in .ci-local/. commit before a commit (the workflow of a pull request),
# full at the end of a stage and before a release. CI_JOBS,
# CI_VERSIONS, CI_TOPOLOGIES, CI_CONFIGS, CI_CORPUS, CI_EXAMPLES=0, CI_CROSS=0 narrow them
# (internal/ci, command local).
ci-commit ci-full: lint test site
	$(V)$(CI) local -group $(subst ci-,,$@)
cover:
	$(V)$(CI) cover -version $(CH_VERSION)
