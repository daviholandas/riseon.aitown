#!/usr/bin/env bash
# The owner's toolchain additions: a mise backend name is accepted and written as a quoted key, and anything that
# could inject TOML is refused.
# shellcheck source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

E=$(mktemp -d)
trap 'rm -rf "$E"' EXIT
mkdir -p "$E/stack/sandbox"

cat >"$E/playbook.yml" <<'YAML'
---
- name: Toolchain additions against a fake node
  hosts: localhost
  connection: local
  gather_facts: false
  vars:
    bright_stack_dir: "{{ lookup('env', 'FAKE_STACK') }}"
  tasks:
    - name: Validate and write the additions
      ansible.builtin.include_tasks: "{{ lookup('env', 'FAKE_TASKS') }}"
YAML

run_extra() { # inventory vars file
  set +e
  out=$(FAKE_STACK=$E/stack FAKE_TASKS=$REPO/nodes/bright/ansible/tasks/toolchains-extra.yml \
    ansible-playbook -i localhost, -e "@$1" "$E/playbook.yml" 2>&1)
  rc=$?
  set -e
}

cat >"$E/valid.yml" <<'YAML'
bright_sandbox_tools:
  go: 1.27.5
  aqua:jdx/mise: 2026.12.19
  npm:pnpm: [12.31.0, 11.0.0]
  core:go: 1.27.5
YAML
run_extra "$E/valid.yml"
equals "adições válidas, inclusive backends do mise, são aceitas" 0 "$rc"
rendered=$(cat "$E/stack/sandbox/toolchains-extra.toml")
contains "o backend aqua fica entre aspas" '"aqua:jdx/mise" = "2026.12.19"' "$rendered"
contains "o backend npm fica entre aspas" '"npm:pnpm" = ["12.31.0", "11.0.0"]' "$rendered"
contains "o backend core fica entre aspas" '"core:go" = "1.27.5"' "$rendered"
contains "um nome simples também fica entre aspas" '"go" = "1.27.5"' "$rendered"

for name in 'espaço' 'aspas' 'quebra de linha' 'sinal de igual' 'versão com aspas'; do
  case $name in
    'espaço') printf 'bright_sandbox_tools:\n  "bad name": 1.2.3\n' >"$E/bad.yml" ;;
    'aspas') printf 'bright_sandbox_tools:\n  "go\\" = 1\\n[tools]\\nevil": 1.2.3\n' >"$E/bad.yml" ;;
    'quebra de linha') printf 'bright_sandbox_tools:\n  "go\\nevil": 1.2.3\n' >"$E/bad.yml" ;;
    'sinal de igual') printf 'bright_sandbox_tools:\n  "go=1": 1.2.3\n' >"$E/bad.yml" ;;
    'versão com aspas') printf 'bright_sandbox_tools:\n  go: "1.2.3\\" = \\"x"\n' >"$E/bad.yml" ;;
  esac
  run_extra "$E/bad.yml"
  [[ $rc -ne 0 ]] && ok "adição recusada: $name" || no "adição recusada: $name"
done

# The rendered file must never carry an injected table.
run_extra "$E/valid.yml"
equals "nada é injetado no TOML" 1 "$(grep -c '^\[tools\]' "$E/stack/sandbox/toolchains-extra.toml" || true)"

finish
