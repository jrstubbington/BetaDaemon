# BetaDaemon core service (Go API, :8080) — multi-stage build.
#
# Build from the REPOSITORY ROOT so the shared root .dockerignore applies:
#   docker build -f deploy/docker/core.Dockerfile -t betadaemon-core:latest .
#
# Runtime contract (matches docker-compose.yml):
#   - serves the SPA from UI_DIST_PATH and the JSON API on :8080
#   - SQLite DB lives on the persistent volume at DB_PATH=/data/betadaemon.db
#   - BETADAEMON_DB_PATH mirrors DB_PATH so either env var resolves the DB
#
# NOTE: services/core/Dockerfile (UI+Go+debian, 3-stage) is the existing
# image used by docker-compose.yml and is intentionally left untouched;
# this file is the deployment-readiness variant built from repo root.
FROM golang:1.26-alpine AS build

RUN apk add --no-cache gcc musl-dev

ENV GOWORK=off CGO_ENABLED=1

WORKDIR /src

COPY services/core/go.mod services/core/go.sum ./
RUN go mod download

COPY services/core/ .
RUN go build -trimpath -ldflags="-s -w" -o /out/betadaemon_core .

FROM alpine:3.20

# sqlite: CLI used by `make pull-prod-db` to take a consistent online
# .backup snapshot of the live WAL-mode database from inside the pod.
RUN apk add --no-cache ca-certificates tzdata sqlite \
    && mkdir -p /data

COPY --from=build /out/betadaemon_core /usr/local/bin/betadaemon_core

WORKDIR /app

ENV DB_PATH=/data/betadaemon.db \
    BETADAEMON_DB_PATH=/data/betadaemon.db \
    UI_DIST_PATH=/app/ui/dist

EXPOSE 8080

CMD ["betadaemon_core"]