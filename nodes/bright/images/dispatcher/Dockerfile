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
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/dispatcher ./cmd/dispatcher

FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates git && \
    adduser -D -u 1000 dispatcher && \
    mkdir -p /var/lib/aitown/dispatcher /run/hermes-runner /workspaces /srv/dashboard && \
    chown 1000:1000 /var/lib/aitown/dispatcher /run/hermes-runner /workspaces
COPY --from=builder /out/dispatcher /usr/local/bin/dispatcher
COPY web/dashboard/index.html web/dashboard/styles.css /srv/dashboard/
COPY web/dashboard/js/ /srv/dashboard/js/
USER 1000:1000
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/dispatcher"]
