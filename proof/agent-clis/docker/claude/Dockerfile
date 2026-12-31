# Claude Code, unmodified, pinned by version and by the SHA-256 that Anthropic
# publishes in the release manifest of that version.
# Build context: proof/agent-clis
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c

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

# Our own MCP bridge: forwards MCP stdio to the tool server of the driver.
COPY build/mcp-bridge /usr/local/bin/mcp-bridge

RUN useradd -u 1000 -m -d /home/agent -s /bin/bash agent
ENV HOME=/home/agent \
    DISABLE_AUTOUPDATER=1 \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
USER agent
WORKDIR /home/agent
