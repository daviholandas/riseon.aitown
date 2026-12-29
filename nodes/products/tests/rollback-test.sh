#!/usr/bin/env bash
# End-to-end rollback proof on the local Docker: good deploy -> bad deploy -> last good release comes back and stays.
# Needs docker + compose, git, jq, age-keygen, sops, curl. Uses 127.0.0.1 ports 28080-28081 and 29080/29120.
set -euo pipefail
# shellcheck source=lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
trap cleanup EXIT

fail() {
  echo "FAIL: $*" >&2
  compose logs --tail 40 doco-cd >&2 || true
  exit 1
}
guard() {
  STATE_DIR="$T/state" TEXTFILE_DIR="$T/textfile" STABLE_SECONDS=5 STACK_PREFIX="$ID-" \
    bash "$NODE/guard/aitown-rollback-guard"
}
HELLO=$ID-production-hello
rev_of() { docker inspect -f '{{index .Config.Labels "cd.doco.deployment.target.sha"}}' "$1-web-1"; }
running() { [[ $(rev_of "$HELLO") == "$1" && $(health "$HELLO" web) == healthy ]]; }

setup
GOOD=$(git_repo rev-parse HEAD)
compose up -d docker-proxy doco-cd >/dev/null 2>&1
for s in $(stacks); do
  svc=web
  [[ $s == *orders ]] && svc=worker
  wait_for 180 is_healthy "$s" "$svc" || fail "$s not healthy"
done
[[ $(page 28080) == "hello from production" ]] || fail "production page"
[[ $(page 28081) == "hello from staging" ]] || fail "staging page"
echo "ok 1 - good release deployed to staging and production (SOPS .env decrypted)"

sleep 6
guard
[[ $(cat "$T/state/$HELLO/good.rev") == "$GOOD" ]] || fail "no snapshot of the good release"
echo "ok 2 - guard saved the good release"

# API: the read key lists runs, cannot trigger a poll, and there is no webhook.
code() { curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$@"; }
API="http://127.0.0.1:$API_PORT"
[[ $(code -H "x-api-key: $READ_KEY" "$API/v1/api/runs") != 40[13] ]] || fail "read key rejected"
[[ $(code "$API/v1/api/runs") == 401 ]] || fail "API open without key"
[[ $(code -X POST -H "x-api-key: $READ_KEY" -d '[{"url":"file:///repo"}]' "$API/v1/api/poll/run") == 403 ]] ||
  fail "read key can trigger deployments"
echo "ok 3 - API: read key only, poll trigger 403, no key 401; webhook POST -> $(code -X POST "$API/v1/webhook")"

sed -i 's#"/www"\]#"/nowhere"]#' "$T/repo/production/hello/compose.yaml"
BAD=$(commit "bad release: healthcheck fails")
wait_for 90 bash -c "[[ \$(docker inspect -f '{{index .Config.Labels \"cd.doco.deployment.target.sha\"}}' $HELLO-web-1) == $BAD ]]" ||
  fail "bad release never deployed"
sleep 45
page 28080 && fail "bad release should not answer"
echo "ok 4 - without the guard the bad release stays in place"

guard
guard || true
wait_for 90 running "$GOOD" || fail "good release not restored"
[[ $(page 28080) == "hello from production" ]] || fail "production page after rollback"
[[ $(page 28081) == "hello from staging" ]] || fail "staging affected"
grep -q "aitown_rollback_active{stack=\"$HELLO\"} 1" "$T/textfile/aitown_rollback.prom" || fail "metric"
echo "ok 5 - good release restored; staging untouched"

sleep 35
guard
running "$GOOD" || fail "doco-cd re-applied the rejected revision"
echo "ok 6 - three poll intervals later doco-cd has not re-applied the rejected revision"

# A restart loses doco-cd's in-memory retry state: it applies the rejected revision once more; the guard reverts it.
compose restart doco-cd >/dev/null 2>&1
sleep 45
echo "info - after a doco-cd restart the stack runs $(rev_of "$HELLO" | cut -c1-12) (good ${GOOD:0:12}, bad ${BAD:0:12})"
guard || true
guard || true
wait_for 90 running "$GOOD" || fail "not restored after doco-cd restart"
echo "ok 7 - restored again after a doco-cd restart"

# A commit touching another app is a new revision for doco-cd: record what happens to the broken one.
echo "hello from staging v2" >"$T/repo/staging/hello/www/index.html"
commit "unrelated staging change" >/dev/null
sleep 45
echo "info - after an unrelated commit production runs $(rev_of "$HELLO" | cut -c1-12), health $(health "$HELLO" web)"
guard || true
guard || true
wait_for 90 running "$GOOD" || fail "not restored after an unrelated commit"
echo "ok 8 - still on the good release after an unrelated commit"

# The fix: a new revision deploys normally and becomes the new last good one.
sed -i 's#"/nowhere"\]#"/www"]#' "$T/repo/production/hello/compose.yaml"
echo "hello from production v2" >"$T/repo/production/hello/www/index.html"
FIX=$(commit "fixed release")
wait_for 120 running "$FIX" || fail "fixed release not deployed"
sleep 6
guard
[[ $(page 28080) == "hello from production v2" && $(cat "$T/state/$HELLO/good.rev") == "$FIX" ]] || fail "fix not adopted"
echo "ok 9 - fixed release deployed and saved as last good"

# Stateful stack: SOPS secret, database volume and `$` in a healthcheck must survive the round trip.
ORDERS=$ID-production-orders
psql_() { docker exec "$ORDERS-db-1" psql -U postgres -tAc "$1"; }
psql_ "create table proof(v int); insert into proof values (42)" >/dev/null
guard
sed -i 's#do date > /tmp/heartbeat; sleep 5; done#do sleep 5; done#' "$T/repo/production/orders/compose.yaml"
ORDERS_BAD=$(commit "bad worker: no heartbeat")
worker_rev() { docker inspect -f '{{index .Config.Labels "cd.doco.deployment.target.sha"}}' "$ORDERS-worker-1"; }
wait_for 120 bash -c "[[ \$(docker inspect -f '{{.State.Health.Status}}' $ORDERS-worker-1) == unhealthy ]]" ||
  fail "bad worker never became unhealthy"
guard || true
guard || true
wait_for 120 is_healthy "$ORDERS" worker || fail "orders not restored"
[[ $(worker_rev) != "$ORDERS_BAD" && $(psql_ "select v from proof") == 42 ]] || fail "orders revision or data"
[[ $(docker exec "$ORDERS-db-1" printenv POSTGRES_PASSWORD) == test-only-production ]] || fail "secret lost on restore"
echo "ok 10 - database stack restored: previous worker, same data, same secret"
echo PASS
