#!/usr/bin/env bash
# Prepare a fresh Ubuntu (24.04 or 26.04) VPS as root to build and run the `aitown` CLI.
# Installs base OS packages, checksum-verified `mise`, and Go from `.mise.toml`.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

if [[ "$(id -u)" -ne 0 ]]; then
  echo "ERROR: This script must be run as root (EUID 0)." >&2
  exit 1
fi

if [[ ! -f /etc/os-release ]]; then
  echo "ERROR: /etc/os-release not found; unsupported OS." >&2
  exit 1
fi

# shellcheck source=/dev/null
. /etc/os-release

if [[ "${ID:-}" != "ubuntu" ]] || [[ ! "${VERSION_ID:-}" =~ ^(24\.04|26\.04) ]]; then
  echo "ERROR: Requires Ubuntu 24.04 or 26.04 LTS (detected: ID=${ID:-unknown}, VERSION_ID=${VERSION_ID:-unknown})." >&2
  exit 1
fi

export PATH="/usr/local/bin:$PATH"
export MISE_AUTO_INSTALL=false

echo "Installing essential OS packages..."
export DEBIAN_FRONTEND=noninteractive
apt-get update -y
apt-get install -y git make curl ca-certificates jq nftables ansible-core python3-debian

LOCK_FILE="$REPO_ROOT/security/artifacts.lock.yaml"
if [[ ! -f "$LOCK_FILE" ]]; then
  echo "ERROR: Lockfile not found at $LOCK_FILE." >&2
  exit 1
fi

PARSED_MISE="$(awk '
BEGIN { count = 0; in_mise = 0; v = ""; u = ""; s = ""; }
/^[[:space:]]*#/ || /^[[:space:]]*$/ { next }
/^[[:space:]]*-[[:space:]]+name:[[:space:]]*/ {
  val = $0
  sub(/^[[:space:]]*-[[:space:]]+name:[[:space:]]*"?/, "", val)
  sub(/"?[[:space:]]*$/, "", val)
  if (val == "mise") { count++; in_mise = 1; v = ""; u = ""; s = ""; next } else { in_mise = 0 }
}
/^[[:space:]]*-[[:space:]]+/ && !/^[[:space:]]*-[[:space:]]+name:[[:space:]]*/ { in_mise = 0 }
/^[A-Za-z0-9_-]+:/ { in_mise = 0 }
in_mise && /^[[:space:]]+version:[[:space:]]*/ { val = $0; sub(/^[[:space:]]+version:[[:space:]]*"?/, "", val); sub(/"?[[:space:]]*$/, "", val); v = val; next }
in_mise && /^[[:space:]]+url:[[:space:]]*/ { val = $0; sub(/^[[:space:]]+url:[[:space:]]*"?/, "", val); sub(/"?[[:space:]]*$/, "", val); u = val; next }
in_mise && /^[[:space:]]+sha256:[[:space:]]*/ { val = $0; sub(/^[[:space:]]+sha256:[[:space:]]*"?/, "", val); sub(/"?[[:space:]]*$/, "", val); s = val; next }
END {
  if (count != 1 || v == "" || u == "" || s == "") { exit 1 }
  printf "%s\t%s\t%s\n", v, u, s
}
' "$LOCK_FILE")" || {
  echo "ERROR: Invalid or missing mise entry in $LOCK_FILE." >&2
  exit 1
}

read -r MISE_LOCK_VERSION MISE_LOCK_URL MISE_LOCK_SHA256 <<< "$PARSED_MISE"

if [[ "$MISE_LOCK_URL" != https://* ]] || [[ ! "$MISE_LOCK_SHA256" =~ ^[0-9a-fA-F]{64}$ ]]; then
  echo "ERROR: Invalid mise URL or SHA-256 in $LOCK_FILE." >&2
  exit 1
fi

skip_install=false
if [[ -x /usr/local/bin/mise ]]; then
  existing_ver="$(/usr/local/bin/mise --version 2>/dev/null | head -n1)"
  if [[ "$existing_ver" == *"$MISE_LOCK_VERSION"* ]]; then
    echo "mise $MISE_LOCK_VERSION already installed."
    skip_install=true
  fi
fi

if [[ "$skip_install" != "true" ]]; then
  echo "Downloading and verifying mise $MISE_LOCK_VERSION..."
  TMP_DIR="$(mktemp -d)"
  chmod 700 "$TMP_DIR"
  # shellcheck disable=SC2064
  trap 'rm -rf "$TMP_DIR"' EXIT

  curl -fsSL --proto '=https' --tlsv1.2 "$MISE_LOCK_URL" -o "$TMP_DIR/mise-install.sh"
  chmod 700 "$TMP_DIR/mise-install.sh"
  echo "$MISE_LOCK_SHA256  $TMP_DIR/mise-install.sh" | sha256sum -c -
  MISE_VERSION="$MISE_LOCK_VERSION" MISE_INSTALL_PATH=/usr/local/bin/mise sh "$TMP_DIR/mise-install.sh"
fi

cd "$REPO_ROOT"
mise trust .mise.toml >/dev/null 2>&1 || true

echo "Installing Go toolchain via mise..."
mise install go

GO_LOCK_VERSION="$(awk -F'"' '/^[[:space:]]*go[[:space:]]*=[[:space:]]*"/ { print $2 }' .mise.toml)"
GO_ACTUAL="$(MISE_AUTO_INSTALL=false mise exec -- go version)"
if [[ "$GO_ACTUAL" != *"go${GO_LOCK_VERSION}"* ]]; then
  echo "ERROR: Expected Go ${GO_LOCK_VERSION}, got: $GO_ACTUAL" >&2
  exit 1
fi

if [[ ! -f /etc/profile.d/mise.sh ]]; then
  cat > /etc/profile.d/mise.sh <<'EOF'
export PATH="/usr/local/bin:$PATH"
if [ -x /usr/local/bin/mise ]; then
  eval "$(/usr/local/bin/mise activate bash)"
fi
EOF
  chmod 0644 /etc/profile.d/mise.sh
fi

if [[ -d "$REPO_ROOT/cmd/aitown" ]]; then
  echo "Building and installing aitown CLI to /usr/local/bin/aitown..."
  MISE_AUTO_INSTALL=false mise exec -- go build -o /usr/local/bin/aitown ./cmd/aitown
  chmod 0755 /usr/local/bin/aitown
fi

echo "Bootstrap tools installed and verified (mise $MISE_LOCK_VERSION, Go $GO_LOCK_VERSION, ansible-core, aitown CLI)."
