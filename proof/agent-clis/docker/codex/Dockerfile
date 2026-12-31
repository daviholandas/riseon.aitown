# Codex CLI, unmodified, pinned by version and by the SHA-512 integrity of the
# npm tarball published by OpenAI for that version.
# Build context: proof/agent-clis
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c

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
 && ln -s /opt/codex/vendor/x86_64-unknown-linux-musl/bin/codex /usr/local/bin/codex \
 && rm -f /tmp/codex.tgz /tmp/codex.sha512

# Our own MCP bridge: forwards MCP stdio to the tool server of the driver.
COPY build/mcp-bridge /usr/local/bin/mcp-bridge

RUN useradd -u 1000 -m -d /home/agent -s /bin/bash agent
ENV HOME=/home/agent \
    PATH=/opt/codex/vendor/x86_64-unknown-linux-musl/codex-path:/usr/local/bin:/usr/bin:/bin
USER agent
WORKDIR /home/agent
