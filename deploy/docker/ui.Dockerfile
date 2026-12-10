# BetaDaemon UI (Vite SPA) — multi-stage build: Node builds, nginx serves.
#
# Build from the REPOSITORY ROOT so the shared root .dockerignore applies:
#   docker build -f deploy/docker/ui.Dockerfile -t betadaemon-ui:latest .
#
# The SPA calls same-origin /api/... (ui/src/api.ts, API_BASE defaults to '');
# nginx reverse-proxies /api/ to the core service (see nginx.conf).
FROM node:22-alpine AS build

# Version stamp for the UI update check (dist/version.json + bundled
# VITE_APP_VERSION, consumed by ui/src/hooks/useVersionCheck.ts). CI passes
# the git short SHA via --build-arg BUILD_VERSION (see .gitlab-ci.yml
# build-ui); when unset the UTC build timestamp is used (the build context
# excludes .git/, so no SHA is available inside the image).
ARG BUILD_VERSION=""

WORKDIR /app

COPY ui/package.json ui/package-lock.json ./
RUN npm ci

COPY ui/ .
RUN VITE_APP_VERSION="${BUILD_VERSION:-$(date -u +%Y%m%dT%H%M%SZ)}" npm run build

FROM nginx:1.27-alpine

COPY deploy/docker/nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=build /app/dist /usr/share/nginx/html

EXPOSE 80