#!/usr/bin/env bash
# Reinstall an existing Hostinger VPS with a fresh Ubuntu template and the
# operator's SSH public key. This is deliberately NOT a Terraform operation:
# provider v0.1.23 calls recreate without ssh_keys when template_id changes.
#
# API: POST /api/vps/v1/virtual-machines/{id}/recreate
# https://docs.hostinger.com/api-reference/endpoints/vps/virtual-machine/recreate-virtual-machine
# Source: https://developers.hostinger.com/openapi/openapi.json
# The operation is irreversible and erases every file on the server.
set -euo pipefail

usage() {
  cat <<'EOF' >&2
Usage: HOSTINGER_API_TOKEN=... terraform/reinstall-vps.sh --id <vps-id> --name <server-name> \
         --template <ubuntu-template-id> --ssh-key-file <public-key-file>

The command asks you to type the server name again before it calls the API.
EOF
  exit 2
}

vps_id=""
server_name=""
template_id=""
ssh_key_file=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --id) vps_id="${2:-}"; shift 2 ;;
    --name) server_name="${2:-}"; shift 2 ;;
    --template) template_id="${2:-}"; shift 2 ;;
    --ssh-key-file) ssh_key_file="${2:-}"; shift 2 ;;
    -h | --help) usage ;;
    *) echo "ERROR: unknown argument: $1" >&2; usage ;;
  esac
done

: "${HOSTINGER_API_TOKEN:?set HOSTINGER_API_TOKEN to a Hostinger API token}"
[[ "$vps_id" =~ ^[0-9]+$ ]] || { echo "ERROR: --id must be the numeric VPS ID" >&2; usage; }
[[ -n "$server_name" ]] || { echo "ERROR: --name is required" >&2; usage; }
[[ "$template_id" =~ ^[0-9]+$ ]] || { echo "ERROR: --template must be the numeric OS template ID" >&2; usage; }
[[ -r "$ssh_key_file" ]] || { echo "ERROR: cannot read --ssh-key-file: $ssh_key_file" >&2; usage; }

ssh_public_key="$(tr -d '\r\n' <"$ssh_key_file")"
[[ "$ssh_public_key" == ssh-* ]] || { echo "ERROR: $ssh_key_file does not contain an SSH public key" >&2; exit 1; }

echo "This will ERASE server '$server_name' (VPS $vps_id) and install template $template_id."
echo "Snapshots and all data on the server are lost. There is no undo."
read -r -p "Type the server name ($server_name) to continue: " answer
if [[ "${answer:-}" != "$server_name" ]]; then
  echo "Aborted: the typed name did not match." >&2
  exit 1
fi

command -v curl >/dev/null || { echo "ERROR: curl is required" >&2; exit 1; }
command -v jq >/dev/null || { echo "ERROR: jq is required" >&2; exit 1; }

body="$(jq -n --argjson template_id "$template_id" --arg key "$ssh_public_key" \
  '{template_id: $template_id, ssh_keys: [$key]}')"

api="${HOSTINGER_API_URL:-https://developers.hostinger.com}/api/vps/v1/virtual-machines"
# Keep the token out of process arguments: curl reads the header from a pipe.
curl -sS --fail-with-body \
  --config <(printf 'header = "Authorization: Bearer %s"\n' "$HOSTINGER_API_TOKEN") \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json' \
  --data-binary "$body" \
  "$api/$vps_id/recreate"
echo
