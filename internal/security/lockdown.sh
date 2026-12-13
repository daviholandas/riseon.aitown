#!/bin/bash
# Sent over a fresh, pinned Tailnet transport to sudo -n bash -s. The boot
# configuration stays untouched until a second SSH connection confirms access.
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
mode=$1 role=$2 ip=$3
boot=/etc/nftables.conf
next=/etc/aitown-nftables-tailnet.conf
pending=/run/aitown-ssh-pending
rule='iifname != "tailscale0" tcp dport 22 drop comment "aitown-ssh-tailnet"'

inspect() {
    [[ $(tailscale ip -4) == "$ip" ]]
    systemctl is-enabled --quiet nftables
    systemctl is-active --quiet nftables
    for file in "$boot" "$next"; do
        [[ -f "$file" && ! -L "$file" && $(stat -c '%u:%a' "$file") == 0:644 ]]
        grep -Fq "(role=$role)" "$file"
        nft -c -f "$file"
    done
    grep -Fq "$rule" "$next"
    ! grep -q 'meter ssh_' "$next" || return 1
    sha256sum "$boot" "$next" | sha256sum | cut -d' ' -f1
}

# The timer, immediate recovery and confirmation serialize on the same lock.
# A stale timer cannot roll back a different deployment.
# shellcheck disable=SC2016 # $1 is supplied when the recovery service runs.
rollback='
set -eu
exec 9>/run/aitown-ssh.lock
flock 9
if [ -f /run/aitown-ssh-pending ] && [ "$(cat /run/aitown-ssh-pending)" = "$1" ]; then
    nft -f /etc/nftables.conf
    rm -f /run/aitown-ssh-pending
fi'

main() {
    if [[ $mode == inspect ]]; then
        [[ ! -e $pending ]]
        inspect
        return
    fi
    local digest=$4 id=$5
    local unit="aitown-ssh-rollback-$id"
    [[ $id =~ ^[a-f0-9]{32}$ ]]
    if [[ $mode == rollback ]]; then
        bash -c "$rollback" -- "$id"
        return
    fi

    exec 9>/run/aitown-ssh.lock
    flock -w 10 9
    # Explicitly propagate all failures from inspect, including earlier
    # commands in its pipeline, when collecting its output.
    shopt -s inherit_errexit
    local observed
    observed=$(inspect)
    [[ $observed == "$digest" ]]
    case "$mode" in
        stage)
            [[ ! -e $pending ]]
            systemd-run --quiet --expand-environment=no --on-active=120s --timer-property=AccuracySec=1s \
                --unit="$unit" /bin/bash -c "$rollback" -- "$id"
            systemctl is-active --quiet "$unit.timer"
            printf '%s\n' "$id" > "$pending"
            nft -f "$next"
            ;;
        commit)
            [[ $(cat "$pending") == "$id" ]]
            systemctl is-active --quiet "$unit.timer"
            nft -n list chain inet aitown_filter input | grep -F "$rule" >/dev/null
            tmp=$(mktemp /etc/.aitown-firewall.XXXXXXXX)
            trap 'rm -f "$tmp"' EXIT
            install -m 0644 "$next" "$tmp"
            cmp "$next" "$tmp"
            mv -f "$tmp" "$boot"
            rm -f "$pending"
            systemctl stop "$unit.timer" || true
            ;;
        *) exit 1 ;;
    esac
    printf '%s:%s\n' "$mode" "$id"
}
main "$@"
