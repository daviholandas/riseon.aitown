# shellcheck shell=bash
# shellcheck disable=SC2016,SC2029,SC2154
# Application checks through the deployer exactly as the playbook installs it: deploy repository, state.json,
# textfile metrics and the systemd timer. The private signing key stays on the controller.
CFG=/etc/aitown-handover/deployer.json
BB=docker.io/library/busybox:1.37.0-musl@sha256:ab3c17bffe320906cb217e1ef8d840a2c188a4a133b53216f6f10acb6360981d
REGISTRY=docker.io/library/registry:3@sha256:b16f50434f3fc0f545c4b340b166b0d80f229c027859729bff1407396d006586

# One deployer run of the installed unit that starts after this call (the timer may be in the middle of one).
deploy() {
  vm 'while [ "$(systemctl show -p ActiveState --value aitown-deployer.service)" = activating ]; do sleep 1; done
      systemctl reset-failed aitown-deployer.service 2>/dev/null || true # back-to-back runs hit the start limit
      systemctl start aitown-deployer.service' || { vm 'journalctl -u aitown-deployer -n 8 --no-pager | cut -c1-400' || true; return 1; }
}
state() { vm "jq -r .$2 /var/lib/aitown/deployer/apps/*$1/state.json"; }
metrics() { vm 'curl -fsS http://127.0.0.1:9100/metrics | grep "^aitown_"'; }
cid() { vm "docker ps -q --filter label=com.docker.compose.project=$1 --filter label=com.docker.compose.service=${2:-web}"; }

# release <script> <message>: change the deploy repository and commit.
release() { ctl sh -c "cd /lab/deploy && $1 && git add -A && git commit -qm '$2'" </dev/null; }

site() { ctl curl -fsS -m 5 --cacert /lab/caddy-root.crt --resolve "$1:443:$2" "https://$1/"; } # host address
caddy_ca() {
  vm 'docker compose --project-directory /opt/aitown/handover exec -T caddy cat /data/caddy/pki/authorities/local/root.crt' |
    ctl sh -c 'cat >/lab/caddy-root.crt'
}
pages_up() {
  [[ $(site hello.example.com "$VM_IP") == "hello from production"* ]] &&
    [[ $(site hello-staging.internal.example.com "$TS_IP") == "hello from staging"* ]]
}
all_ok() {
  vm 'for a in staging-hello production-hello staging-orders production-orders; do
        [ "$(jq -r .Status /var/lib/aitown/deployer/apps/$a/state.json)" = ok ]; done'
}

app_deploy() {
  # Also resets a kept lab: the good revision and an empty deployer state.
  ctl sh -c 'cd /lab/deploy && git reset -q --hard good && git clean -qfd'
  vm 'systemctl stop aitown-deployer.timer aitown-deployer.service
      for p in staging-hello production-hello staging-orders production-orders; do
        docker ps -aq --filter label=com.docker.compose.project=$p | xargs -r docker rm -f >/dev/null
        docker volume ls -q --filter label=com.docker.compose.project=$p | xargs -r docker volume rm >/dev/null
      done
      rm -rf /var/lib/aitown/deployer/apps /var/lib/aitown/deployer/repo.git'
  ctl sh -c 'nc -z 127.0.0.1 9418 || git daemon --detach --export-all --base-path=/lab /lab/deploy'
  local start=$SECONDS
  vm 'systemctl start aitown-deployer.timer'
  # Nothing is run by hand: the timer must deploy everything.
  wait_for 600 all_ok || {
    vm 'journalctl -u aitown-deployer -n 15 --no-pager | cut -c1-400; head -c 2000 /var/lib/aitown/deployer/apps/*/state.json' || true
    echo "FAIL: the timer did not bring the four stacks up"
    return 1
  }
  echo "ok: the deployer timer alone deployed hello and orders (PostgreSQL, SOPS secret) to both environments ($((SECONDS - start))s)"
  caddy_ca
  wait_for 60 pages_up || { echo "FAIL: Caddy does not serve the sites"; return 1; }
  # Caddy answers an unknown host with an empty 200: what matters is that the private content never comes out.
  local leak
  leak=$(site hello-staging.internal.example.com "$VM_IP" || true)
  leak+=$(ctl curl -sS -m 5 --cacert /lab/caddy-root.crt --resolve "hello.example.com:443:$VM_IP" \
    -H 'Host: hello-staging.internal.example.com' https://hello.example.com/ || true)
  [[ $leak != *"hello from staging"* ]] || { echo "FAIL: private site served on the public address"; return 1; }
  : >"$LAB/apps.deployed"
  echo "ok: Caddy (internal CA) serves production on the public address and staging only on the tailnet"
  local m
  m=$(metrics)
  grep -q 'aitown_deploy_ok{stack="production-hello",status="ok"} 1' <<<"$m" &&
    grep -q '^aitown_deployer_fetch_success 1' <<<"$m" || { echo "FAIL: deploy metrics not exposed by node_exporter: $m"; return 1; }
  echo "ok: deploy and fetch metrics scraped through node_exporter"
}

app_rollback() {
  local good staging start
  # This step alone runs with the production deadlines (RetrySeconds stays short).
  vm "cp -p $CFG /root/deployer.json.rehearsal
      jq '.WaitSeconds = 180 | .StabilitySeconds = 120' /root/deployer.json.rehearsal >$CFG"
  echo "note: deployer timings $(vm "jq -c '{WaitSeconds, StabilitySeconds, RetrySeconds}' $CFG")"
  good=$(state production-hello Applied)
  staging=$(cid staging-hello)
  release "sed -i 's#\"/www\"\\]#\"/nowhere\"]#' production/hello/compose.yaml" 'bad release'
  start=$SECONDS
  deploy || true
  [[ $(state production-hello Status) == rolled_back ]] || { echo "FAIL: status=$(state production-hello Status)"; return 1; }
  [[ $(state production-hello Applied) == "$good" ]] || { echo "FAIL: applied revision changed"; return 1; }
  local took=$((SECONDS - start))
  wait_for 60 pages_up || { echo "FAIL: previous version not served"; return 1; }
  [[ $(cid staging-hello) == "$staging" ]] || { echo "FAIL: staging was recreated"; return 1; }
  grep -q 'production-hello",status="rolled_back"} 0' <<<"$(metrics)" || { echo "FAIL: rollback metric missing"; return 1; }
  echo "ok: broken release rolled back in ${took}s; previous version served; staging untouched; metric says rolled_back"
  local restored
  restored=$(cid production-hello)
  deploy
  [[ $(cid production-hello) == "$restored" ]] || { echo "FAIL: rejected content re-applied"; return 1; }
  release "sed -i 's#\"/nowhere\"\\]#\"/www\"]#' production/hello/compose.yaml" 'fix'
  deploy
  [[ $(state production-hello Status) == ok ]] || { echo "FAIL: fixed release status=$(state production-hello Status)"; return 1; }
  echo "ok: the rejected content is not retried; going back to the accepted content is ok"

  # Healthy at first, dead after a minute: --wait accepts it, only the stability window can catch it.
  good=$(state production-hello Applied)
  release "sed -i 's#^    command: .*#    command: [\"sh\", \"-c\", \"httpd -p 8080 -h /www; sleep 60; exit 1\"]#' production/hello/compose.yaml" 'late crash'
  start=$SECONDS
  deploy || true
  took=$((SECONDS - start))
  [[ $(state production-hello Status) == rolled_back && $(state production-hello Applied) == "$good" ]] ||
    { echo "FAIL: late crash status=$(state production-hello Status)"; return 1; }
  ((took >= 55)) || { echo "FAIL: late crash rejected after ${took}s, before it happened"; return 1; }
  wait_for 60 pages_up || { echo "FAIL: previous version not served"; return 1; }
  echo "ok: release that dies after 60s caught by the stability window and rolled back in ${took}s"

  release "git show HEAD~1:production/hello/compose.yaml >production/hello/compose.yaml &&
    sed -i 's#^    pids_limit: 64#&\\n    environment: {RELEASE: \"2\"}#' production/hello/compose.yaml" 'new release'
  start=$SECONDS
  deploy
  took=$((SECONDS - start))
  [[ $(state production-hello Status) == ok && $(state production-hello Applied) != "$good" ]] ||
    { echo "FAIL: new release status=$(state production-hello Status)"; return 1; }
  ((took >= 120)) || { echo "FAIL: new release accepted after ${took}s, inside the window"; return 1; }
  echo "ok: a good new release is accepted only after the whole window (${took}s)"
  vm "cp -p /root/deployer.json.rehearsal $CFG"
}

# refused <label> <edit of production/hello/compose.yaml>
refused() {
  local label=$1 before status cause after
  before=$(cid production-hello)
  release "cp production/hello/compose.yaml /tmp/hello.bak && $2" "forbidden: $label"
  deploy || true
  status=$(state production-hello Status) cause=$(state production-hello Cause)
  after=$(cid production-hello)
  release "cp /tmp/hello.bak production/hello/compose.yaml" "revert: $label"
  deploy
  [[ $status == refused && -n $before && $before == "$after" ]] || { echo "FAIL: $label not refused (status=$status)"; return 1; }
  echo "ok: $label refused, containers untouched: ${cause:0:110}"
}

app_policy() {
  refused privileged "sed -i 's#^    pids_limit: 64#&\\n    privileged: true#' production/hello/compose.yaml"
  refused docker.sock "sed -i 's#^      - ./www:/www:ro#&\\n      - /var/run/docker.sock:/var/run/docker.sock#' production/hello/compose.yaml"
  refused writable-bind "sed -i 's#\\./www:/www:ro#./www:/www#' production/hello/compose.yaml"
  refused host-network "sed -i 's#^    pids_limit: 64#&\\n    network_mode: host#' production/hello/compose.yaml"
  refused public-port "sed -i 's#127.0.0.1:#0.0.0.0:#' production/hello/compose.yaml"
  [[ $(state production-hello Status) == ok ]] || { echo "FAIL: not ok after reverting"; return 1; }
}

# Own images need a signature of a key installed by the playbook. The registry is a throwaway one inside the node,
# on loopback; the controller signs through an SSH tunnel, so the private key never reaches the node.
app_signed() {
  local reg=127.0.0.1:5000 digests signed unsigned other
  vm "docker rm -f t-registry >/dev/null 2>&1 || true
      docker run -d --name t-registry -p $reg:5000 $REGISTRY >/dev/null
      for i in \$(seq 30); do curl -fsS http://$reg/v2/ >/dev/null && break; sleep 1; done"
  digests=$(vm <<SH
for v in signed unsigned other; do
  printf 'FROM %s\nLABEL variant=%s\n' '$BB' \$v | docker build -q -t $reg/own/app:\$v - >/dev/null
  docker push -q $reg/own/app:\$v >/dev/null
  docker inspect -f '{{index .RepoDigests 0}}' $reg/own/app:\$v | sed 's/.*@//'
  docker rmi $reg/own/app:\$v >/dev/null
done
SH
  )
  { read -r signed; read -r unsigned; read -r other; } <<<"$digests"
  ctl sh -c "ssh ${SSH_OPTS[*]} -f -N -M -S /tmp/tunnel -o ExitOnForwardFailure=yes -L 5000:$reg ops@$TS_IP >/dev/null 2>&1" </dev/null
  ctl sh -c "cd /lab && cosign signing-config create --out signing-config.json &&
    COSIGN_PASSWORD= cosign sign --yes --key cosign.key --signing-config signing-config.json $reg/own/app@$signed &&
    COSIGN_PASSWORD= cosign sign --yes --key other.key --signing-config signing-config.json $reg/own/app@$other" </dev/null
  ctl ssh "${SSH_OPTS[@]}" -S /tmp/tunnel -O exit "ops@$TS_IP" </dev/null

  local before v
  before=$(cid staging-hello)
  for v in unsigned other; do
    release "sed -i 's#image: .*#image: $reg/own/app@${!v}#' staging/hello/compose.yaml" "$v image"
    deploy || true
    [[ $(state staging-hello Status) == refused && $(cid staging-hello) == "$before" ]] ||
      { echo "FAIL: $v image not refused: $(state staging-hello Status) $(state staging-hello Cause | cut -c1-200)"; return 1; }
    echo "ok: own image $([[ $v == other ]] && echo 'signed with another key' || echo 'without signature') refused: $(state staging-hello Cause | cut -c1-70)"
  done
  release "sed -i 's#image: .*#image: $reg/own/app@$signed#' staging/hello/compose.yaml" 'signed image'
  deploy
  [[ $(state staging-hello Status) == ok && $(cid staging-hello) != "$before" ]] ||
    { echo "FAIL: signed image rejected: $(state staging-hello Cause | cut -c1-300)"; return 1; }
  echo "ok: own image signed with the installed key is verified, pulled and deployed"
  release "git show good:staging/hello/compose.yaml >staging/hello/compose.yaml" 'back to the public image'
  deploy
  vm 'docker rm -f -v t-registry >/dev/null'
}

psql_() { vm "docker exec \$(docker ps -q --filter name=$1-orders-db) psql -U postgres -v ON_ERROR_STOP=1 -tAc '$2'"; }

app_removed() {
  psql_ staging 'drop table if exists keep; create table keep(v int); insert into keep values (7)' >/dev/null
  local volume hello
  volume=$(vm 'docker volume ls -q --filter label=com.docker.compose.project=staging-orders')
  hello=$(cid staging-hello)
  release 'git rm -rq staging/orders' 'remove staging orders'
  deploy
  [[ -z $(vm 'docker ps -aq --filter label=com.docker.compose.project=staging-orders') ]] || { echo "FAIL: removed app still running"; return 1; }
  [[ -n $volume && $(vm "docker volume ls -q --filter name=$volume") == "$volume" ]] || { echo "FAIL: volume deleted"; return 1; }
  grep -q 'aitown_deploy_removed{stack="staging-orders"} 1' <<<"$(metrics)" || { echo "FAIL: removal metric missing"; return 1; }
  [[ $(cid staging-hello) == "$hello" ]] || { echo "FAIL: another app was touched"; return 1; }
  release 'git checkout -q good -- staging/orders' 'add staging orders again'
  deploy
  [[ $(psql_ staging 'select v from keep') == 7 ]] || { echo "FAIL: data lost after adding the app again"; return 1; }
  echo "ok: app removed from the repository is stopped, volume kept, metric set; added again it finds its data"
}

app_drift() {
  local before start=$SECONDS
  before=$(cid production-hello)
  vm "docker rm -f $before >/dev/null"
  back() { [[ -n $(cid production-hello) && $(cid production-hello) != "$before" ]] && pages_up; }
  wait_for 200 back || { echo "FAIL: removed container did not come back"; return 1; }
  echo "ok: removed container came back with no manual action ($((SECONDS - start))s)"
}

app_backup() {
  [[ -n $(vm 'docker ps -q --filter name=production-orders-db') ]] || { echo "SKIP: no database deployed"; return 75; }
  # A local repository instead of S3: only the restic container's mounts change.
  vm <<SH
mkdir -p /var/lib/aitown-test/repo /etc/systemd/system/aitown-handover-backup.service.d
chmod 0777 /var/lib/aitown-test/repo
printf '[Service]\nEnvironment="RESTIC_DOCKER_ARGS=-v /var/lib/aitown-test/repo:/repo --network none"\n' \
  >/etc/systemd/system/aitown-handover-backup.service.d/test-repo.conf
systemctl daemon-reload
docker volume create --label aitown.backup=true t-files >/dev/null
docker run --rm -v t-files:/d $BB sh -c 'echo upload-42 >/d/file && chown 1234:1234 /d/file'
SH
  psql_ production 'drop table if exists proof; create table proof(v int); insert into proof values (42)' >/dev/null
  vm 'systemctl start aitown-handover-backup.service || { journalctl -u aitown-handover-backup -n 25 --no-pager; exit 1; }'
  vm 'grep -q "last_run_success{backup=\"handover\"} 1" /var/lib/aitown/textfile/aitown_backup_handover.prom'
  psql_ production 'drop table proof' >/dev/null
  vm <<'SH'
docker volume rm t-files >/dev/null
img=$(sed -n 's/^RESTIC_IMAGE=//p' /usr/local/sbin/aitown-handover-backup)
rm -rf /var/lib/aitown-test/restore && mkdir -p /var/lib/aitown-test/restore
docker run --rm --network none --env-file /etc/aitown-handover/restic.env -v /var/lib/aitown-test/repo:/repo \
  -v /var/lib/aitown-test/restore:/restore $img restore latest --tag handover --target /restore >/dev/null
r=/var/lib/aitown-test/restore/backup
grep -qx upload-42 $r/volumes/t-files/file
[ "$(stat -c %u $r/volumes/t-files/file)" = 1234 ]
dump=$(ls $r/dumps/production-orders_db.dump)
db=$(docker ps -q --filter name=production-orders-db)
docker exec -i $db psql -q -U postgres <$dump >/dev/null 2>&1 || true
rm -rf /var/lib/aitown-test/restore
SH
  [[ $(psql_ production 'select v from proof') == 42 ]] || { echo "FAIL: row not restored"; return 1; }
  echo "ok: restic (local repository) backup by the real unit; volume file with ownership and database table restored"
}
