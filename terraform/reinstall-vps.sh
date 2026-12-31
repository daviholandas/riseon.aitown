#!/usr/bin/env bash
# Reinstall an existing Hostinger VPS with a fresh Ubuntu template and the
# operator's SSH public key. This is deliberately NOT a Terraform operation:
# Terraform does not manage servers at all.
#
# API: GET  /api/vps/v1/virtual-machines/{id}
#      GET  /api/vps/v1/templates
#      POST /api/vps/v1/virtual-machines/{id}/recreate
#      GET  /api/vps/v1/virtual-machines/{id}/actions/{actionId}
# https://docs.hostinger.com/api-reference/endpoints/vps/virtual-machine/recreate-virtual-machine
# https://docs.hostinger.com/vps/operating-system (what is lost, and that the IP is kept)
# The operation is irreversible and erases every file on the server.
set -euo pipefail

usage() {
  cat <<'EOF' >&2
Usage: HOSTINGER_API_TOKEN=... terraform/reinstall-vps.sh --id <vps-id> --name <server-hostname> \
         [--template-name <exact-template-name>] [--timeout <seconds>] \
         --ssh-key-file <public-key-file>

Default template-name: Ubuntu 26.04 LTS (the release the Ansible playbooks require).
The command reads the server first, shows its real hostname, plan, CPUs, memory,
IPv4 and installed template, and asks you to type its real IPv4 address.
EOF
  exit 2
}

vps_id=""
server_name=""
template_name="Ubuntu 26.04 LTS"
timeout_seconds=900
ssh_key_file=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --id) vps_id="${2:-}"; shift 2 ;;
    --name) server_name="${2:-}"; shift 2 ;;
    --template-name) template_name="${2:-}"; shift 2 ;;
    --timeout) timeout_seconds="${2:-}"; shift 2 ;;
    --ssh-key-file) ssh_key_file="${2:-}"; shift 2 ;;
    -h | --help) usage ;;
    *) echo "ERROR: unknown argument: $1" >&2; usage ;;
  esac
done

: "${HOSTINGER_API_TOKEN:?set HOSTINGER_API_TOKEN to a Hostinger API token}"
[[ "$vps_id" =~ ^[0-9]+$ ]] || { echo "ERROR: --id must be the numeric VPS ID" >&2; usage; }
[[ -n "$server_name" ]] || { echo "ERROR: --name is required" >&2; usage; }
[[ -n "$template_name" ]] || { echo "ERROR: --template-name is required" >&2; usage; }
if [[ ! "$timeout_seconds" =~ ^[0-9]+$ ]] || (( timeout_seconds <= 0 )); then
  echo "ERROR: --timeout must be a positive number of seconds" >&2
  usage
fi
[[ -r "$ssh_key_file" ]] || { echo "ERROR: cannot read --ssh-key-file: $ssh_key_file" >&2; usage; }

poll_seconds="${REINSTALL_POLL_SECONDS:-5}"
[[ "$poll_seconds" =~ ^[0-9]+([.][0-9]+)?$ ]] || { echo "ERROR: REINSTALL_POLL_SECONDS must be a number" >&2; exit 1; }

ssh_public_key="$(tr -d '\r\n' <"$ssh_key_file")"
[[ "$ssh_public_key" == ssh-* ]] || { echo "ERROR: $ssh_key_file does not contain an SSH public key" >&2; exit 1; }

for tool in curl jq; do
  command -v "$tool" >/dev/null || { echo "ERROR: $tool is required" >&2; exit 1; }
done

api_base="${HOSTINGER_API_URL:-https://developers.hostinger.com}"
api_base="${api_base%/}"

curl_api() {
  local method="$1" path="$2" data="${3:-}"
  local -a args=(-sS --fail-with-body -K - -H 'Accept: application/json')
  if [[ -n "$data" ]]; then
    args+=(-H 'Content-Type: application/json' --data-binary "$data")
  fi
  if [[ "$method" == "POST" ]]; then
    args+=(-X POST)
  fi
  # Keep the token out of process arguments: curl reads the header from stdin.
  printf 'header = "Authorization: Bearer %s"\n' "$HOSTINGER_API_TOKEN" | curl "${args[@]}" "$api_base$path"
}

api_call() {
  local method="$1" path="$2" data="${3:-}" response
  if ! response="$(curl_api "$method" "$path" "$data")"; then
    echo "ERROR: Hostinger API $method $path failed" >&2
    if [[ -n "$response" ]]; then
      printf '%s\n' "$response" >&2
    fi
    return 1
  fi
  printf '%s' "$response"
}

if ! server_json="$(api_call GET "/api/vps/v1/virtual-machines/$vps_id")"; then
  exit 1
fi
if ! jq -e 'type == "object" and (.hostname | type == "string") and (.ipv4 | type == "array")' <<<"$server_json" >/dev/null 2>&1; then
  echo "ERROR: unexpected server response for VPS $vps_id" >&2
  exit 1
fi

real_hostname="$(jq -r '.hostname' <<<"$server_json")"
plan="$(jq -r '.plan // "unknown"' <<<"$server_json")"
cpus="$(jq -r '.cpus // "unknown"' <<<"$server_json")"
memory="$(jq -r '.memory // "unknown"' <<<"$server_json")"
state="$(jq -r '.state // "unknown"' <<<"$server_json")"
actions_lock="$(jq -r '.actions_lock // "unknown"' <<<"$server_json")"
installed_template="$(jq -r '.template.name // "unknown"' <<<"$server_json")"
ipv4_list="$(jq -r '(.ipv4 // []) | map(.address) | join(", ")' <<<"$server_json")"
ipv4="$(jq -r '(.ipv4 // []) | map(.address) | .[0] // ""' <<<"$server_json")"

echo "Server VPS $vps_id:"
echo "  hostname: $real_hostname"
echo "  plan: $plan"
echo "  CPUs: $cpus, memory: ${memory} MB"
echo "  IPv4: ${ipv4_list:-none}"
echo "  installed template: $installed_template"
echo "  state: $state, actions_lock: $actions_lock"

if [[ "$real_hostname" != "$server_name" ]]; then
  echo "ERROR: --name '$server_name' does not match the real hostname '$real_hostname' of VPS $vps_id" >&2
  exit 1
fi
if [[ "$actions_lock" != "unlocked" ]]; then
  echo "ERROR: VPS $vps_id ($real_hostname) is locked (actions_lock=$actions_lock); wait for pending actions to finish" >&2
  exit 1
fi
if [[ -z "$ipv4" ]]; then
  echo "ERROR: VPS $vps_id ($real_hostname) has no IPv4 address to confirm" >&2
  exit 1
fi

if ! templates_json="$(api_call GET "/api/vps/v1/templates")"; then
  exit 1
fi
if ! jq -e 'type == "array"' <<<"$templates_json" >/dev/null 2>&1; then
  echo "ERROR: unexpected templates response" >&2
  exit 1
fi
template_count="$(jq --arg name "$template_name" '[.[] | select(.name == $name)] | length' <<<"$templates_json")"
if [[ "$template_count" != "1" ]]; then
  echo "ERROR: expected exactly one template named '$template_name', found $template_count" >&2
  echo "Available templates: $(jq -r '[.[].name] | sort | join(", ")' <<<"$templates_json")" >&2
  exit 1
fi
template_id="$(jq -r --arg name "$template_name" '[.[] | select(.name == $name)][0].id' <<<"$templates_json")"
[[ "$template_id" =~ ^[0-9]+$ ]] || { echo "ERROR: template '$template_name' has no numeric id" >&2; exit 1; }

echo "This will ERASE server '$real_hostname' (VPS $vps_id) and install template '$template_name' (id $template_id)."
echo "Snapshots and all data on the server are lost. There is no undo."
read -r -p "Type the server's real IPv4 address ($ipv4) to continue: " answer
if [[ "${answer:-}" != "$ipv4" ]]; then
  echo "Aborted: the typed IPv4 address did not match." >&2
  exit 1
fi

body="$(jq -n --argjson template_id "$template_id" --arg key "$ssh_public_key" \
  '{template_id: $template_id, ssh_keys: [$key]}')"
if ! recreate_json="$(api_call POST "/api/vps/v1/virtual-machines/$vps_id/recreate" "$body")"; then
  exit 1
fi
action_id="$(jq -r '.id // .data.id // ""' <<<"$recreate_json")"
if [[ ! "$action_id" =~ ^[0-9]+$ ]]; then
  echo "ERROR: unexpected recreate response (no action id)" >&2
  exit 1
fi

read_server_after() {
  local after_json after_state after_hostname after_ipv4
  if ! after_json="$(api_call GET "/api/vps/v1/virtual-machines/$vps_id")"; then
    return 1
  fi
  after_state="$(jq -r '.state // "unknown"' <<<"$after_json")"
  after_hostname="$(jq -r '.hostname // ""' <<<"$after_json")"
  after_ipv4="$(jq -r '(.ipv4 // []) | map(.address) | .[0] // ""' <<<"$after_json")"
  echo "Server '$after_hostname' (VPS $vps_id) is now state=$after_state IPv4=${after_ipv4:-none}."
  if [[ "$after_ipv4" != "$ipv4" ]]; then
    echo "WARNING: the IPv4 address changed from $ipv4 to ${after_ipv4:-none}; update servers addresses in the private tfvars and run terraform/state.sh plan before changing DNS."
  else
    echo "IPv4 address is unchanged: $after_ipv4."
  fi
}

echo "Waiting for recreate action $action_id (timeout ${timeout_seconds}s)..."
deadline=$((SECONDS + timeout_seconds))
while :; do
  # The server is already being erased: a failed read must not end the wait.
  action_json="$(api_call GET "/api/vps/v1/virtual-machines/$vps_id/actions/$action_id")" || action_json='{}'
  action_state="$(jq -r '.state // ""' <<<"$action_json")"
  case "$action_state" in
    success)
      echo "Recreate action $action_id succeeded."
      read_server_after || exit 1
      break
      ;;
    error | cancelled)
      read_server_after || true
      echo "ERROR: recreate action $action_id ended with state '$action_state'" >&2
      exit 1
      ;;
  esac
  if (( SECONDS >= deadline )); then
    read_server_after || true
    echo "ERROR: timed out after ${timeout_seconds}s waiting for action $action_id (last state: ${action_state:-unknown})" >&2
    exit 1
  fi
  sleep "$poll_seconds"
done
