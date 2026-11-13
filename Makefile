V := @

OUT_DIR    := ./bin
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LD_FLAGS   := -s -w -X github.com/gchernikov/modhouse.Version=$(VERSION)

# ClickHouse for integration / e2e tests. PORT_OFFSET shifts the host ports and
# PROJECT_SUFFIX names the compose project, so that several environments can run at
# once (ci-local). SERVER_CONFIG=odd adds docker/odd: server settings and a default
# profile that differ from the defaults (H9, the server-config matrix); its default codec
# of MergeTree is one of ODD_CODECS picked by ODD_SEED (default: the time).
CH_VERSION     ?= 26.8
TOPOLOGY       ?= single
SERVER_CONFIG  ?=
PORT_OFFSET    ?= 0
PROJECT_SUFFIX ?=
COMPOSE_PROJECT = modhouse-$(TOPOLOGY)$(if $(PROJECT_SUFFIX),-$(PROJECT_SUFFIX))
ifeq ($(TOPOLOGY),cluster)
CH_PORT       = $(shell echo $$((29000 + $(PORT_OFFSET))))
CH_HTTP_PORT  = $(shell echo $$((28123 + $(PORT_OFFSET))))
CH2_PORT      = $(shell echo $$((29001 + $(PORT_OFFSET))))
CH2_HTTP_PORT = $(shell echo $$((28124 + $(PORT_OFFSET))))
else
CH_PORT       = $(shell echo $$((19000 + $(PORT_OFFSET))))
CH_HTTP_PORT  = $(shell echo $$((18123 + $(PORT_OFFSET))))
endif
ODD_CODECS  := ZSTD(1) LZ4HC(9) ZSTD(3) LZ4
ODD_SEED   := $(or $(ODD_SEED),$(shell date +%s))
ODD_CODEC  := $(or $(ODD_CODEC),$(word $(shell expr $(ODD_SEED) % $(words $(ODD_CODECS)) + 1),$(ODD_CODECS)))
COMPOSE     = ODD_CODEC='$(ODD_CODEC)' CH_VERSION=$(CH_VERSION) CH_PORT=$(CH_PORT) CH_HTTP_PORT=$(CH_HTTP_PORT) CH2_PORT=$(CH2_PORT) \
	CH2_HTTP_PORT=$(CH2_HTTP_PORT) docker compose -f docker/$(TOPOLOGY)/compose.yml \
	$(if $(SERVER_CONFIG),-f docker/$(SERVER_CONFIG)/compose.$(TOPOLOGY).yml) -p $(COMPOSE_PROJECT)
CH_PASSWORD = modhouse
MODHOUSE_TEST_DSN      ?= clickhouse://default:$(CH_PASSWORD)@localhost:$(CH_PORT)/modhouse
MODHOUSE_TEST_HTTP_URL ?= http://localhost:$(CH_HTTP_PORT)
TEST_ENV = MODHOUSE_TEST_DSN=$(MODHOUSE_TEST_DSN) MODHOUSE_TEST_TOPOLOGY=$(TOPOLOGY) MODHOUSE_TEST_CLUSTER=modhouse \
	MODHOUSE_TEST_HTTP_URL=$(MODHOUSE_TEST_HTTP_URL) MODHOUSE_TEST_COMPOSE="$(COMPOSE)"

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

# test-fault: the partial ON CLUSTER test (cluster topology): it stops ch2, so it runs
# alone, after the other integration tests.
.PHONY: test-fault
test-fault:
	$(V)$(TEST_ENV) go test -tags integration,fault -count=1 -run '^TestPartialOnCluster$$' .

# test-corpus: the foreign schemas corpus (docs/research/CORPUS.md), fetched from GitHub at
# pinned commits into MODHOUSE_CORPUS_CACHE (default: the user cache directory).
.PHONY: test-corpus
test-corpus:
	$(V)$(TEST_ENV) go test -tags integration,corpus -count=1 -timeout 45m -v -run '^TestCorpus$$' .

# cover: coverage of unit, integration, fault and e2e tests (the binary built with
# -cover) of every package, on both topologies of CH_VERSION (own compose projects); the
# profile is coverage.out, the total on stdout (per function: go tool cover -func
# coverage.out).
.PHONY: cover cover-env
cover:
	$(V)rm -rf coverage.out .cover; mkdir -p .cover/e2e; status=0; \
	CGO_ENABLED=0 go build -cover -coverpkg=./... -o .cover/modhouse ./cmd/modhouse; \
	for t in single cluster; do \
		$(MAKE) --no-print-directory cover-env TOPOLOGY=$$t PROJECT_SUFFIX=cover PORT_OFFSET=500 || status=$$?; \
	done; \
	go tool covdata textfmt -i=.cover/e2e -o .cover/e2e.out; \
	{ echo "mode: set"; grep -hv '^mode:' .cover/*.out; } > coverage.out; rm -rf .cover; \
	go tool cover -func coverage.out | tail -1; exit $$status
cover-env:
	$(V)$(MAKE) --no-print-directory up; status=0; \
	$(TEST_ENV) go test -tags integration -count=1 -coverpkg=./... -coverprofile=.cover/$(TOPOLOGY).out ./... \
		|| status=$$?; \
	if [ $(TOPOLOGY) = cluster ]; then $(TEST_ENV) go test -tags integration,fault -count=1 -coverpkg=./... \
		-coverprofile=.cover/fault.out -run '^TestPartialOnCluster$$' . || status=$$?; fi; \
	$(TEST_ENV) GOCOVERDIR=$(abspath .cover/e2e) MODHOUSE_BIN=$(abspath .cover/modhouse) \
		go test -tags e2e -count=1 ./e2e/... || status=$$?; \
	$(MAKE) --no-print-directory down; exit $$status

.PHONY: test-e2e test-e2e-run
test-e2e: build
	$(V)$(MAKE) --no-print-directory test-e2e-run
test-e2e-run:
	$(V)$(TEST_ENV) MODHOUSE_BIN=$(abspath $(OUT_DIR))/modhouse go test -tags e2e -count=1 ./e2e/...

# up / down / wait: TOPOLOGY=single|cluster, CH_VERSION=26.8 (any release of the matrix, or head)
.PHONY: up
# The image's entrypoint answers the healthcheck from a temporary server that listens
# only inside the container (while it creates the database); wait until the real one
# answers on the published ports.
up:
	$(V)$(if $(filter odd,$(SERVER_CONFIG)),echo "odd: default_compression_codec $(ODD_CODEC) (ODD_SEED=$(ODD_SEED))")
	$(V)$(COMPOSE) up -d --wait
	$(V)for port in $(CH_HTTP_PORT) $(if $(filter cluster,$(TOPOLOGY)),$(CH2_HTTP_PORT)); do \
		for i in $$(seq 60); do curl -sf http://localhost:$$port/ping >/dev/null && break; sleep 1; done; \
	done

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

# test-examples: examples/shop on the ClickHouse of its compose.yml (a cluster of one):
# the e2e test of the example and the Go tests of examples/gotest.
EXAMPLE_CH_VERSION ?= 26.8
EXAMPLE_PORT        = $(shell echo $$((39000 + $(PORT_OFFSET))))
EXAMPLE_HTTP_PORT   = $(shell echo $$((38123 + $(PORT_OFFSET))))
EXAMPLE_COMPOSE     = CH_VERSION=$(EXAMPLE_CH_VERSION) CH_PORT=$(EXAMPLE_PORT) CH_HTTP_PORT=$(EXAMPLE_HTTP_PORT) \
	docker compose -f examples/shop/compose.yml -p modhouse-shop$(if $(PROJECT_SUFFIX),-$(PROJECT_SUFFIX))
EXAMPLE_DSN         = clickhouse://default:shop@localhost:$(EXAMPLE_PORT)/shop
EXAMPLE_HTTP_URL    = http://localhost:$(EXAMPLE_HTTP_PORT)

# The project zone (docs/DESIGN.md, "Check zones"): first `modhouse check` on the example
# exactly as a project's CI runs it (its modhouse.yaml with the ports of this compose
# project), then the e2e test of the example and the Go tests of examples/gotest.
.PHONY: test-examples test-examples-run
test-examples: build
	$(V)$(MAKE) --no-print-directory test-examples-run
test-examples-run:
	$(V)$(EXAMPLE_COMPOSE) up -d --wait; status=0; \
	for i in $$(seq 60); do curl -sf http://localhost:$(EXAMPLE_HTTP_PORT)/ping >/dev/null && break; sleep 1; done; \
	cfg=$$(mktemp -d)/modhouse.yaml; sed -e 's|localhost:19000|localhost:$(EXAMPLE_PORT)|' \
		-e 's|localhost:18123|localhost:$(EXAMPLE_HTTP_PORT)|' examples/shop/modhouse.yaml > $$cfg; \
	(cd examples/shop && MODHOUSE_MODULES_DIR=modules $(abspath $(OUT_DIR))/modhouse check --config $$cfg \
		--base-ref $${MODHOUSE_EXAMPLES_BASE_REF:-HEAD}) || status=$$?; \
	MODHOUSE_TEST_DSN=$(EXAMPLE_DSN) MODHOUSE_TEST_TOPOLOGY=cluster MODHOUSE_TEST_CLUSTER=shop \
		MODHOUSE_TEST_HTTP_URL=$(EXAMPLE_HTTP_URL) MODHOUSE_BIN=$(abspath $(OUT_DIR))/modhouse \
		go test -tags e2e -count=1 -run TestExampleShop ./e2e/... || status=$$?; \
	SHOP_TEST_DSN=$(EXAMPLE_DSN) SHOP_TEST_HTTP_URL=$(EXAMPLE_HTTP_URL) go test -count=1 ./examples/... || status=$$?; \
	$(EXAMPLE_COMPOSE) down -v; exit $$status

# test-cross: schema.lock written by schema refresh on each version of CROSS_VERSIONS is
# compared by adopt on every other one (single servers, one compose project each).
CROSS_VERSIONS ?= 25.5 26.3 26.8 26.10
CROSS_COMPOSE   = docker compose -f docker/single/compose.yml -p modhouse-cross-$$(echo $$v | tr -d .)$(if $(PROJECT_SUFFIX),-$(PROJECT_SUFFIX))

.PHONY: test-cross
test-cross:
	$(V)i=0; dsns=; for v in $(CROSS_VERSIONS); do \
		port=$$((19000 + $(PORT_OFFSET) + i)); http=$$((18123 + $(PORT_OFFSET) + i)); \
		CH_VERSION=$$v CH_PORT=$$port CH_HTTP_PORT=$$http $(CROSS_COMPOSE) up -d --wait & \
		dsns="$$dsns clickhouse://default:$(CH_PASSWORD)@localhost:$$port/modhouse"; i=$$((i + 1)); \
	done; wait; i=0; for v in $(CROSS_VERSIONS); do http=$$((18123 + $(PORT_OFFSET) + i)); i=$$((i + 1)); \
		for n in $$(seq 60); do curl -sf http://localhost:$$http/ping >/dev/null && break; sleep 1; done; \
	done; status=0; \
	MODHOUSE_TEST_CROSS_DSNS="$$dsns" go test -tags integration,cross -count=1 -v -run TestCrossVersionLock . \
		|| status=$$?; \
	for v in $(CROSS_VERSIONS); do $(CROSS_COMPOSE) down -v & done; wait; exit $$status

.PHONY: snapshot
snapshot:
	$(V)go run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION) release --snapshot --clean

# ci-local mirrors .github/workflows/ci.yml: lint, unit tests and the integration / e2e
# matrix against ClickHouse in Docker. The environments of the matrix run in parallel
# (CI_JOBS at a time, own compose project and ports, log in .ci-local/); CI_VERSIONS /
# CI_TOPOLOGIES narrow the matrix (the nightly one: CI_VERSIONS="25.8 26.9 head"), e.g. `make ci-local CI_VERSIONS=26.10
# CI_TOPOLOGIES=cluster`; CI_EXAMPLES=0 skips test-examples, which runs as one more
# environment, and CI_CROSS=0 skips test-cross (one more environment). CI_CONFIGS lists
# the environments of the server-config matrix as config:version:topology
# (SERVER_CONFIG, docker/<config>); empty skips them. CI_CORPUS lists the environments
# of the corpus as version:topology (its own job since H13b: the matrix of the PR runs it
# on every release, ci-local on these); empty skips it. Offsets of the ports start at 10,
# so `make up` (offset 0) runs beside ci-local. The longest environments go first, so
# that none of them is left running alone at the end, and clusters alternate with
# single servers, so that at most about half of the jobs run a cluster (three
# containers each; four at once load the machine so that each takes twice as long):
# the corpus, the server configs, the matrix by version, then examples and cross (the
# defaults of CI_TOPOLOGIES, CI_CORPUS and CI_CONFIGS are in that order). The GoReleaser snapshot is not part of
# it: `make snapshot`.
CI_VERSIONS   ?= 25.5 26.3 26.8 26.10
CI_TOPOLOGIES ?= cluster single
CI_CONFIGS    ?= odd:25.5:cluster eager:26.10:single
CI_CORPUS     ?= 26.3:cluster 26.3:single 26.10:cluster 26.10:single
CI_JOBS       ?= 8
CI_EXAMPLES   ?= 1
CI_CROSS      ?= 1

# ci-library is the library zone of ci-local (docs/DESIGN.md, "Check zones": the matrix,
# the server configs, cross-version), ci-project the project zone (examples/shop through
# modhouse check, as a project's CI runs it); ci-local runs both.
.PHONY: ci-library ci-project
ci-library:
	$(V)$(MAKE) --no-print-directory ci-local CI_EXAMPLES=0
ci-project: build
	$(V)$(MAKE) --no-print-directory test-examples-run

.PHONY: ci-local ci-env ci-corpus-env
# Each line given to xargs: server config (- for none) or examples / cross / corpus, version,
# topology, index of the environment.
ci-local: lint test build
	$(V)mkdir -p .ci-local
	$(V){ i=1; for c in $(CI_CORPUS); do echo "corpus:$$c $$i" | tr : ' '; i=$$((i + 1)); done; \
	for c in $(CI_CONFIGS); do echo "$$c $$i" | tr : ' '; i=$$((i + 1)); done; \
	for v in $(CI_VERSIONS); do for t in $(CI_TOPOLOGIES); do echo "- $$v $$t $$i"; i=$$((i + 1)); done; done; \
	if [ "$(CI_EXAMPLES)" = 1 ]; then echo "examples - - $$i"; i=$$((i + 1)); fi; \
	if [ "$(CI_CROSS)" = 1 ]; then echo "cross - - $$i"; fi; } | \
	xargs -P $(CI_JOBS) -L 1 sh -c 's=$$(date +%s); \
		if [ $$0 = examples ]; then target=test-examples-run; name="examples/shop"; log=examples-shop; \
		elif [ $$0 = cross ]; then target=test-cross; name="cross-version schema.lock"; log=cross-versions; \
		elif [ $$0 = corpus ]; then target="ci-corpus-env CH_VERSION=$$1 TOPOLOGY=$$2"; \
			name="corpus, ClickHouse $$1, $$2"; log=corpus-$$1-$$2; \
		elif [ $$0 = - ]; then target="ci-env CH_VERSION=$$1 TOPOLOGY=$$2"; name="ClickHouse $$1, $$2"; \
			log=$$1-$$2; \
		else target="ci-env SERVER_CONFIG=$$0 CH_VERSION=$$1 TOPOLOGY=$$2"; \
			name="ClickHouse $$1, $$2, server config $$0"; log=$$0-$$1-$$2; fi; \
		log=.ci-local/$$log.log; \
		if $(MAKE) --no-print-directory $$target PORT_OFFSET=$$(($$3 * 10)) \
			PROJECT_SUFFIX=$$(echo $$0$$1 | tr -d .-) >$$log 2>&1; \
		then echo "=== ok   $$name ($$(($$(date +%s) - s))s)"; \
		else echo "=== FAIL $$name ($$log)"; tail -40 $$log; exit 1; fi' \
	&& echo "=== ci-local: all green"

# ci-env: one environment of the matrix: up, integration and e2e tests, down (always).
# ci-corpus-env: one environment of the corpus (default server configuration: the
# schemas of the corpus assume it).
ci-env:
	$(V)$(MAKE) --no-print-directory up; status=0; \
	$(MAKE) --no-print-directory test-integration \
		$(if $(filter cluster,$(TOPOLOGY)),test-fault) test-e2e-run \
		|| status=$$?; \
	$(MAKE) --no-print-directory down; exit $$status
ci-corpus-env:
	$(V)$(MAKE) --no-print-directory up; status=0; \
	$(MAKE) --no-print-directory test-corpus || status=$$?; \
	$(MAKE) --no-print-directory down; exit $$status
