FROM golang:1.27.5-alpine3.25@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/sandbox-broker ./cmd/sandbox-broker
COPY internal/sandboxbroker ./internal/sandboxbroker
# The Factory Housekeeper scheduler (ADR-0013) ships in this image: it talks to the broker's housekeeper socket and
# holds no docker.sock. The compose service `housekeeper-scheduler` overrides the entrypoint.
COPY cmd/housekeeper-scheduler ./cmd/housekeeper-scheduler
COPY internal/housekeeper ./internal/housekeeper
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/sandbox-broker ./cmd/sandbox-broker && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/housekeeper-scheduler ./cmd/housekeeper-scheduler

FROM alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
# `apk upgrade` pulls security fixes published after the pinned base digest (the CI image scan gates this).
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates
COPY --from=builder /out/sandbox-broker /usr/local/bin/sandbox-broker
COPY --from=builder /out/housekeeper-scheduler /usr/local/bin/housekeeper-scheduler
# Non-root broker (uid 1000 matches sandbox/Hermes uid so per-task workspace dirs are accessible).
# Supplementary groups (host docker GID, broker socket GID) come from compose `group_add`.
# Directories are pre-created so first-use named volumes inherit uid 1000 ownership.
RUN adduser -D -u 1000 broker && \
    mkdir -p /run/sandbox-broker /run/housekeeper-broker /var/lib/aitown/workspaces /var/lib/housekeeper-scheduler && \
    chown 1000:1000 /run/sandbox-broker /run/housekeeper-broker /var/lib/aitown/workspaces /var/lib/housekeeper-scheduler
USER 1000:1000
ENTRYPOINT ["/usr/local/bin/sandbox-broker"]
