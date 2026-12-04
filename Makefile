SHELL := /bin/sh

# Auto-detect Go toolchain >= 1.23 on PATH, or fall back to downloaded Go toolchain in GOPATH/pkg/mod
GO_ON_PATH := $(shell command -v go 2>/dev/null)
GO_VER_OK := $(shell if command -v go >/dev/null 2>&1; then \
	v=$$(go env GOVERSION 2>/dev/null | sed 's/^go//'); \
	maj=$$(echo "$$v" | cut -d. -f1); min=$$(echo "$$v" | cut -d. -f2); \
	[ "$$maj" -gt 1 ] 2>/dev/null || ( [ "$$maj" -eq 1 ] && [ "$$min" -ge 23 ] ) 2>/dev/null && echo yes; \
fi)
GO_TOOLCHAIN := $(lastword $(sort $(wildcard $(HOME)/go/pkg/mod/golang.org/toolchain@*/bin/go)))

ifeq ($(GO_VER_OK),yes)
  GO_BIN := $(GO_ON_PATH)
else ifneq ($(GO_TOOLCHAIN),)
  GO_BIN := $(GO_TOOLCHAIN)
else
  GO_BIN := go
endif

.PHONY: backend ui demo collector build test benchmark stimulant-benchmark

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

benchmark:
	cd services/core && $(GO_BIN) run ./cmd/benchmark

stimulant-benchmark:
	cd services/core && $(GO_BIN) run ./cmd/benchmark -stimulant-eval -export-json ../../papers/stimulant_pk_benchmark.json -export-csv ../../papers/stimulant_pk_evening_metrics.csv
