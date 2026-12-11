# The yumdrake assistant service. This module stands alone: it imports nothing from the server module, so its
# model SDKs never reach the orchestrator and only a change here runs its CI.
SHELL := /bin/bash

MODULE := github.com/rcss-labs/yumdrake/assistant
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -X $(MODULE)/internal/version.Version=$(VERSION) -X $(MODULE)/internal/version.Commit=$(COMMIT)
DOCS_SOURCE := ../Yumdrake Docs

.DEFAULT_GOAL := help
.PHONY: help build docs lint test test-integration live-check

help: ## List available targets
	@grep -E '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "}; {printf "  %-16s %s\n", $$1, $$2}'

build: docs ## Build the yumdrake-assistant binary for this machine into bin/
	go build -ldflags "$(LDFLAGS)" -o bin/yumdrake-assistant ./cmd/yumdrake-assistant

docs: ## Copy the user guides from "Yumdrake Docs" into internal/docs/content/ for embedding
	@set -euo pipefail; \
	mkdir -p internal/docs/content/how-to; \
	cp "$(DOCS_SOURCE)"/how-to/*.md internal/docs/content/how-to/; \
	for page in yaml-reference concepts troubleshooting faq; do \
		cp "$(DOCS_SOURCE)/$$page.md" internal/docs/content/; \
	done

lint: ## Check gofmt, go vet and golangci-lint
	@command -v golangci-lint >/dev/null 2>&1 || { \
		echo "golangci-lint is not on PATH. Install it: brew install golangci-lint (https://golangci-lint.run/welcome/install/)" >&2; \
		exit 2; }
	@unformatted="$$(gofmt -l .)"; \
	if [ -n "$$unformatted" ]; then \
		echo "gofmt reports unformatted files (run gofmt -w on them):" >&2; \
		echo "$$unformatted" >&2; \
		exit 1; \
	fi
	go vet ./...
	golangci-lint run

test: ## Run the unit tests with the race detector
	go test -race ./...

test-integration: ## Run the integration tests (need YUMDRAKE_TEST_DATABASE_URL)
	go test -race -count=1 -tags integration ./...

live-check: ## Manual only, never in CI: call each named real provider once with a streamed tool call (costs tokens)
	go run ./cmd/livecheck
