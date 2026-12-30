#!/usr/bin/env bash
# Run the real Bright playbook's watchdog tasks on the disposable lab only.
set -euo pipefail
lab=$1
mode=${2:-install}
[[ $lab == /tmp/aitown-watchdog-vm.* && -s $lab/port && -s $lab/ssh ]]
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$here/../../../ansible"
key=$(printf '%064x' 193)
enabled=true
case "$mode" in
  install) ;;
  invalid) key=invalid ;;
  off) enabled=false ;;
  *) exit 2 ;;
esac
port=$(cat "$lab/port")
printf '[bright]\nwatchdog-lab ansible_host=127.0.0.1 ansible_port=%s ansible_user=root ansible_ssh_private_key_file=%s/ssh\n' "$port" "$lab" >"$lab/inventory"
export ANSIBLE_SSH_COMMON_ARGS="-o IdentitiesOnly=yes -o UserKnownHostsFile=$lab/known_hosts"
exec mise x ansible-core -- ansible-playbook -i "$lab/inventory" playbook.yml --tags watchdog \
  -e "{\"domain\":\"example.test\",\"internal_domain\":\"internal.example.test\",\"bright_watchdog_enabled\":$enabled,\"bright_watchdog_endpoint\":\"https://watchdog.example.test/v1/heartbeat\",\"bright_watchdog_send_key\":\"$key\"}"
