FROM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/sandbox-broker ./cmd/sandbox-broker
COPY internal/sandboxbroker ./internal/sandboxbroker
COPY internal/fsx ./internal/fsx
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/sandbox-broker ./cmd/sandbox-broker

FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
# `apk upgrade` pulls security fixes published after the pinned base digest (the CI image scan gates this).
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates
COPY --from=builder /out/sandbox-broker /usr/local/bin/sandbox-broker
# Non-root broker (uid 1000 matches sandbox/Hermes uid so per-task workspace dirs are accessible).
# Supplementary groups (host docker GID, broker socket GID) come from compose `group_add`.
# Directories are pre-created so first-use named volumes inherit uid 1000 ownership.
RUN adduser -D -u 1000 broker && \
    mkdir -p /run/sandbox-broker /var/lib/aitown/workspaces && \
    chown 1000:1000 /run/sandbox-broker /var/lib/aitown/workspaces
USER 1000:1000
ENTRYPOINT ["/usr/local/bin/sandbox-broker"]
