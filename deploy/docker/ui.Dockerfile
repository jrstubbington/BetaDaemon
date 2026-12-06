# BetaDaemon UI (Vite SPA) — multi-stage build: Node builds, nginx serves.
#
# Build from the REPOSITORY ROOT so the shared root .dockerignore applies:
#   docker build -f deploy/docker/ui.Dockerfile -t betadaemon-ui:latest .
#
# The SPA calls same-origin /api/... (ui/src/api.ts, API_BASE defaults to '');
# nginx reverse-proxies /api/ to the core service (see nginx.conf).
FROM node:22-alpine AS build

WORKDIR /app

COPY ui/package.json ui/package-lock.json ./
RUN npm ci

COPY ui/ .
RUN npm run build

FROM nginx:1.27-alpine

COPY deploy/docker/nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=build /app/dist /usr/share/nginx/html

EXPOSE 80