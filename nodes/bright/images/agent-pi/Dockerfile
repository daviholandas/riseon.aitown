# pi (earendil-works/pi, MIT), unmodified, with agent-host: pinned by version and by the SHA-256 of the release
# archive, as listed in the SHA256SUMS of that release.
# pi has no login and no home volume: each run gets a private directory as HOME and its provider table written into
# it, pointing at the pi credential gateway instance (connector/pi). The download happens in a throwaway stage so
# curl never stays in the image.
# Build context: repository root.
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS cli

ARG VERSION=1.12.0
ARG SHA256=993e539ef8b49a0b90e6ea2bf343521af1f340917e4bbeef66c30b71711a0966

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/*

RUN set -eu; \
    curl -fsSL -o /tmp/pi.tar.gz "https://github.com/earendil-works/pi/releases/download/v${VERSION}/pi-linux-x64.tar.gz"; \
    printf '%s  %s\n' "${SHA256}" /tmp/pi.tar.gz | sha256sum -c -; \
    mkdir /opt/pi; \
    tar -xzf /tmp/pi.tar.gz -C /opt --no-same-owner --no-same-permissions; \
    rm /tmp/pi.tar.gz; \
    test "$(HOME=/tmp/home PI_OFFLINE=1 /opt/pi/pi --version)" = "${VERSION}"; \
    rm -rf /tmp/home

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
# Made here: COPY --chmod would give a directory it creates the mode of the file, and nobody could enter it.
RUN mkdir -p /usr/local/lib/aitown
COPY --from=cli /opt/pi /opt/pi
RUN ln -s /opt/pi/pi /usr/local/bin/pi && chmod -R a+rX,go-w /opt/pi
COPY --from=host /out/agent-host /usr/local/bin/agent-host
COPY --chmod=0644 nodes/bright/images/agent-pi/guard.js /usr/local/lib/aitown/pi-guard.js
COPY --chmod=0644 nodes/bright/agents/clis/pi/agent.json /etc/aitown/agent.json
ENV HOME=/home/agent
USER 1000:1000
WORKDIR /home/agent
ENTRYPOINT ["/usr/local/bin/agent-host"]
