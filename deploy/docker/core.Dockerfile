# syntax=docker/dockerfile:1
#
# BetaDaemon core service (Go API, :8080) — consolidated multi-target build.
#
# Build from the REPOSITORY ROOT so pkg/dbschema and the root .dockerignore apply:
#   API-only (behind deploy/docker/ui.Dockerfile + nginx):
#     docker build -f deploy/docker/core.Dockerfile --target api -t betadaemon-core:latest .
#   Standalone (bundled Vite SPA, used by docker-compose.yml):
#     docker build -f deploy/docker/core.Dockerfile --target standalone -t betadaemon-core:latest .
#
# Runtime contract:
#   - SQLite DB lives on the persistent volume at DB_PATH=/data/betadaemon.db
#   - BETADAEMON_DB_PATH mirrors DB_PATH so either env var resolves the DB
#   - Alpine `sqlite` CLI is installed so `make pull-prod-db` can take safe online .backup snapshots.

########################################
# Stage 1 — Go core binary (CGO for sqlite3)
########################################
FROM golang:1.26-alpine AS go-build

RUN apk add --no-cache gcc musl-dev

ENV GOWORK=off CGO_ENABLED=1

# Copy shared local modules referenced via `replace betadaemon/pkg/... => ../../pkg/...`
COPY pkg/dbschema/ /src/pkg/dbschema/
COPY pkg/delivery/ /src/pkg/delivery/
COPY pkg/glucose/ /src/pkg/glucose/

WORKDIR /src/services/core

COPY services/core/go.mod services/core/go.sum ./
RUN go mod download

COPY services/core/ ./
RUN go build -trimpath -ldflags="-s -w" -o /out/betadaemon_core . \
    && go build -trimpath -ldflags="-s -w" -o /out/seed_champion ./cmd/seed_champion \
    && go build -trimpath -ldflags="-s -w" -o /out/backfill_food_matrix ./cmd/backfill_food_matrix \
    && go build -trimpath -ldflags="-s -w" -o /out/backfill_caffeine ./cmd/backfill_caffeine

########################################
# Stage 2 — API runtime (default/K8s target behind nginx UI)
########################################
FROM alpine:3.20 AS api

# sqlite: CLI used by `make pull-prod-db` to take a consistent online
# .backup snapshot of the live WAL-mode database from inside the pod.
RUN apk add --no-cache ca-certificates tzdata sqlite curl \
    && mkdir -p /data

COPY --from=go-build /out/betadaemon_core /usr/local/bin/betadaemon_core
COPY --from=go-build /out/seed_champion /usr/local/bin/seed_champion
COPY --from=go-build /out/backfill_food_matrix /usr/local/bin/backfill_food_matrix
COPY --from=go-build /out/backfill_caffeine /usr/local/bin/backfill_caffeine

WORKDIR /app

ENV DB_PATH=/data/betadaemon.db \
    BETADAEMON_DB_PATH=/data/betadaemon.db \
    UI_DIST_PATH=/app/ui/dist

EXPOSE 8080

CMD ["betadaemon_core"]

########################################
# Stage 3 — UI build (Vite SPA -> dist/)
########################################
FROM node:22-alpine AS ui-build

WORKDIR /build

COPY ui/package.json ui/package-lock.json ./
RUN npm ci

COPY ui/ ./
RUN npm run build

########################################
# Stage 4 — Standalone runtime (API + bundled SPA for docker compose)
########################################
FROM api AS standalone

COPY --from=ui-build /build/dist /app/ui/dist

ENV ML_SERVICE_URL=http://ml:8000
