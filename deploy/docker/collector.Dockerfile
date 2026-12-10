# BetaDaemon collector service (Go ingestion workers, :8081) — multi-stage build.
#
# Build from the REPOSITORY ROOT so the shared root .dockerignore applies:
#   docker build -f deploy/docker/collector.Dockerfile -t betadaemon-collector:latest .
#
# Runtime contract:
#   - listens on :8081 (hard-coded in services/collector/main.go)
#   - reads DEXCOM_USERNAME/PASSWORD, GLOOKO_USERNAME/PASSWORD,
#     GLOOKO_BASAL_TELEMETRY, GOOGLE_HEALTH_POLL_LOOKBACK (default 15m),
#     GOOGLE_HEALTH_HR_PROBE, GOOGLE_HEALTH_SLEEP
#   - writes directly to the shared SQLite DB (BETADAEMON_DB_PATH); there is
#     NO core-API-URL env var — the collector never calls the core service,
#     it shares the /data volume instead.
#
# Google OAuth credentials are FILE-BASED: loadOAuthConfig() looks for
#   ../../credentials.json then ./credentials.json relative to the working
#   directory. With WORKDIR=/app, mount the credentials file at
#   /app/credentials.json (e.g. a bind mount or a composed volume).
#   Never bake credentials into the image.
FROM golang:1.26-alpine AS build

RUN apk add --no-cache gcc musl-dev

ENV GOWORK=off CGO_ENABLED=1

# Copy shared local modules referenced via `replace betadaemon/pkg/... => ../../pkg/...`
COPY pkg/dbschema/ /src/pkg/dbschema/
COPY pkg/delivery/ /src/pkg/delivery/
COPY pkg/glucose/ /src/pkg/glucose/

WORKDIR /src/services/collector

COPY services/collector/go.mod services/collector/go.sum ./
RUN go mod download

COPY services/collector/ ./
RUN go build -trimpath -ldflags="-s -w" -o /out/betadaemon_collector .

FROM alpine:3.20

RUN apk add --no-cache ca-certificates tzdata \
    && mkdir -p /data

COPY --from=build /out/betadaemon_collector /usr/local/bin/betadaemon_collector

WORKDIR /app

# DB_PATH is set alongside BETADAEMON_DB_PATH for symmetry with core;
# the collector itself only reads BETADAEMON_DB_PATH.
ENV BETADAEMON_DB_PATH=/data/betadaemon.db \
    DB_PATH=/data/betadaemon.db \
    GOOGLE_HEALTH_POLL_LOOKBACK=15m \
    GOOGLE_HEALTH_SLEEP=1

EXPOSE 8081

CMD ["betadaemon_collector"]