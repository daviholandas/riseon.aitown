# omp (Oh My Pi), unmodified, with agent-host: pinned by version. The checksum comes from the release manifest
# signed by Stencil Labs; the build verifies the signature with the public key pinned in the official installer
# and then the SHA-256 of the binary against the value pinned here (same pins as the proof, docs/v2/agent-clis.md).
# omp has no login and no home volume: each run gets a private directory as HOME and its provider table written
# into it, pointing at the omp credential gateway instance (connector/omp). The download happens in a throwaway
# stage so curl never stays in the image.
# Build context: repository root.
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS cli

ARG VERSION=19.9.1
ARG TARGET=linux-x86_64
ARG BINARY=omp-linux-x64
# sha256 of the "file" line of the signed manifest for ${VERSION} / ${TARGET}
ARG SHA256=5a6c34dd6c44b823592db6e1d01814e6faa1350ca3789dbe800abf4ff6ea6e46
ARG BUILD_URL=https://build.stencil.so

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl openssl jq \
 && rm -rf /var/lib/apt/lists/*

COPY nodes/bright/images/agent-omp/stencil-release-key.pub /tmp/key.pem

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

# omp is one file that unpacks a 160 MB native library into its home at the first start. The home of a run is a small
# tmpfs without execution, so the library is unpacked here and PI_NATIVES_DIR (agent.json) points at it.
RUN set -eu; \
    mkdir /opt/omp-natives; \
    HOME=/tmp/home PI_NATIVES_DIR=/opt/omp-natives timeout 60 /usr/local/bin/omp acp --profile build < /dev/null; \
    test -n "$(find /opt/omp-natives -name '*.node' -size +1M)"; \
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
COPY --from=cli /usr/local/bin/omp /usr/local/bin/omp
COPY --from=cli /opt/omp-natives /opt/omp-natives
COPY --from=host /out/agent-host /usr/local/bin/agent-host
# omp prints "omp/19.9.1"; the host reads a version after a space, so the image gives it "omp 19.9.1".
COPY --chmod=0755 nodes/bright/images/agent-omp/omp-version /usr/local/bin/omp-version
COPY --chmod=0644 nodes/bright/agents/clis/omp/agent.json /etc/aitown/agent.json
ENV HOME=/home/agent
USER 1000:1000
WORKDIR /home/agent
ENTRYPOINT ["/usr/local/bin/agent-host"]
