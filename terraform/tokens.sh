#!/usr/bin/env bash
# Keep the provider tokens encrypted on the workstation and give each command only the ones it needs.
#
# Usage:
#   terraform/tokens.sh save
#   terraform/tokens.sh run terraform/state.sh plan -var-file ~/.config/aitown/terraform/terraform.tfvars
#   terraform/tokens.sh run terraform/reinstall-vps.sh --id <vps-id> --name <server-hostname> --ssh-key-file <file>
#
# `save` asks for each token without showing it; Enter keeps the one already saved. The SOPS file lives outside the
# repository ($AITOWN_TOKENS_FILE, default ~/.config/aitown/terraform/tokens.enc.json) and opens with the operator
# age key ($TF_STATE_AGE_KEY or $SOPS_AGE_KEY_FILE, default ~/.config/sops/age/keys.txt). Tokens never appear in arguments or in clear
# on disk.
set -euo pipefail

file="${AITOWN_TOKENS_FILE:-$HOME/.config/aitown/terraform/tokens.enc.json}"
key_file="${TF_STATE_AGE_KEY:-${SOPS_AGE_KEY_FILE:-$HOME/.config/sops/age/keys.txt}}"
names=(CLOUDFLARE_API_TOKEN GITHUB_TOKEN HOSTINGER_API_TOKEN)

die() { echo "ERROR: $*" >&2; exit 1; }
for tool in sops jq age-keygen; do command -v "$tool" >/dev/null || die "$tool is required"; done
[[ -r "$key_file" ]] || die "cannot read age key: $key_file"
export SOPS_AGE_KEY_FILE="$key_file"

read_tokens() {
  if [[ -f "$file" ]]; then sops --decrypt --input-type json --output-type json "$file"; else echo '{}'; fi
}

save() {
  local tokens name value recipient tmp
  tokens="$(read_tokens)"
  for name in "${names[@]}"; do
    printf '%s (hidden, Enter keeps the saved one): ' "$name" >&2
    IFS= read -rs value || [[ -n "$value" ]] || true
    echo >&2
    [[ -n "$value" ]] || continue
    [[ "$value" =~ ^[A-Za-z0-9_.-]{20,}$ ]] || die "$name does not look like a token; nothing was saved"
    tokens="$(jq -c --arg name "$name" '.[$name] = input' <(printf '%s' "$tokens") <(printf '%s' "$value" | jq -Rs .))"
  done
  recipient="$(age-keygen -y "$key_file")"
  umask 077
  install -d -m 0700 "$(dirname "$file")"
  tmp="$(mktemp "$file.XXXXXX")"
  # shellcheck disable=SC2064
  trap "rm -f -- '$tmp'" EXIT
  printf '%s' "$tokens" | sops --encrypt --age "$recipient" --input-type json --output-type json /dev/stdin >"$tmp"
  mv -f "$tmp" "$file"
  for name in "${names[@]}"; do
    if jq -e --arg name "$name" 'has($name)' <<<"$tokens" >/dev/null; then echo "$name: saved"; else echo "$name: missing"; fi
  done
}

run() {
  local needs=() tokens name value
  [[ $# -gt 0 ]] || die "run needs a command"
  case "$(basename "$1")" in
    state.sh) needs=(CLOUDFLARE_API_TOKEN GITHUB_TOKEN) ;;
    reinstall-vps.sh) needs=(HOSTINGER_API_TOKEN) ;;
    *) die "run accepts only state.sh and reinstall-vps.sh" ;;
  esac
  tokens="$(read_tokens)"
  for name in "${names[@]}"; do unset "$name"; done
  for name in "${needs[@]}"; do
    value="$(jq -er --arg name "$name" '.[$name]' <<<"$tokens")" || die "$name is not saved: run terraform/tokens.sh save"
    export "$name=$value"
  done
  export TF_STATE_AGE_KEY="$key_file"
  exec "$@"
}

case "${1:-}" in
  save) save ;;
  run) shift; run "$@" ;;
  *) die "usage: terraform/tokens.sh save | run <terraform/state.sh|terraform/reinstall-vps.sh> [arguments]" ;;
esac
