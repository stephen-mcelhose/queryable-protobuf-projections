SHELL := /usr/bin/env bash
.SHELLFLAGS := -euo pipefail -c
.DEFAULT_GOAL := all

# Binaries & paths
GO ?= go
PROTOC ?= protoc
PYTHON ?= python3
GOCONFIG_THRESHOLD ?= 15

.PHONY: all help fmt lint vet test test-race test-cover test-python build runbook-check clean

help: ## Show available Makefile targets
	@awk 'BEGIN {FS = ":.*?## "} /^[a-zA-Z_-]+:.*?## / {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

all: fmt lint vet test-race test-python build runbook-check ## Run full local verification gate

fmt: ## Format all Go files with gofmt -s
	@echo "==> Running gofmt -w -s..."
	gofmt -w -s cmd/ pkg/ examples/

fmt-check: ## Verify all Go files are cleanly formatted
	@echo "==> Checking gofmt formatting..."
	@UNFORMATTED=$$(gofmt -l -s cmd/ pkg/ examples/ 2>/dev/null || true); \
	if [ -n "$$UNFORMATTED" ]; then \
		echo "FAIL: Unformatted files detected:"; \
		echo "$$UNFORMATTED"; \
		exit 1; \
	fi

lint: ## Check cognitive complexity (gocognit <= 15)
	@echo "==> Checking cognitive complexity (gocognit <= $(GOCONFIG_THRESHOLD))..."
	@VIOLATIONS=$$(gocognit -over $(GOCONFIG_THRESHOLD) pkg/ cmd/ examples/grpc-service/internal/ examples/grpc-service/cmd/ 2>&1 | grep -v '_test\.go:' | grep -v '\.pb\.go:' | grep -v 'gocognit: note:' || true); \
	if [ -n "$$VIOLATIONS" ]; then \
		echo "FAIL: Functions with cognitive complexity > $(GOCONFIG_THRESHOLD):"; \
		echo "$$VIOLATIONS"; \
		exit 1; \
	fi

vet: ## Run go vet across all modules
	@echo "==> Running go vet..."
	$(GO) vet ./...
	(cd examples/grpc-service && $(GO) vet ./...)

test: ## Run unit and integration tests without race detector
	@echo "==> Running go test..."
	$(GO) test -count=1 ./...
	(cd examples/grpc-service && $(GO) test -count=1 ./...)

test-race: ## Run all Go tests with data race detector enabled (-race)
	@echo "==> Running go test -race..."
	$(GO) test -race -count=1 ./...
	(cd examples/grpc-service && $(GO) test -race -count=1 ./...)

test-cover: ## Run Go tests with coverage summary for pkg/projection
	@echo "==> Running test coverage..."
	$(GO) test -race -count=1 -cover ./pkg/projection

test-python: ## Run Python runtime and AIP-160 unit tests
	@echo "==> Running Python unit tests..."
	PYTHONPATH=python/qpp $(PYTHON) -m unittest discover -s python/tests -v

build: ## Build all binaries (qpp CLI and examples)
	@echo "==> Building binaries..."
	$(GO) build ./...
	(cd examples/grpc-service && $(GO) build ./...)

runbook-check: ## Execute end-to-end telemetry runbook pipeline (N=10,000) and verify Go/Python parity
	@echo "==> Executing telemetry runbook verification..."
	$(PROTOC) --include_imports \
		--descriptor_set_out=examples/telemetry/telemetry.pb \
		-I examples/telemetry examples/telemetry/telemetry.proto
	$(GO) run ./cmd/qpp validate \
		--descriptor examples/telemetry/telemetry.pb \
		--manifest examples/telemetry/manifest.json
	$(GO) run ./cmd/qpp gen \
		--descriptor examples/telemetry/telemetry.pb \
		--manifest examples/telemetry/manifest.json \
		--lang go --out examples/telemetry/generated \
		--pkg telemetryqpp --cli telemetry-qpp --json-key events \
		--import-path github.com/stephen-mcelhose/queryable-protobuf-projections/examples/telemetry/generated/telemetryqpp
	$(GO) run ./cmd/qpp gen \
		--descriptor examples/telemetry/telemetry.pb \
		--manifest examples/telemetry/manifest.json \
		--lang python --out examples/telemetry/generated --pkg telemetry_qpp
	$(GO) run ./examples/telemetry/gen_data -n 10000 -out examples/telemetry/out/telemetry_10000.json
	$(GO) run ./examples/telemetry/generated/cmd/telemetry-qpp encode \
		--descriptor examples/telemetry/telemetry.pb \
		--manifest examples/telemetry/manifest.json \
		--input examples/telemetry/out/telemetry_10000.json \
		--out examples/telemetry/out/telemetry_10000.bin
	$(GO) build -o /tmp/telemetry-qpp ./examples/telemetry/generated/cmd/telemetry-qpp
	/tmp/telemetry-qpp search --bin examples/telemetry/out/telemetry_10000.bin \
		--filter 'entity.source = "RACK" AND annotations.env = "prod" AND readings.text.note : "spike"' > /tmp/go_matches.txt
	PYTHONPATH=python/qpp:examples/telemetry/generated/python \
		$(PYTHON) examples/telemetry/generated/python/telemetry_qpp_cli.py \
		--bin examples/telemetry/out/telemetry_10000.bin \
		--filter 'entity.source = "RACK" AND annotations.env = "prod" AND readings.text.note : "spike"' > /tmp/py_matches.txt
	@tail -n +2 /tmp/go_matches.txt > /tmp/go_uuids.txt; \
	tail -n +2 /tmp/py_matches.txt > /tmp/py_uuids.txt; \
	diff -u /tmp/go_uuids.txt /tmp/py_uuids.txt; \
	echo "==> Go/Python parity check PASS"

clean: ## Clean build artifacts and temporary test files
	@echo "==> Cleaning artifacts..."
	rm -f /tmp/telemetry-qpp /tmp/telemetry*.bin /tmp/telemetry*.json /tmp/*_matches.txt /tmp/*_uuids.txt
	rm -rf examples/telemetry/out/
