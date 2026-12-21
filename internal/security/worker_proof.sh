#!/usr/bin/env bash
# Run through the same restricted broker socket as Hermes. No role credentials,
# provider calls or external requests are used. The worker sleep/auto-remove
# TTL is the backstop if the remote shell dies before its cleanup trap runs.
set -euo pipefail
task=$1
[[ $task =~ ^proof-[a-z2-7]{26}$ ]]
url=http://localhost/v1/sandboxes

broker() {
    sudo -n docker exec aitown-hermes curl -q -fsS --max-time 100 --noproxy '*' \
        --unix-socket /run/sandbox-broker/broker.sock -H 'Content-Type: application/json' "$@"
}

owned() {
    sudo -n docker ps --all --no-trunc --quiet \
        --filter label=aitown.io/managed-by=sandbox-broker --filter "label=aitown.io/task-id=$task"
}

cleanup() {
    local rc=$? current
    trap - EXIT HUP INT TERM
    current=$(owned) || exit 1
    if [[ -n $current ]]; then
        # Never trust an ID returned by the application alone. A duplicate or
        # replaced task is ambiguous, so leave it to the broker TTL.
        [[ $current =~ ^[a-f0-9]{64}$ && ( -z $id || $current == "$id" ) ]] || exit 1
        broker -X DELETE "$url/$current" | jq -e --arg id "$current" '.removed == true and .id == $id' >/dev/null || exit 1
        current=$(owned) || exit 1
        [[ -z $current ]] || exit 1
        # Broker removal intentionally preserves ordinary workspaces. Only
        # remove this proof's empty directory (and its empty .aitown-cache subdir). Never recursively delete it.
        if sudo -n docker exec aitown-hermes test -d "/workspaces/$task/.aitown-cache"; then
            sudo -n docker exec aitown-hermes rmdir -- "/workspaces/$task/.aitown-cache" || exit 1
        fi
        sudo -n docker exec aitown-hermes rmdir -- "/workspaces/$task" || exit 1
    else
        exit 1
    fi
    if [[ $rc == 0 ]]; then echo verified; fi
    exit "$rc"
}

main() {
    local request created result
    id=
    sudo -n docker network inspect aitown-sandbox-net | jq -e 'length == 1 and .[0].Internal == true' >/dev/null
    result=$(owned)
    [[ -z $result ]]
    sudo -n docker exec aitown-hermes test ! -e "/workspaces/$task"
    request=$(jq -cn --arg task "$task" '{task_id:$task,cpus:0.5,memory_mb:256,ttl_seconds:90}')
    trap cleanup EXIT
    trap 'exit 1' HUP INT TERM
    created=$(broker --data-binary "$request" "$url")
    id=$(owned)
    [[ $id =~ ^[a-f0-9]{64}$ ]]
    jq -e --arg task "$task" --arg id "$id" '
        .task_id == $task and .name == ("aitown-sbx-" + $task) and
        .id == $id and .runtime == "runsc" and .state == "running"' <<<"$created" >/dev/null
    sudo -n docker inspect --type container "$id" | jq -e '__WORKER_GUARD__' >/dev/null

    request=$(jq -cn --arg task "$task" '{
        timeout_seconds:10,
        command:["/bin/sh","-ec","test \"$(id -u)\" = 1000 && test \"$PWD\" = /workspaces/$1 && test \"$(ls -A /workspaces)\" = \"$1\" && test ! -e /var/run/docker.sock && test ! -e /run/sandbox-broker/broker.sock && printf verified","proof",$task]
    }')
    broker --data-binary "$request" "$url/$id/exec" |
        jq -e '.exit_code == 0 and .stdout == "verified" and .stderr == "" and (.timed_out != true)' >/dev/null
}

main
