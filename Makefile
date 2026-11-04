V := @

OUT_DIR    := ./bin
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LD_FLAGS   := -s -w -X github.com/gchernikov/modhouse.Version=$(VERSION)

# ClickHouse for integration / e2e tests
CH_VERSION ?= 25.3
TOPOLOGY   ?= single
COMPOSE     = CH_VERSION=$(CH_VERSION) docker compose -f docker/$(TOPOLOGY)/compose.yml -p modhouse-$(TOPOLOGY)
CH_PASSWORD = modhouse
ifeq ($(TOPOLOGY),cluster)
MODHOUSE_TEST_DSN ?= clickhouse://default:$(CH_PASSWORD)@localhost:29000/modhouse
MODHOUSE_TEST_HTTP_URL ?= http://localhost:28123
else
MODHOUSE_TEST_DSN ?= clickhouse://default:$(CH_PASSWORD)@localhost:19000/modhouse
MODHOUSE_TEST_HTTP_URL ?= http://localhost:18123
endif
TEST_ENV = MODHOUSE_TEST_DSN=$(MODHOUSE_TEST_DSN) MODHOUSE_TEST_TOPOLOGY=$(TOPOLOGY) MODHOUSE_TEST_CLUSTER=modhouse \
	MODHOUSE_TEST_HTTP_URL=$(MODHOUSE_TEST_HTTP_URL)

GORELEASER_VERSION ?= v2.12.0

.DEFAULT_GOAL := build

.PHONY: build
build:
	$(V)CGO_ENABLED=0 go build -ldflags "$(LD_FLAGS)" -o $(OUT_DIR)/modhouse ./cmd/modhouse

.PHONY: clean
clean:
	$(V)rm -rf $(OUT_DIR) dist

.PHONY: deps
deps:
	$(V)go mod tidy

.PHONY: lint
lint:
	$(V)golangci-lint run

.PHONY: test
test:
	$(V)go test -race ./...

.PHONY: test-integration
test-integration:
	$(V)$(TEST_ENV) go test -race -tags integration -count=1 ./...

.PHONY: test-e2e
test-e2e: build
	$(V)$(TEST_ENV) MODHOUSE_BIN=$(abspath $(OUT_DIR))/modhouse go test -tags e2e -count=1 ./e2e/...

# up / down / wait: TOPOLOGY=single|cluster, CH_VERSION=25.3|25.8|latest
.PHONY: up
up:
	$(V)$(COMPOSE) up -d --wait

.PHONY: down
down:
	$(V)$(COMPOSE) down -v

.PHONY: up-single up-cluster down-single down-cluster
up-single:
	$(V)$(MAKE) up TOPOLOGY=single
up-cluster:
	$(V)$(MAKE) up TOPOLOGY=cluster
down-single:
	$(V)$(MAKE) down TOPOLOGY=single
down-cluster:
	$(V)$(MAKE) down TOPOLOGY=cluster

.PHONY: snapshot
snapshot:
	$(V)go run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION) release --snapshot --clean

# ci-local mirrors .github/workflows/ci.yml: lint, unit tests, GoReleaser snapshot and the
# integration / e2e matrix against ClickHouse in Docker. CI_VERSIONS / CI_TOPOLOGIES
# narrow the matrix, e.g. `make ci-local CI_VERSIONS=latest CI_TOPOLOGIES=cluster`.
CI_VERSIONS   ?= 25.3 25.8 latest
CI_TOPOLOGIES ?= single cluster

.PHONY: ci-local
ci-local: lint test snapshot
	$(V)set -e; for v in $(CI_VERSIONS); do for t in $(CI_TOPOLOGIES); do \
		echo "=== ClickHouse $$v, $$t"; \
		$(MAKE) up CH_VERSION=$$v TOPOLOGY=$$t; \
		if $(MAKE) test-integration test-e2e CH_VERSION=$$v TOPOLOGY=$$t; then \
			$(MAKE) down CH_VERSION=$$v TOPOLOGY=$$t; \
		else \
			$(MAKE) down CH_VERSION=$$v TOPOLOGY=$$t; exit 1; \
		fi; \
	done; done
	$(V)echo "=== ci-local: all green"
