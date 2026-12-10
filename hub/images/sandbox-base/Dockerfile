# Multi-stack gVisor (runsc) worker sandbox image for engineer & reviewer tasks.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

SHELL ["/bin/bash", "-euo", "pipefail", "-c"]

ARG MISE_VERSION=2026.12.6
ARG MISE_SHA256=073b574ef96a105ce36b0a7cfd714f5f2030b4da6639a5189e08cf95d32377a8
ARG GH_VERSION=2.106.1
ARG GH_SHA256=1bbab1a7006c882dcfb729ea48dd592958b0a681b38da26692018f941955266d
ARG GITLEAKS_VERSION=8.30.1
ARG GITLEAKS_SHA256=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb
# Forgejo CLI used by the engineer/reviewer skills (`tea pulls create`, `tea pr`).
ARG TEA_VERSION=0.16.0
ARG TEA_SHA256=9c142c8a0b31485eea2387031c1c404f12b7141075eb4ffbd7ced49441590636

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
    install -m 0755 "${tmpdir}/mise/mise/bin/mise" /usr/local/bin/mise; \
    curl -fsSL --retry 3 --max-time 300 -o "${tmpdir}/gh.tar.gz" \
      "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_amd64.tar.gz"; \
    echo "${GH_SHA256}  ${tmpdir}/gh.tar.gz" | sha256sum -c -; \
    mkdir -p "${tmpdir}/gh"; \
    tar -xzf "${tmpdir}/gh.tar.gz" -C "${tmpdir}/gh" "gh_${GH_VERSION}_linux_amd64/bin/gh"; \
    install -m 0755 "${tmpdir}/gh/gh_${GH_VERSION}_linux_amd64/bin/gh" /usr/local/bin/gh; \
    curl -fsSL --retry 3 --max-time 300 -o "${tmpdir}/gitleaks.tar.gz" \
      "https://github.com/gitleaks/gitleaks/releases/download/v${GITLEAKS_VERSION}/gitleaks_${GITLEAKS_VERSION}_linux_x64.tar.gz"; \
    echo "${GITLEAKS_SHA256}  ${tmpdir}/gitleaks.tar.gz" | sha256sum -c -; \
    mkdir -p "${tmpdir}/gitleaks"; \
    tar -xzf "${tmpdir}/gitleaks.tar.gz" -C "${tmpdir}/gitleaks" gitleaks; \
    install -m 0755 "${tmpdir}/gitleaks/gitleaks" /usr/local/bin/gitleaks; \
    curl -fsSL --retry 3 --max-time 300 -o "${tmpdir}/tea" \
      "https://dl.gitea.com/tea/${TEA_VERSION}/tea-${TEA_VERSION}-linux-amd64"; \
    echo "${TEA_SHA256}  ${tmpdir}/tea" | sha256sum -c -; \
    install -D -m 0755 "${tmpdir}/tea" /usr/local/libexec/aitown/tea

# tea logs in from GITEA_INSTANCE_URL + GITEA_TOKEN (no config file, nothing written to $HOME). The sandbox provider
# forwards the acting role's forge identity as AITOWN_FORGEJO_URL + AITOWN_FORGE_TOKEN, so map them per invocation.
RUN cat <<'EOF' > /usr/local/bin/tea
#!/usr/bin/env bash
set -euo pipefail
export GITEA_INSTANCE_URL="${GITEA_INSTANCE_URL:-${AITOWN_FORGEJO_URL:-}}"
export GITEA_TOKEN="${GITEA_TOKEN:-${AITOWN_FORGE_TOKEN:-}}"
exec /usr/local/libexec/aitown/tea "$@"
EOF
RUN chmod 0755 /usr/local/bin/tea

COPY hub/sandbox/mise.toml /etc/aitown/sandbox-mise.toml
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
mise install -y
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
