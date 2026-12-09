# Multi-stack gVisor (runsc) worker sandbox image for engineer & reviewer tasks.
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e

SHELL ["/bin/bash", "-euo", "pipefail", "-c"]

ARG MISE_VERSION=2026.9.14
ARG MISE_SHA256=343b133839d6a1d6c92daca90c4dbf7981dc28de8d308e5198a4ef24df8f5338
ARG GH_VERSION=2.106.0
ARG GH_SHA256=a476449fa9625413c54a3734eded62e9e480e49f421ff08e7f3b3879c059a033
ARG GITLEAKS_VERSION=8.30.1
ARG GITLEAKS_SHA256=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb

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
      libicu72 \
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
    install -m 0755 "${tmpdir}/gitleaks/gitleaks" /usr/local/bin/gitleaks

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
