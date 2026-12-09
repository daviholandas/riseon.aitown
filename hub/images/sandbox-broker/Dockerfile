FROM golang:1.27-alpine@sha256:cf2fc05a29c7c40e7e14c6528ed5ca016d2b82daa1104c8004d9679589c7ed4d AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/sandbox-broker ./cmd/sandbox-broker
COPY internal/sandboxbroker ./internal/sandboxbroker
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/sandbox-broker ./cmd/sandbox-broker

FROM alpine:3.21@sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab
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
