# syntax=docker/dockerfile:1
#
# BetaDaemon core service — three-stage build.
#   1. Build the Vite SPA  -> ui/dist
#   2. Build the Go binary (CGO enabled for mattn/go-sqlite3)
#   3. Minimal debian runtime with binary + SPA bundle
#
# Build context: repository ROOT (docker compose handles this).

########################################
# Stage 1 — UI build (Vite SPA -> dist/)
########################################
FROM node:22-slim AS ui-build
WORKDIR /build

# Layer-cache friendly: install deps first from manifests only.
COPY ui/package.json ui/package-lock.json ./
RUN npm ci

# Full UI source, then build (tsc -b && vite build -> dist/)
COPY ui/ ./
RUN npm run build

########################################
# Stage 2 — Go core binary (CGO for sqlite3)
########################################
FROM golang:1.23-bookworm AS go-build
WORKDIR /src/services/core

# Module downloads first for layer caching.
COPY services/core/go.mod services/core/go.sum ./
RUN go mod download

COPY services/core/ ./

# GOWORK=off: the repo go.work references workspace modules (collector, etc.)
# that are not part of this build context; core has no local module deps.
# CGO is required by github.com/mattn/go-sqlite3 (gcc ships in golang:*-bookworm).
ENV GOWORK=off CGO_ENABLED=1
RUN go build -trimpath -o /out/betadaemon_core .

########################################
# Stage 3 — Runtime
########################################
FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates \
        tzdata \
        curl \
    && rm -rf /var/lib/apt/lists/*

COPY --from=go-build /out/betadaemon_core /usr/local/bin/betadaemon_core

# Stable SPA path; the server reads UI_DIST_PATH (main.go) with this default.
COPY --from=ui-build /build/dist /app/ui/dist

# Default SQLite location; exists even when no volume is mounted so the
# container runs standalone (compose mounts the persistent volume over it).
RUN mkdir -p /data

WORKDIR /app
ENV DB_PATH=/data/betadaemon.db \
    ML_SERVICE_URL=http://ml:8000 \
    UI_DIST_PATH=/app/ui/dist

EXPOSE 8080
CMD ["betadaemon_core"]