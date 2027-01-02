# Antigravity CLI (agy), unmodified, with agent-host: pinned by version and by the SHA-512 that Google's release
# manifest publishes for that version (same pins as the proof, docs/v2/agent-clis.md). The download happens in a
# throwaway stage so curl never stays in the image.
# Build context: repository root.
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS cli

ARG VERSION=1.6.7
ARG URL=https://storage.googleapis.com/antigravity-public/antigravity-cli/1.6.7-6098544143237120/linux-x64/cli_linux_x64.tar.gz
# sha512 of the payload, from https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json
ARG SHA512=2de21550d8eebf98b21e7c5bbb430dadece3dc66a1ae021cab3feeab2fe42b76fc5729f446f4d7158f645225034b78465dcbdbcda4b7cab20500744de58fba6b

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*

RUN curl -fsSL -o /tmp/agy.tar.gz "${URL}" \
 && printf '%s  %s\n' "${SHA512}" /tmp/agy.tar.gz | sha512sum -c - \
 && tar xzf /tmp/agy.tar.gz -C /tmp antigravity \
 && install -m 0755 /tmp/antigravity /usr/local/bin/agy \
 && rm -f /tmp/agy.tar.gz /tmp/antigravity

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
 && mkdir -p /run/agent/work /etc/aitown && chown 1000:1000 /run/agent /run/agent/work \
 && mkdir -m 0755 /etc/aitown/agy
COPY --from=cli /usr/local/bin/agy /usr/local/bin/agy
COPY --from=host /out/agent-host /usr/local/bin/agent-host
COPY --chmod=0644 nodes/bright/agents/clis/agy/agent.json /etc/aitown/agent.json
# The agent definition and the settings that keep the own tools of agy out. agent-host copies them into the home
# before each run, and the root file system is read-only.
COPY --chmod=0644 nodes/bright/agents/clis/agy/reviewer.md nodes/bright/agents/clis/agy/settings.json /etc/aitown/agy/
ENV HOME=/home/agent
USER 1000:1000
WORKDIR /home/agent
ENTRYPOINT ["/usr/local/bin/agent-host"]
