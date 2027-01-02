FROM node:22.24.0-alpine3.25@sha256:83d923b3c7447fd998cbada9d918d67f64efc7375a104f4ce681f0e8cd496400 AS dashboard

WORKDIR /dashboard
COPY web/dashboard/package.json web/dashboard/package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund
COPY web/dashboard/index.html web/dashboard/styles.css web/dashboard/tsconfig.json web/dashboard/vite.config.ts ./
COPY web/dashboard/js ./js
COPY web/dashboard/src ./src
COPY web/dashboard/public ./public
RUN npm run build

FROM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/dispatcher ./cmd/dispatcher
COPY factory/schemas ./factory/schemas
COPY internal/dispatch ./internal/dispatch
COPY internal/redact ./internal/redact
COPY internal/board ./internal/board
COPY internal/tgview ./internal/tgview
COPY internal/fsx ./internal/fsx
COPY internal/store ./internal/store
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/dispatcher ./cmd/dispatcher

FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates git && \
    adduser -D -u 1000 dispatcher && \
    mkdir -p /var/lib/aitown/dispatcher /run/hermes-runner /workspaces /srv/dashboard && \
    chown 1000:1000 /var/lib/aitown/dispatcher /run/hermes-runner /workspaces
COPY --from=builder /out/dispatcher /usr/local/bin/dispatcher
COPY --from=dashboard /dashboard/dist/ /srv/dashboard/
USER 1000:1000
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/dispatcher"]
