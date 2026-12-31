# Antigravity CLI (agy), unmodified, pinned by version and by the SHA-512 that
# Google's release manifest publishes for that version.
# Build context: proof/agent-clis
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c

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

# Our own MCP bridge: forwards MCP stdio to the tool server of the driver.
COPY build/mcp-bridge /usr/local/bin/mcp-bridge

RUN useradd -u 1000 -m -d /home/agent -s /bin/bash agent
ENV HOME=/home/agent
USER agent
WORKDIR /home/agent
