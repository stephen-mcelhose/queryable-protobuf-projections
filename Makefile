SHELL := /usr/bin/env bash
.SHELLFLAGS := -euo pipefail -c
.DEFAULT_GOAL := all

# Binaries & paths
GO ?= go
PROTOC ?= protoc
PYTHON ?= python3
GOCONFIG_THRESHOLD ?= 15

BIN_DIR := bin
QPP_BIN := $(BIN_DIR)/qpp
GEN_DATA_BIN := $(BIN_DIR)/gen_data
TELEMETRY_CLI := $(BIN_DIR)/telemetry-qpp

.PHONY: all help fmt fmt-check lint vet test test-race test-cover test-python build build-tools runbook-check clean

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

build: build-tools ## Build all binaries (qpp CLI, gen_data, generated CLIs, grpc-service)
	@echo "==> Building all workspace packages..."
	$(GO) build ./...
	(cd examples/grpc-service && $(GO) build ./...)

build-tools: ## Build standalone CLI binaries into bin/
	@echo "==> Compiling qpp and gen_data tools into $(BIN_DIR)/..."
	@mkdir -p $(BIN_DIR)
	$(GO) build -o $(QPP_BIN) ./cmd/qpp
	$(GO) build -o $(GEN_DATA_BIN) ./examples/telemetry/gen_data

runbook-check: build-tools ## Build tools and execute full end-to-end telemetry runbook (Steps 1-21) with Go/Python parity check
	@echo "==> Step 1: Compiling protoset (telemetry.pb)..."
	$(PROTOC) --include_imports \
		--descriptor_set_out=examples/telemetry/telemetry.pb \
		-I examples/telemetry examples/telemetry/telemetry.proto

	@echo "==> Step 2: Validating fail-closed manifest with compiled qpp..."
	$(QPP_BIN) validate \
		--descriptor examples/telemetry/telemetry.pb \
		--manifest examples/telemetry/manifest.json

	@echo "==> Step 3: Generating Go library, Cobra CLI, and Python projection..."
	$(QPP_BIN) gen \
		--descriptor examples/telemetry/telemetry.pb \
		--manifest examples/telemetry/manifest.json \
		--lang go --out examples/telemetry/generated \
		--pkg telemetryqpp --cli telemetry-qpp --json-key events \
		--import-path github.com/stephen-mcelhose/queryable-protobuf-projections/examples/telemetry/generated/telemetryqpp
	$(QPP_BIN) gen \
		--descriptor examples/telemetry/telemetry.pb \
		--manifest examples/telemetry/manifest.json \
		--lang python --out examples/telemetry/generated --pkg telemetry_qpp

	@echo "==> Step 4: Compiling generated telemetry-qpp CLI..."
	$(GO) build -o $(TELEMETRY_CLI) ./examples/telemetry/generated/cmd/telemetry-qpp

	@echo "==> Step 5: Generating N=10,000 synthetic corpus with compiled gen_data..."
	@mkdir -p examples/telemetry/out
	$(GEN_DATA_BIN) -n 10000 -out examples/telemetry/out/telemetry_10000.json

	@echo "==> Step 6: Encoding binary projection with compiled telemetry-qpp..."
	$(TELEMETRY_CLI) encode \
		--descriptor examples/telemetry/telemetry.pb \
		--manifest examples/telemetry/manifest.json \
		--input examples/telemetry/out/telemetry_10000.json \
		--out examples/telemetry/out/telemetry_10000.bin

	@echo "==> Step 7: Verifying all query strategies with compiled telemetry-qpp..."
	$(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin --entity-source RACK --entity-id S-0042 > /dev/null
	$(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin --event-id e51eaf99-dded-4581-8ed0-24869a7a3c8d > /dev/null
	$(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin --batch-group RUN-2026-W10 --limit 3 > /dev/null
	$(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin --filter 'group_instance = "4116483"' --limit 3 > /dev/null
	$(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin --recorded-at-after 2026-03-05T00:00:00Z --recorded-at-before 2026-03-06T00:00:00Z --limit 3 > /dev/null
	$(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin --include-deleted --batch-group RUN-2026-W10 --limit 3 > /dev/null
	$(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin --annotations-key tier --annotations env=prod --limit 3 > /dev/null
	$(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin --readings-metric-code TEMP_C --readings-numeric-value-min 80.0 --limit 3 > /dev/null
	$(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin --readings-categorical-label CRIT --limit 3 > /dev/null
	$(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin --readings-text-note-contains spike --limit 3 > /dev/null

	@echo "==> Step 8: Executing compound AIP-160 filter in Go..."
	$(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin \
		--filter 'entity.source = "RACK" AND annotations.env = "prod" AND readings.text.note : "spike"' > /tmp/go_matches.txt

	@echo "==> Step 9: Executing compound AIP-160 filter in Python..."
	PYTHONPATH=python/qpp:examples/telemetry/generated/python \
		$(PYTHON) examples/telemetry/generated/python/telemetry_qpp_cli.py \
		--bin examples/telemetry/out/telemetry_10000.bin \
		--filter 'entity.source = "RACK" AND annotations.env = "prod" AND readings.text.note : "spike"' > /tmp/py_matches.txt

	@echo "==> Step 10: Verifying bit-exact parity between Go and Python output..."
	@tail -n +2 /tmp/go_matches.txt > /tmp/go_uuids.txt; \
	tail -n +2 /tmp/py_matches.txt > /tmp/py_uuids.txt; \
	diff -u /tmp/go_uuids.txt /tmp/py_uuids.txt; \
	echo "==> Go/Python parity check PASS"

	@echo "==> Step 11: Verifying fail-closed rejection of IGNORED field..."
	@if $(TELEMETRY_CLI) search --bin examples/telemetry/out/telemetry_10000.bin --filter 'locale = "en-US"' 2>/dev/null; then \
		echo "FAIL: Expected IGNORED field query to fail closed"; \
		exit 1; \
	else \
		echo "==> Fail-closed rejection check PASS"; \
	fi

clean: ## Clean build artifacts and temporary test files
	@echo "==> Cleaning artifacts..."
	rm -rf $(BIN_DIR) /tmp/go_matches.txt /tmp/py_matches.txt /tmp/go_uuids.txt /tmp/py_uuids.txt
	rm -rf examples/telemetry/out/
