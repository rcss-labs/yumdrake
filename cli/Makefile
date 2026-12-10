# The yumdrake command-line client. This module stands alone: everything its CI and its release need is in this
# folder, so only a change here runs them.
SHELL := /bin/bash

MODULE := github.com/rcss-labs/yumdrake/cli
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -X $(MODULE)/internal/version.Version=$(VERSION) -X $(MODULE)/internal/version.Commit=$(COMMIT)
DIST_TARGETS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

.DEFAULT_GOAL := help
.PHONY: help build dist lint test

help: ## List available targets
	@grep -E '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "}; {printf "  %-8s %s\n", $$1, $$2}'

build: ## Build the yumdrake binary for this machine into bin/
	go build -ldflags "$(LDFLAGS)" -o bin/yumdrake ./cmd/yumdrake

dist: ## Cross-compile for Linux and macOS (amd64, arm64) into dist/ as tar.gz archives with checksums.txt
	@rm -rf dist
	@mkdir -p dist
	@set -euo pipefail; \
	for target in $(DIST_TARGETS); do \
		os="$${target%/*}"; arch="$${target#*/}"; \
		name="yumdrake_$${os}_$${arch}"; \
		mkdir -p "dist/$$name"; \
		CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" go build -trimpath -ldflags "$(LDFLAGS)" -o "dist/$$name/yumdrake" ./cmd/yumdrake; \
		tar -C dist -czf "dist/$$name.tar.gz" "$$name"; \
		rm -rf "dist/$$name"; \
	done; \
	cd dist && { command -v sha256sum >/dev/null 2>&1 && sha256sum yumdrake_* || shasum -a 256 yumdrake_*; } > checksums.txt
	@cat dist/checksums.txt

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
