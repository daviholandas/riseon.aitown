# The agent runtime (docs/v2/agent-runtime.md): the runtime API for the dispatcher, one process per run and the
# sandbox tools. It has no network, no login, no docker.sock and no project files.
# Build context: repository root.
FROM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/agent-runtime ./cmd/agent-runtime
# The whole package tree: connectors, host client and sandbox adapter live under internal/agentrt.
COPY internal/agentrt ./internal/agentrt
COPY internal/redact ./internal/redact
COPY factory/schemas ./factory/schemas
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/agent-runtime ./cmd/agent-runtime

FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
# `apk upgrade` pulls security fixes published after the pinned base digest (the CI image scan gates this).
RUN apk upgrade --no-cache && \
    adduser -D -u 1000 agent && \
    mkdir -p /run/agent-runtime /run/agent-host /var/lib/aitown/agent-runtime /opt/aitown/factory && \
    chown 1000:1000 /run/agent-runtime /run/agent-host /var/lib/aitown/agent-runtime
COPY --from=builder /out/agent-runtime /usr/local/bin/agent-runtime
# The role profiles and the JSON schemas of their answers, read-only.
COPY factory/profiles /opt/aitown/factory/profiles
COPY factory/schemas /opt/aitown/factory/schemas
ENV GOMEMLIMIT=64MiB
USER 1000:1000
ENTRYPOINT ["/usr/local/bin/agent-runtime"]
