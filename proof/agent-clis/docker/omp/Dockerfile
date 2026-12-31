# omp (Oh My Pi), unmodified, pinned by version. The checksum comes from the
# release manifest signed by Stencil Labs; the build verifies the signature with
# the public key pinned in the official installer and then the SHA-256 of the
# binary against the value pinned here.
# Build context: proof/agent-clis
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c

ARG VERSION=19.9.1
ARG TARGET=linux-x86_64
ARG BINARY=omp-linux-x64
# sha256 of the "file" line of the signed manifest for ${VERSION} / ${TARGET}
ARG SHA256=5a6c34dd6c44b823592db6e1d01814e6faa1350ca3789dbe800abf4ff6ea6e46
ARG BUILD_URL=https://build.stencil.so

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl openssl jq \
 && rm -rf /var/lib/apt/lists/*

COPY docker/omp/stencil-release-key.pub /tmp/key.pem

RUN set -eu; \
    base="${BUILD_URL}/web/omp/${VERSION}"; \
    curl -fsSL "${base}/omp-build-manifest.txt" > /tmp/manifest; \
    curl -fsSL "${base}/omp-build-manifest.txt.sig" > /tmp/manifest.sig; \
    { printf 'stencil.build-manifest.v1\n'; cat /tmp/manifest; } > /tmp/message; \
    openssl dgst -sha256 -verify /tmp/key.pem -signature /tmp/manifest.sig /tmp/message; \
    signed="$(awk -v t="${TARGET}" -v b="${BINARY}" '$1=="file" && $4==t && $5==b {print $2}' /tmp/manifest)"; \
    [ -n "$signed" ] || { echo "no signed checksum for ${BINARY}"; exit 1; }; \
    [ "$signed" = "${SHA256}" ] || { echo "signed checksum $signed differs from pinned ${SHA256}"; exit 1; }; \
    url="$(curl -fsSL "${BUILD_URL}/api/products/omp/versions/${VERSION}/${TARGET}" | jq -r '.download')"; \
    curl -fsSL -o /usr/local/bin/omp "$url"; \
    printf '%s  %s\n' "${SHA256}" /usr/local/bin/omp | sha256sum -c -; \
    chmod 0755 /usr/local/bin/omp; \
    rm -f /tmp/manifest /tmp/manifest.sig /tmp/message /tmp/key.pem

# Our own MCP bridge: forwards MCP stdio to the tool server of the driver.
COPY build/mcp-bridge /usr/local/bin/mcp-bridge

RUN useradd -u 1000 -m -d /home/agent -s /bin/bash agent
ENV HOME=/home/agent
USER agent
WORKDIR /home/agent
