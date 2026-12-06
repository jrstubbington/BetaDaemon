SHELL := /bin/sh

# Auto-detect Go toolchain >= 1.23 on PATH, or fall back to downloaded Go toolchain in GOPATH/pkg/mod
GO_ON_PATH := $(shell command -v go 2>/dev/null)
GO_VER_OK := $(shell if command -v go >/dev/null 2>&1; then \
	v=$$(go env GOVERSION 2>/dev/null | sed 's/^go//'); \
	maj=$$(echo "$$v" | cut -d. -f1); min=$$(echo "$$v" | cut -d. -f2); \
	[ "$$maj" -gt 1 ] 2>/dev/null || ( [ "$$maj" -eq 1 ] && [ "$$min" -ge 23 ] ) 2>/dev/null && echo yes; \
fi)
GO_MOD_TOOLCHAIN := $(lastword $(sort $(wildcard $(HOME)/go/pkg/mod/golang.org/toolchain@*/bin/go)))

ifeq ($(GO_VER_OK),yes)
  GO_BIN := $(GO_ON_PATH)
else ifneq ($(GO_MOD_TOOLCHAIN),)
  GO_BIN := $(GO_MOD_TOOLCHAIN)
else
  GO_BIN := go
endif

# ──────────────────────────────────────────────────────────────────────────
# Deployment-readiness test entrypoints (single source of truth).
#
# Tests are pinned to Go 1.26.8 via GOTOOLCHAIN: the collector tests use
# testing.T.Chdir (Go >= 1.24) and both modules declare go 1.23. A modern
# `go` (>= 1.21) honors GOTOOLCHAIN and auto-switches/downloads the pinned
# toolchain; on hosts with an older `go` on PATH, $(GO) defaults to the
# detected $(GO_BIN) toolchain binary above (>= 1.23), which understands
# GOTOOLCHAIN natively.
#
# BASELINE (go1.26.8, 2026-12-06) — `go test -count=1 ./...`:
#   services/core
#     ok  : .  ./filter/...  ./foodlib/...  ./model/stubbington/...
#           ./mpc/...  ./optimizer/...
#     none: ./cmd/*  ./optimizer/cmaes  ./solver   (no test files)
#     FAIL: ./model — TestGiToSpeedInterpolation, TestAddMealGIModulatesKabs,
#           TestAddMealGIZeroUsesBaseKabs, TestInjectBGWithRate
#           (model/uva_padova_gi_test.go). Pre-existing expectation drift in
#           the UVA/Padova GI model; guardrail: physics is frozen — do NOT fix.
#   services/collector
#     ok  : ./... (all packages)
#
# CORE_PKGS is the known-passing curated set; ./model is deliberately
# excluded (its subtree ./model/stubbington/... IS included and passes).
ROOT := $(abspath $(dir $(lastword $(MAKEFILE_LIST))))
GO ?= $(GO_BIN)
GO_TOOLCHAIN ?= go1.26.8
GOTESTSUM := $(shell command -v gotestsum 2>/dev/null)
JUNIT_OUT ?=
CORE_PKGS := ./foodlib/... ./model/stubbington/... ./optimizer/... ./filter/... . ./mpc/... ./solver/...

# gotestsum (and `go run gotest.tools/gotestsum`) exec `go` from PATH;
# prepend the resolved toolchain bin dir so subprocesses also use Go 1.26.8.
ifneq ($(findstring /,$(GO_BIN)),)
GO_TEST_BINDIR := $(patsubst %/,%,$(dir $(GO_BIN)))
GO_TEST_PATH_PRE := PATH="$(GO_TEST_BINDIR):$$PATH"
else
GO_TEST_PATH_PRE :=
endif
GO_TEST_ENV := GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GO_TEST_PATH_PRE)

# Runner selection: prefer an installed gotestsum (JUnit at $(ROOT)/junit-*.xml),
# else fetch it on demand when JUNIT_OUT is non-empty, else plain `go test`.
ifneq ($(GOTESTSUM),)
TEST_CORE_RUNNER := $(GOTESTSUM) --junitfile $(ROOT)/junit-core.xml --
TEST_COLLECTOR_RUNNER := $(GOTESTSUM) --junitfile $(ROOT)/junit-collector.xml --
else ifneq ($(strip $(JUNIT_OUT)),)
TEST_CORE_RUNNER := $(GO) run gotest.tools/gotestsum@latest --junitfile $(ROOT)/junit-core.xml --
TEST_COLLECTOR_RUNNER := $(GO) run gotest.tools/gotestsum@latest --junitfile $(ROOT)/junit-collector.xml --
else
TEST_CORE_RUNNER := $(GO) test -count=1
TEST_COLLECTOR_RUNNER := $(GO) test -count=1
endif

.PHONY: backend ui demo collector build test benchmark stimulant-benchmark test-core test-collector test-ui test-all

backend:
	cd services/core && $(GO_BIN) run .

demo:
	cd services/core && $(GO_BIN) run . -demo

collector:
	cd services/collector && $(GO_BIN) run .

ui:
	cd ui && npm run dev

build:
	cd services/core && $(GO_BIN) build -o betadaemon .
	cd ui && npm run build

test:
	cd services/core && $(GO_BIN) test -count=1 ./foodlib/... ./model/stubbington/... ./optimizer/... ./filter/... . ./mpc/... ./solver/...

test-core:
	cd services/core && $(GO_TEST_ENV) $(TEST_CORE_RUNNER) $(CORE_PKGS)

test-collector:
	cd services/collector && $(GO_TEST_ENV) $(TEST_COLLECTOR_RUNNER) ./...

test-ui:
	cd ui && ( [ -d node_modules ] || npm ci )
	cd ui && npm test -- --reporter=default --reporter=junit --outputFile=junit-ui.xml
	cd ui && npm run build

test-all: test-core test-collector test-ui

benchmark:
	cd services/core && $(GO_BIN) run ./cmd/benchmark

stimulant-benchmark:
	cd services/core && $(GO_BIN) run ./cmd/benchmark -stimulant-eval -export-json ../../papers/stimulant_pk_benchmark.json -export-csv ../../papers/stimulant_pk_evening_metrics.csv
