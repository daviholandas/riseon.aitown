#!/usr/bin/env bash
# `dispatcher check-config` against a real binary: it must accept a valid file and refuse a bad one without an
# App key, a password hash, a network or a state directory.
# shellcheck source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT

if ! (cd "$REPO" && go build -o "$T/dispatcher" ./cmd/dispatcher); then no "o binário do despachante compila"; finish; exit 1; fi

valid="$T/valid.yaml"
cat >"$valid" <<'YAML'
owner: octocat
app_bot: example-factory[bot]
origin: https://factory.internal.example.com
projects:
  - repo: octo-org/example
YAML

run_check() { # config
  set +e
  out=$(env -u DISPATCHER_APP_KEY -u DISPATCHER_PASSWORD_HASH -u DISPATCHER_STATE -u DISPATCHER_WORKSPACES \
    DISPATCHER_CONFIG="$1" "$T/dispatcher" check-config 2>&1)
  rc=$?
  set -e
}

run_check "$valid"
equals "check-config aceita uma configuração válida" 0 "$rc"
equals "check-config não imprime nada quando aceita" "" "$out"

cat >"$T/extra-key.yaml" <<'YAML'
owner: octocat
app_bot: example-factory[bot]
origin: https://factory.internal.example.com
concurrrent: 1
projects:
  - repo: octo-org/example
YAML
run_check "$T/extra-key.yaml"
[[ $rc -ne 0 ]] && ok "check-config recusa uma chave extra" || no "check-config recusa uma chave extra"
contains "a recusa nomeia a chave" "concurrrent" "$out"

cat >"$T/no-owner.yaml" <<'YAML'
app_bot: example-factory[bot]
origin: https://factory.internal.example.com
projects:
  - repo: octo-org/example
YAML
run_check "$T/no-owner.yaml"
[[ $rc -ne 0 ]] && ok "check-config recusa uma configuração sem owner" || no "check-config recusa uma configuração sem owner"

run_check "$T/does-not-exist.yaml"
[[ $rc -ne 0 ]] && ok "check-config falha quando o arquivo não existe" || no "check-config falha quando o arquivo não existe"

# Nothing of the running service is touched: no state directory is created and no port is opened.
check "check-config não cria estado" test ! -e /var/lib/aitown/dispatcher

finish
