FROM scratch AS basemap-cache

FROM node:26-alpine@sha256:0b8e30cad39525bc7475b098af04fae90f37a981945a51bc129288087ec9129f AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci
COPY basemap-assets.manifest.json ./
COPY legal/sprites.txt ./legal/
COPY scripts/fetch-basemap-assets.mjs ./scripts/
RUN --mount=type=bind,from=basemap-cache,target=/tmp/basemap-cache \
    BASEMAP_ASSETS_CACHE_DIR=/tmp/basemap-cache npm run assets:basemap
COPY . .
ARG SKADIA_GIT_COMMIT=unknown
ARG SKADIA_SOURCE_URL
ARG SKADIA_RELEASE
RUN VITE_SKADIA_GIT_COMMIT="$SKADIA_GIT_COMMIT" npm run build

FROM nginx:1.31-alpine@sha256:7fc0fb4af7bf006aeb31aea88069976060f8f0a0a86b667126742cc17f4e31ae

LABEL org.opencontainers.image.title="Skadia frontend"
LABEL org.opencontainers.image.description="Skadia React/Vite frontend served by nginx"
LABEL org.opencontainers.image.licenses="AGPL-3.0-or-later"
LABEL org.opencontainers.image.source="https://github.com/skadia-app/skadia"

COPY --from=build /app/dist /usr/share/nginx/html
COPY nginx.conf /etc/nginx/conf.d/default.conf
COPY nginx-security-headers.conf /etc/nginx/snippets/security-headers.conf
EXPOSE 80

# Liveness probe via busybox wget (alpine ships it; no extra layer needed).
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
    CMD ["wget", "-q", "-O", "/dev/null", "--timeout=2", "http://127.0.0.1/"]
