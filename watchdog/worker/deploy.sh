#!/usr/bin/env bash
# Deploy the watchdog Worker from this repository with one command.
#
# Required environment:
#   WATCHDOG_WORKER_NAME    private Worker name (different from wrangler.toml's public default)
#   WATCHDOG_SECRETS_FILE   SOPS-encrypted YAML/JSON file with the Worker secrets
#   CLOUDFLARE_ACCOUNT_ID   Cloudflare account ID
#   CLOUDFLARE_API_TOKEN    Workers Editor token scoped to that Worker
#
# Secrets are decrypted straight into a pipe: never written to disk in clear and
# never passed in a process argument.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")"

: "${WATCHDOG_WORKER_NAME:?set WATCHDOG_WORKER_NAME to the private Worker name}"
: "${WATCHDOG_SECRETS_FILE:?set WATCHDOG_SECRETS_FILE to the SOPS-encrypted secrets file}"
: "${CLOUDFLARE_ACCOUNT_ID:?set CLOUDFLARE_ACCOUNT_ID}"
: "${CLOUDFLARE_API_TOKEN:?set CLOUDFLARE_API_TOKEN to the Workers Editor token for this Worker}"

public_name="$(sed -n 's/^name = "\([^"]*\)"/\1/p' wrangler.toml | head -n1)"
if [[ -z "$public_name" || "$WATCHDOG_WORKER_NAME" == "$public_name" ]]; then
  echo "ERROR: WATCHDOG_WORKER_NAME must be a private name, not the public default '$public_name'" >&2
  exit 1
fi

origins="$(sed -n 's/^WATCHDOG_ORIGINS = "\([^"]*\)"$/\1/p' wrangler.toml | head -n1)"
if [[ -z "$origins" ]]; then
  echo "ERROR: WATCHDOG_ORIGINS is missing from wrangler.toml" >&2
  exit 1
fi

command -v sops >/dev/null || { echo "ERROR: sops is required" >&2; exit 1; }
command -v jq >/dev/null || { echo "ERROR: jq is required" >&2; exit 1; }
[[ -r "$WATCHDOG_SECRETS_FILE" ]] || { echo "ERROR: cannot read WATCHDOG_SECRETS_FILE" >&2; exit 1; }

if [[ ! -x node_modules/.bin/wrangler ]]; then
  npm ci --no-audit --no-fund >/dev/null
fi

decrypt_secrets() {
  sops -d --output-type json "$WATCHDOG_SECRETS_FILE"
}

# Validate without printing values: known keys only, every origin in
# wrangler.toml has its own WATCHDOG_KEY_<ORIGIN>, and two origins never share a key.
decrypt_secrets | jq -e --arg origins "$origins" '
  def origin_key: ascii_upcase | gsub("-"; "_") | "WATCHDOG_KEY_" + .;
  if type == "object" and
     ((.TELEGRAM_ALERTS_TOKEN // "") | type == "string" and length > 0) and
     ((.TELEGRAM_CHAT_ID // "") | type == "string" and length > 0) and
     ([to_entries[] | select(.key | test("^(TELEGRAM_ALERTS_TOKEN|TELEGRAM_CHAT_ID|WATCHDOG_KEY_[A-Z0-9_]+)$") | not)] | length == 0)
  then .
  else error("invalid WATCHDOG secrets: need TELEGRAM_ALERTS_TOKEN, TELEGRAM_CHAT_ID and WATCHDOG_KEY_<ORIGIN>")
  end
  | . as $secrets
  | ($origins | split(",") | map(gsub("^\\s+|\\s+$"; "")) | map(select(length > 0))) as $origin_list
  | if ($origin_list | length) == 0 then error("WATCHDOG_ORIGINS is empty in wrangler.toml") else . end
  | ($origin_list | map(. as $origin | {origin: $origin, value: ($secrets[$origin | origin_key] // "")})) as $rows
  | ($rows | map(select((.value | type) != "string" or (.value | length) == 0)) | map(.origin)) as $missing
  | if ($missing | length) > 0
    then error("missing secret for origin(s): " + ($missing | join(", ")))
    else .
    end
  | if ($rows | map(.value) | group_by(.) | map(select(length > 1)) | length) > 0
    then error("two origins share the same send key; each origin needs its own key")
    else .
    end
' >/dev/null

# Update secrets first (wrangler deploy never deletes secrets), then code and
# vars from wrangler.toml. The Durable Object class and migration tag stay the
# same, so existing storage and keys survive the update.
decrypt_secrets | npx --no-install wrangler secret bulk --name "$WATCHDOG_WORKER_NAME"
npx --no-install wrangler deploy --name "$WATCHDOG_WORKER_NAME"
