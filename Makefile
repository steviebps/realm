# realm — developer tasks
# Run `make help` for a summary.

BINARY := realm
UI_DIR  := http/realm-ui

# govulncheck's version, pinned so CI and local runs agree; bump it by hand
# (Dependabot does not see a `go run` version)
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.10.0

.DEFAULT_GOAL := help

.PHONY: help
help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}'

.PHONY: build
build: ## Build the binary (UI not embedded)
	go build -o $(BINARY) .

.PHONY: ui
ui: ## Build the React UI (produces $(UI_DIR)/dist) after a clean install of its modules
	cd $(UI_DIR) && npm ci && npm run build

# The quick targets keep the installed modules unless the lockfile changed
# since they were installed, and then install them cleanly too: `npm ci`
# never edits the lockfile, as `npm install` can. A clean install replaces
# node_modules, which takes seconds and fails a lint or a test reading them
# meanwhile.
.PHONY: ui-quick
ui-quick: ## Build the React UI, reinstalling its modules only when the lockfile changed
	cd $(UI_DIR) && { [ node_modules/.package-lock.json -nt package-lock.json ] || npm ci; } && npm run build

.PHONY: ui-test
ui-test: ## Lint and test the React UI
	cd $(UI_DIR) && npm ci && npm run lint && npm test

.PHONY: build-ui
build-ui: ui ## Build the UI, then the binary with the UI embedded
	go build -ldflags "-s -w" -tags=ui -o $(BINARY) .

.PHONY: build-ui-quick
build-ui-quick: ui-quick ## The same, reinstalling the UI's modules only when the lockfile changed
	go build -ldflags "-s -w" -tags=ui -o $(BINARY) .

.PHONY: run
run: ## Run the server in dev mode (bigcache, port 8080)
	go run . server --dev

.PHONY: test
test: ## Run all tests
	go test ./...

.PHONY: test-race
test-race: ## Run all tests with the race detector (CI gate)
	go test -race -count=1 ./...

# One package at a time (-p 1), so it stays light on memory.
.PHONY: stress
stress: ## Repeat tests to find flakes: make stress PKG=./http RUN=TestName
	@test -n "$(PKG)" && test -n "$(RUN)" || { echo "usage: make stress PKG=<one package> RUN=<test pattern>"; exit 2; }
	go test -race -count=50 -cpu=1,4 -p 1 -shuffle=on -timeout=30m -run '$(value RUN)' $(PKG)

.PHONY: test-backends
test-backends: ## Run what CI's postgres and etcd jobs run, against servers scripts/backends.sh starts
	./scripts/backends.sh go test -race -count=1 ./pkg/storage/... ./http/... ./webhooks/...

.PHONY: sdk-test
sdk-test: ## Lint, typecheck, and test the TypeScript SDK
	cd sdk/typescript && npm ci && npm run lint && npm run typecheck && npm test && npm run build

.PHONY: e2e
e2e: ## Run scripts/e2e.sh against a freshly built server
	go build -o $(BINARY) .
	cd sdk/typescript && npm ci
	./scripts/e2e.sh ./$(BINARY)

.PHONY: bench
bench: ## Run benchmarks
	go test -run '^$$' -bench . -benchmem ./...

# benchstat's version, pinned so two comparisons agree; bump it by hand
# (Dependabot does not see a `go install` version). It is built once into
# .bin/, under a name that holds its version, so a new version builds a new
# one.
BENCHSTAT = .bin/benchstat-v0.0.0-20261209194708-331cfee220ce

.bin/benchstat-%:
	GOBIN=$(CURDIR)/.bin go install golang.org/x/perf/cmd/benchstat@$*
	mv .bin/benchstat $@

.PHONY: benchstat-tool
benchstat-tool: ## Build the benchstat that make benchstat runs
	@$(MAKE) -s --no-print-directory $(BENCHSTAT)

.PHONY: benchstat
benchstat: benchstat-tool ## Compare two benchmark runs: OLD=base.txt NEW=head.txt
	@test -n "$(OLD)" && test -n "$(NEW)" || { echo "usage: make benchstat OLD=<base run> NEW=<head run>"; exit 2; }
	@$(BENCHSTAT) $(OLD) $(NEW)

.PHONY: docker
docker: ## Build the Docker image (UI embedded) as realm:dev
	docker build -t realm:dev .

.PHONY: fmt
fmt: ## Format all Go code
	gofmt -w -s .

.PHONY: vet
vet: ## Run go vet
	go vet ./...

# make lint runs the golangci-lint version that CI's lint job runs: both
# read it from .golangci-lint-version. It is built once into .bin/, under a
# name that holds its version, so a new version builds a new one.
GOLANGCI_LINT = .bin/golangci-lint-$(shell cat .golangci-lint-version)

.bin/golangci-lint-%:
	GOBIN=$(CURDIR)/.bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$*
	mv .bin/golangci-lint $@

.PHONY: lint-tool
lint-tool: ## Build the golangci-lint that make lint runs
	@$(MAKE) --no-print-directory $(GOLANGCI_LINT)

.PHONY: lint
lint: lint-tool ## Run golangci-lint (see .golangci.yml) and scripts/sleepcheck
	$(GOLANGCI_LINT) run
	go run ./scripts/sleepcheck

.PHONY: vuln
vuln: ## Report known vulnerabilities the code reaches (Go and modules)
	go run $(GOVULNCHECK) ./...

.PHONY: tidy
tidy: ## Tidy go.mod / go.sum
	go mod tidy

.PHONY: clean
clean: ## Remove build artifacts
	rm -f $(BINARY) $(BINARY).exe
	rm -rf $(UI_DIR)/dist
