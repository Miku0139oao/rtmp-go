# syntax=docker/dockerfile:1

# ---- Stage 1: build the WebUI (Svelte 5 + Vite + Tailwind CSS v4) ----
FROM node:22-bookworm-slim AS web
WORKDIR /src/web
RUN corepack enable && corepack prepare pnpm@10.12.3 --activate
COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

# ---- Stage 2: build the single static Go binary with the WebUI embedded ----
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/api/dist ./internal/api/dist
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_TIME=unknown
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildTime=${BUILD_TIME}" \
    -o /out/rtmp-relay ./cmd/server

# ---- Stage 3: minimal runtime image (non-root) ----
FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 rtmp-relay \
    && adduser -S -D -H -u 10001 -G rtmp-relay -h /var/lib/rtmp-relay rtmp-relay \
    && mkdir -p /var/lib/rtmp-relay /certs \
    && chown rtmp-relay:rtmp-relay /var/lib/rtmp-relay

COPY --from=build /out/rtmp-relay /usr/local/bin/rtmp-relay

# Inside a container the HTTP listener must bind all interfaces so published
# ports work; docker-compose maps it to 127.0.0.1 on the host.
ENV HTTP_ADDR=0.0.0.0:8080 \
    DB_PATH=/var/lib/rtmp-relay/rtmp-relay.db

USER 10001:10001
WORKDIR /var/lib/rtmp-relay
EXPOSE 1936 8080
VOLUME ["/var/lib/rtmp-relay"]

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/rtmp-relay"]
