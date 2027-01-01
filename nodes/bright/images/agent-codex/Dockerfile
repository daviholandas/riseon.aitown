# Codex CLI, unmodified, with agent-host: pinned by version and by the SHA-512 integrity of the npm tarball
# published by OpenAI for that version (same pins as the proof, docs/v2/agent-clis.md). The download happens in a
# throwaway stage so curl never stays in the image.
# Build context: repository root.
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS cli

ARG VERSION=0.180.0
# npm dist.integrity of @openai/codex@${VERSION}-linux-x64
ARG INTEGRITY=sha512-J4NDVus5omTCK+onN+a8KFUcXmP2ddc3FB/FPikrGQfIU5eJyMZ/5gu5bvp49+9pbbvx2YwO6VDMqmT+arcyQg==

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl openssl \
 && rm -rf /var/lib/apt/lists/*

RUN curl -fsSL -o /tmp/codex.tgz \
      "https://registry.npmjs.org/@openai/codex/-/codex-${VERSION}-linux-x64.tgz" \
 && printf '%s' "${INTEGRITY}" | sed 's/^sha512-//' | base64 -d > /tmp/codex.sha512 \
 && openssl dgst -sha512 -binary /tmp/codex.tgz | cmp - /tmp/codex.sha512 \
 && mkdir -p /opt/codex \
 && tar xzf /tmp/codex.tgz -C /opt/codex --strip-components=1 \
      package/vendor/x86_64-unknown-linux-musl \
 && rm -f /tmp/codex.tgz /tmp/codex.sha512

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
 && ln -s /opt/codex/vendor/x86_64-unknown-linux-musl/bin/codex /usr/local/bin/codex
COPY --from=cli /opt/codex /opt/codex
COPY --from=host /out/agent-host /usr/local/bin/agent-host
COPY --chmod=0644 nodes/bright/agents/clis/codex/agent.json /etc/aitown/agent.json
ENV HOME=/home/agent
USER 1000:1000
WORKDIR /home/agent
ENTRYPOINT ["/usr/local/bin/agent-host"]
