# Multi-stack gVisor (runsc) worker sandbox image for engineer & reviewer tasks.
FROM golang:1.27.5-alpine3.25@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS cli-builder

ENV CGO_ENABLED=0 GOTOOLCHAIN=local
WORKDIR /src
COPY hub/images/sandbox-base/tools/go.mod hub/images/sandbox-base/tools/go.sum ./
RUN go mod download && go mod verify

# Build with the patched Go standard library and the modules locked for this image.
RUN --network=none set -eu; \
    gh_version="$(go list -mod=readonly -m -f '{{.Version}}' github.com/cli/cli/v2)"; \
    gitleaks_version="$(go list -mod=readonly -m -f '{{.Version}}' github.com/zricethezav/gitleaks/v8)"; \
    tea_version="$(go list -mod=readonly -m -f '{{.Version}}' gitea.dev/tea)"; \
    go build -mod=readonly -trimpath -ldflags "-s -w -X github.com/cli/cli/v2/internal/build.Version=${gh_version#v}" -o /out/gh github.com/cli/cli/v2/cmd/gh; \
    go build -mod=readonly -trimpath -ldflags "-s -w -X github.com/zricethezav/gitleaks/v8/version.Version=${gitleaks_version#v}" -o /out/gitleaks github.com/zricethezav/gitleaks/v8; \
    go build -mod=readonly -trimpath -ldflags "-s -w -X gitea.dev/tea/modules/version.Version=${tea_version#v}" -o /out/tea gitea.dev/tea

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

SHELL ["/bin/bash", "-euo", "pipefail", "-c"]

ARG MISE_VERSION=2026.12.6
ARG MISE_SHA256=073b574ef96a105ce36b0a7cfd714f5f2030b4da6639a5189e08cf95d32377a8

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
COPY --from=cli-builder /out/tea /usr/local/libexec/aitown/tea

# Git HTTPS credential helper wired through /etc/gitconfig so git reads the per-exec role token directly
# (AITOWN_FORGE_TOKEN for AITOWN_FORGEJO_URL; GITHUB_TOKEN for github.com) without storing anything on disk.
# Every `get` that cannot be answered explains itself on stderr (never the token itself): a silent decline made
# git fall back to an interactive prompt that no TTY-less sandbox can answer, so the worker only saw
# "could not read Username for '<host>': No such device or address" with no way to tell a missing token, a
# remote pointing somewhere else, or a non-https remote apart.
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
[[ -n "$host" ]] || exit 0
# git sends `host` with the explicit port when the remote URL carries one, so compare host names only.
strip_port() {
  if [[ "$1" =~ ^(\[[^]]+\]|[^:]+):[0-9]+$ ]]; then
    printf '%s' "${BASH_REMATCH[1]}"
  else
    printf '%s' "$1"
  fi
}
host_lc="${host,,}"
host_name="$(strip_port "$host_lc")"
if [[ "$proto" != "https" ]]; then
  printf 'aitown-git-credential: no credential for %s (protocol %s; only https remotes are authenticated)\n' \
    "$host_lc" "${proto:-unknown}" >&2
  exit 0
fi
forge_host=""
if [[ -n "${AITOWN_FORGEJO_URL:-}" ]]; then
  forge_host="${AITOWN_FORGEJO_URL#*://}"
  forge_host="${forge_host%%/*}"
  forge_host="$(strip_port "${forge_host,,}")"
fi
if [[ -n "$forge_host" && "$host_name" == "$forge_host" ]]; then
  if [[ -n "${AITOWN_FORGE_TOKEN:-}" ]]; then
    printf 'username=x-access-token\npassword=%s\n' "$AITOWN_FORGE_TOKEN"
  else
    printf 'aitown-git-credential: no credential for %s (AITOWN_FORGE_TOKEN is empty in this sandbox exec)\n' \
      "$host_lc" >&2
  fi
  exit 0
fi
if [[ "$host_name" == "github.com" ]]; then
  if [[ -n "${GITHUB_TOKEN:-}" ]]; then
    printf 'username=x-access-token\npassword=%s\n' "$GITHUB_TOKEN"
  else
    printf 'aitown-git-credential: no credential for %s (GITHUB_TOKEN is empty in this sandbox exec)\n' \
      "$host_lc" >&2
  fi
  exit 0
fi
if [[ -z "$forge_host" ]]; then
  printf 'aitown-git-credential: no credential for %s (AITOWN_FORGEJO_URL is empty in this sandbox exec)\n' \
    "$host_lc" >&2
else
  printf 'aitown-git-credential: no credential for %s (forge host is %s; only it and github.com are authenticated)\n' \
    "$host_lc" "$forge_host" >&2
fi
EOF
RUN chmod 0755 /usr/local/bin/aitown-git-credential && \
    printf '[credential]\n\thelper = /usr/local/bin/aitown-git-credential\n' > /etc/gitconfig && \
    chmod 0644 /etc/gitconfig

# tea needs a login entry in config.yml for subcommands such as `tea pulls`; generate an ephemeral 0600 config from
# the forwarded role token when none exists and remove it on exit so no token persists on disk.
RUN cat <<'EOF' > /usr/local/bin/tea
#!/usr/bin/env bash
set -euo pipefail
inst_url="${GITEA_INSTANCE_URL:-${AITOWN_FORGEJO_URL:-}}"
inst_tok="${GITEA_TOKEN:-${AITOWN_FORGE_TOKEN:-}}"
export GITEA_INSTANCE_URL="$inst_url"
export GITEA_TOKEN="$inst_tok"
cfg_base="${XDG_CONFIG_HOME:-${HOME:-/tmp}/.config}"
tmpdir=""
cleanup() { [[ -n "$tmpdir" ]] && rm -rf -- "$tmpdir"; }
trap cleanup EXIT
if [[ -n "$inst_url" && -n "$inst_tok" && ! -f "${cfg_base}/tea/config.yml" ]]; then
  tmpdir="$(mktemp -d)"
  mkdir -p "$tmpdir/tea"
  chmod 0700 "$tmpdir" "$tmpdir/tea"
  (
    umask 077
    printf 'logins:\n  - name: aitown\n    url: "%s"\n    token: "%s"\n    default: true\n' \
      "${inst_url//\"/}" "${inst_tok//\"/}" > "$tmpdir/tea/config.yml"
  )
  export XDG_CONFIG_HOME="$tmpdir"
fi
rc=0
/usr/local/libexec/aitown/tea "$@" || rc=$?
exit "$rc"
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

# GIT_TERMINAL_PROMPT=0: no TTY exists inside a broker exec, so without it git tries to prompt on /dev/tty for
# every failed credential lookup and dies with "No such device or address", hiding why authentication failed.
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
    GIT_TERMINAL_PROMPT=0 \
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
