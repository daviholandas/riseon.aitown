# Claude Code, unmodified, with agent-host: pinned by version and by the SHA-256 Anthropic publishes in the
# release manifest of that version (same pins as the proof, docs/v2/agent-clis.md). The download happens in a
# throwaway stage so curl never stays in the image.
# Build context: repository root.
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS cli

ARG VERSION=2.1.358
# https://downloads.claude.ai/claude-code-releases/${VERSION}/manifest.json -> platforms["linux-x64"].checksum
ARG SHA256=b4867406bbf4053e627d466a46dde08b509962e4f0cd240deefc08ed440617d5

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*

RUN curl -fsSL -o /usr/local/bin/claude \
      "https://downloads.claude.ai/claude-code-releases/${VERSION}/linux-x64/claude" \
 && printf '%s  %s\n' "${SHA256}" /usr/local/bin/claude | sha256sum -c - \
 && chmod 0755 /usr/local/bin/claude

FROM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS host

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/agent-host ./cmd/agent-host
COPY internal/agenthost ./internal/agenthost
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/agent-host ./cmd/agent-host

FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && useradd -u 1000 -m -d /home/agent -s /bin/bash agent \
 && mkdir -p /run/agent/work /etc/aitown && chown 1000:1000 /run/agent /run/agent/work
COPY --from=cli /usr/local/bin/claude /usr/local/bin/claude
COPY --from=host /out/agent-host /usr/local/bin/agent-host
COPY --chmod=0644 nodes/bright/agents/clis/claude/agent.json /etc/aitown/agent.json
ENV HOME=/home/agent \
    DISABLE_AUTOUPDATER=1 \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
USER 1000:1000
WORKDIR /home/agent
ENTRYPOINT ["/usr/local/bin/agent-host"]
