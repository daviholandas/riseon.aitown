# Multi-stack gVisor (runsc) worker sandbox image for engineer & reviewer tasks.
FROM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS cli-builder

ENV CGO_ENABLED=0 GOTOOLCHAIN=local
WORKDIR /src
COPY nodes/bright/images/sandbox-base/tools/go.mod nodes/bright/images/sandbox-base/tools/go.sum ./
RUN go mod download && go mod verify

# Build with the patched Go standard library and the modules locked for this image.
RUN --network=none set -eu; \
    gh_version="$(go list -mod=readonly -m -f '{{.Version}}' github.com/cli/cli/v2)"; \
    gitleaks_version="$(go list -mod=readonly -m -f '{{.Version}}' github.com/zricethezav/gitleaks/v8)"; \
    go build -mod=readonly -trimpath -ldflags "-s -w -X github.com/cli/cli/v2/internal/build.Version=${gh_version#v}" -o /out/gh github.com/cli/cli/v2/cmd/gh; \
    go build -mod=readonly -trimpath -ldflags "-s -w -X github.com/zricethezav/gitleaks/v8/version.Version=${gitleaks_version#v}" -o /out/gitleaks github.com/zricethezav/gitleaks/v8

FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979

SHELL ["/bin/bash", "-euo", "pipefail", "-c"]

ARG MISE_VERSION=2026.12.19
ARG MISE_SHA256=7fee46c8757c9f54917b913f79658f9861b0f9fe02034c415277c94a6958fcf9

# `apt-get upgrade` pulls security fixes published after the pinned base digest (the CI image scan gates this).
RUN DEBIAN_FRONTEND=noninteractive apt-get update && \
    apt-get upgrade -y && \
    apt-get install -y --no-install-recommends \
      bash \
      build-essential \
      ca-certificates \
      curl \
      git \
      gzip \
      jq \
      libicu76 \
      libssl-dev \
      pkg-config \
      tar \
      unzip \
      xz-utils \
      zlib1g && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

RUN tmpdir="$(mktemp -d)"; \
    trap 'rm -rf "${tmpdir}"' EXIT; \
    curl -fsSL --retry 3 --max-time 300 -o "${tmpdir}/mise.tar.gz" \
      "https://github.com/jdx/mise/releases/download/v${MISE_VERSION}/mise-v${MISE_VERSION}-linux-x64.tar.gz"; \
    echo "${MISE_SHA256}  ${tmpdir}/mise.tar.gz" | sha256sum -c -; \
    mkdir -p "${tmpdir}/mise"; \
    tar -xzf "${tmpdir}/mise.tar.gz" -C "${tmpdir}/mise" mise/bin/mise; \
    install -m 0755 "${tmpdir}/mise/mise/bin/mise" /usr/local/bin/mise

COPY --from=cli-builder /out/gh /out/gitleaks /usr/local/bin/

# Git HTTPS credential helper wired through /etc/gitconfig so git reads the per-exec role token directly
# (GITHUB_TOKEN for github.com) without storing anything on disk.
RUN cat <<'EOF' > /usr/local/bin/aitown-git-credential
#!/usr/bin/env bash
set -euo pipefail
[[ "${1:-}" == "get" ]] || exit 0
proto="" host=""
while IFS='=' read -r k v; do
  case "$k" in
    protocol) proto="$v" ;;
    host) host="$v" ;;
    "") break ;;
  esac
done
[[ "$proto" == "https" && -n "$host" ]] || exit 0
host_lc="${host,,}"
if [[ "$host_lc" == "github.com" && -n "${GITHUB_TOKEN:-}" ]]; then
  printf 'username=x-access-token\npassword=%s\n' "$GITHUB_TOKEN"
fi
EOF
RUN chmod 0755 /usr/local/bin/aitown-git-credential && \
    printf '[credential]\n\thelper = /usr/local/bin/aitown-git-credential\n' > /etc/gitconfig && \
    chmod 0644 /etc/gitconfig

COPY nodes/bright/sandbox/mise.toml /etc/aitown/sandbox-mise.toml
RUN chmod 0644 /etc/aitown/sandbox-mise.toml

RUN cat <<'EOF' > /usr/local/bin/aitown-toolchains-sync
#!/usr/bin/env bash
set -euo pipefail
if [[ ! -w /toolchains ]]; then
  echo "ERROR: /toolchains is not writable by uid $(id -u)" >&2
  exit 1
fi
mkdir -p \
  /toolchains/cache/mise \
  /toolchains/cache/go \
  /toolchains/cache/go-build \
  /toolchains/cache/cargo \
  /toolchains/cache/nuget \
  /toolchains/cache/gradle \
  /toolchains/cache/uv \
  /toolchains/cache/pnpm \
  /toolchains/cache/npm \
  /toolchains/cache/bun \
  /toolchains/rustup \
  /toolchains/shims
# Serialize installations: extraction/build peaks must fit the bounded init container.
mise install --jobs 1 -y
if [[ "$(id -u)" -eq 0 ]]; then
  chown -R 1000:1000 /toolchains
fi
EOF
RUN chmod 0755 /usr/local/bin/aitown-toolchains-sync

RUN groupadd --gid 1000 agent && \
    useradd --uid 1000 --gid 1000 --create-home --home-dir /home/agent --shell /bin/bash agent && \
    mkdir -p /workspaces /toolchains /home/agent/.local/share/mise /home/agent/.cache/mise && \
    chown -R 1000:1000 /workspaces /toolchains /home/agent

ENV HOME=/home/agent \
    MISE_DATA_DIR=/toolchains \
    MISE_CACHE_DIR=/toolchains/cache/mise \
    MISE_GLOBAL_CONFIG_FILE=/etc/aitown/sandbox-mise.toml \
    MISE_TRUSTED_CONFIG_PATHS=/etc/aitown:/workspaces \
    GOTMPDIR=/home/agent \
    GOPATH=/toolchains/cache/go \
    GOCACHE=/toolchains/cache/go-build \
    CARGO_HOME=/toolchains/cache/cargo \
    RUSTUP_HOME=/toolchains/rustup \
    CARGO_BUILD_JOBS=2 \
    DOTNET_EnableWriteXorExecute=0 \
    DOTNET_CLI_TELEMETRY_OPTOUT=1 \
    DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE=true \
    DOTNET_NOLOGO=1 \
    NUGET_PACKAGES=/toolchains/cache/nuget \
    JAVA_TOOL_OPTIONS=-XX:MaxRAMPercentage=65.0 \
    GRADLE_USER_HOME=/toolchains/cache/gradle \
    UV_CACHE_DIR=/toolchains/cache/uv \
    PNPM_STORE_DIR=/toolchains/cache/pnpm \
    NPM_CONFIG_CACHE=/toolchains/cache/npm \
    BUN_INSTALL_CACHE_DIR=/toolchains/cache/bun \
    PATH="/toolchains/shims:/toolchains/cache/cargo/bin:/home/agent/.local/share/mise/shims:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

WORKDIR /workspaces
USER 1000:1000
