# shellcheck shell=bash
# shellcheck disable=SC2016,SC2029,SC2154
# Application checks against the deployer's interface: config JSON, state.json and textfile metrics.
# Replace install_deployer when the playbook installs the deployer itself (it is then used as installed).
CFG=/etc/aitown-products/deployer.json

deploy_repo_serve() {
  ctl sh -c 'nc -z 127.0.0.1 9418 || git daemon --detach --export-all --base-path=/lab /lab/deploy'
}

# put <path> <mode>: write stdin to a file on the node.
put() { ctl ssh "${SSH_OPTS[@]}" "ops@$TS_IP" "sudo sh -c 'cat >$1.new && chmod $2 $1.new && mv $1.new $1'"; }

# With a playbook that still installs doco-cd: stop it and install the deployer by hand, outside the playbook.
install_deployer() {
  deploy_repo_serve
  # Start every run from the good release and an empty deployer state (steps can be repeated on a kept lab).
  ctl sh -c 'cd /lab/deploy && git reset -q --hard good && git clean -qfd'
  vm 'rm -f /etc/systemd/system/aitown-deployer.service.d/test-umask.conf
      if [ -e /var/lib/aitown-test.deployer-by-hand ]; then
        ids=$(docker ps -aq --filter label=com.docker.compose.project); for i in $ids; do
          p=$(docker inspect -f "{{index .Config.Labels \"com.docker.compose.project\"}}" $i)
          case $p in aitown-products) ;; *) docker rm -f -v $i >/dev/null ;; esac; done
        rm -rf /var/lib/aitown/deployer /usr/local/sbin/aitown-deployer
      fi
      systemctl daemon-reload'
  if vm "test -e $CFG && test -x /usr/local/sbin/aitown-deployer"; then
    echo "note: deployer installed by the playbook"
    return 0
  fi
  echo "note: the current playbook does not install the deployer; installed here by the test (doco-cd stopped)"
  vm 'docker compose --project-directory /opt/aitown/products stop doco-cd >/dev/null 2>&1 || true
      touch /var/lib/aitown-test.doco-stopped
      systemctl disable --now aitown-rollback-guard.timer >/dev/null 2>&1 || true'
  vm 'touch /var/lib/aitown-test.deployer-by-hand'
  local f
  for f in aitown-deployer sops; do
    ctl cat "/usr/local/bin/$f" | put "/usr/local/sbin/$f" 0755
  done
  for f in aitown-deployer.service aitown-deployer.timer; do
    ctl cat "/lab/src/nodes/products/deployer/$f" | put "/etc/systemd/system/$f" 0644
  done
  jq --arg repo "git://$CTL_IP/deploy" '.Repo=$repo | .TokenFile="" | .Signed=[]' "$NODE/deployer/deployer.example.json" |
    put "$CFG" 0600
  vm 'systemctl daemon-reload; ln -sf /usr/local/sbin/sops /usr/local/bin/sops'
}

# One deployer run, through the installed unit.
deploy() { vm 'systemctl start aitown-deployer.service' || { vm 'journalctl -u aitown-deployer -n 15 --no-pager' || true; return 1; }; }
state() { vm "jq -r .$2 \$(jq -r .StateDir $CFG)/apps/*$1/state.json"; }
metrics() { vm "cat \$(jq -r .MetricsFile $CFG)"; }
cid() { vm "docker ps -q --filter label=com.docker.compose.project=$1 --filter label=com.docker.compose.service=${2:-web}"; }

# repo <script>: change the deploy repository and commit.
release() {
  ctl sh -c "cd /lab/deploy && $1 && git add -A && git commit -qm '$2'" </dev/null
}

site() { # host address
  ctl curl -fsS -m 5 --cacert /lab/caddy-root.crt --resolve "$1:443:$2" "https://$1/"
}
caddy_ca() {
  vm 'docker compose --project-directory /opt/aitown/products exec -T caddy cat /data/caddy/pki/authorities/local/root.crt' |
    ctl sh -c 'cat >/lab/caddy-root.crt'
}
pages_up() {
  [[ $(site hello.example.com "$VM_IP") == "hello from production"* ]] &&
    [[ $(site hello-staging.internal.example.com "$TS_IP") == "hello from staging"* ]]
}

app_deploy() {
  local bad=0
  install_deployer
  if ! deploy || [[ $(state production-hello Status) != ok || $(state staging-hello Status) != ok ]]; then
    echo "FAIL: deployer as shipped does not bring hello up: status=$(state production-hello Status) cause=$(state production-hello Cause | tr '\n' ' ' | cut -c1-250)"
    bad=1
    # Keep testing the rest: the unit's UMask=0077 makes the release unreadable to non-root containers.
    vm 'mkdir -p /etc/systemd/system/aitown-deployer.service.d
        printf "[Service]\nUMask=0022\n" >/etc/systemd/system/aitown-deployer.service.d/test-umask.conf
        systemctl daemon-reload; rm -rf "$(jq -r .StateDir '"$CFG"')"/apps'
    echo "note: retried with a UMask=0022 drop-in"
    deploy
  fi
  local s
  for s in staging-hello production-hello staging-orders production-orders; do
    [[ $(state "$s" Status) == ok ]] || { echo "FAIL: $s status=$(state "$s" Status) $(state "$s" Cause | cut -c1-200)"; return 1; }
  done
  echo "ok: hello and orders (PostgreSQL, SOPS secret) deployed to staging and production"
  caddy_ca
  wait_for 60 pages_up || { echo "FAIL: Caddy does not serve the sites"; site hello.example.com "$VM_IP" || true; return 1; }
  # Caddy answers an unknown host with an empty 200: what matters is that the private content never comes out,
  # neither with its own name on the public address nor with a forged Host header behind the public name.
  local leak
  leak=$(site hello-staging.internal.example.com "$VM_IP" || true)
  leak+=$(ctl curl -sS -m 5 --cacert /lab/caddy-root.crt --resolve "hello.example.com:443:$VM_IP" \
    -H 'Host: hello-staging.internal.example.com' https://hello.example.com/ || true)
  [[ $leak != *"hello from staging"* ]] || { echo "FAIL: private site served on the public address"; return 1; }
  : >"$LAB/apps.deployed"
  echo "ok: Caddy (internal CA) serves production on the public address and staging only on the tailnet"
  metrics | grep -q 'aitown_deploy_ok{.*production-hello",status="ok"} 1' || { echo "FAIL: deploy metric missing"; return 1; }
  if vm 'curl -fsS http://127.0.0.1:9100/metrics | grep -q "^aitown_deploy_ok"'; then
    echo "ok: deploy metrics scraped through node_exporter"
  else
    echo "FAIL: node_exporter does not expose the deployer metrics: $(vm "stat -c '%a %U %n' \$(jq -r .MetricsFile $CFG)")"
    bad=1
  fi
  return $bad
}

app_rollback() {
  local good staging
  good=$(state production-hello Applied)
  staging=$(cid '*staging-hello' 2>/dev/null || true)
  staging=$(vm 'docker ps -q --filter name=staging-hello')
  release "sed -i 's#\"/www\"\\]#\"/nowhere\"]#' production/hello/compose.yaml" 'bad release'
  local start=$SECONDS
  deploy || true
  local took=$((SECONDS - start))
  [[ $(state production-hello Status) == rolled_back ]] || { echo "FAIL: status=$(state production-hello Status)"; return 1; }
  [[ $(state production-hello Applied) == "$good" ]] || { echo "FAIL: applied revision changed"; return 1; }
  wait_for 60 pages_up || { echo "FAIL: previous version not served"; return 1; }
  [[ $(vm 'docker ps -q --filter name=staging-hello') == "$staging" ]] || { echo "FAIL: staging was recreated"; return 1; }
  metrics | grep -q 'production-hello",status="rolled_back"} 0' || { echo "FAIL: rollback metric missing"; return 1; }
  echo "ok: broken release rolled back to the previous one in ${took}s; site serves it; staging untouched; metric says rolled_back"
  local restored
  restored=$(vm 'docker ps -q --filter name=production-hello')
  deploy
  [[ $(vm 'docker ps -q --filter name=production-hello') == "$restored" ]] || { echo "FAIL: rejected content re-applied"; return 1; }
  release "sed -i 's#\"/nowhere\"\\]#\"/www\"]#' production/hello/compose.yaml" 'fix'
  deploy
  [[ $(state production-hello Status) == ok ]] || { echo "FAIL: fixed release status=$(state production-hello Status)"; return 1; }
  echo "ok: the rejected content is not retried; the fixed release is accepted"
}

# refused <label> <edit of production/hello/compose.yaml>
refused() {
  local label=$1 before
  before=$(vm 'docker ps -q --filter name=production-hello')
  release "cp production/hello/compose.yaml /tmp/hello.bak && $2" "forbidden: $label"
  deploy || true
  local status cause after
  status=$(state production-hello Status) cause=$(state production-hello Cause)
  after=$(vm 'docker ps -q --filter name=production-hello')
  release "cp /tmp/hello.bak production/hello/compose.yaml" "revert: $label"
  deploy
  [[ $status == refused && $before == "$after" ]] || { echo "FAIL: $label not refused (status=$status)"; return 1; }
  echo "ok: $label refused, containers untouched: ${cause:0:110}"
}

app_policy() {
  refused privileged "sed -i 's#^    pids_limit: 64#&\\n    privileged: true#' production/hello/compose.yaml"
  refused docker.sock "sed -i 's#^      - ./www:/www:ro#&\\n      - /var/run/docker.sock:/var/run/docker.sock#' production/hello/compose.yaml"
  refused host-network "sed -i 's#^    pids_limit: 64#&\\n    network_mode: host#' production/hello/compose.yaml"
  refused public-port "sed -i 's#127.0.0.1:#0.0.0.0:#' production/hello/compose.yaml"
  [[ $(state production-hello Status) == ok ]] || { echo "FAIL: not ok after reverting"; return 1; }
}

psql_() { vm "docker exec \$(docker ps -q --filter name=production-orders-db) psql -U postgres -v ON_ERROR_STOP=$1 -tAc '$2'"; }

app_backup() {
  [[ -n $(vm 'docker ps -q --filter name=production-orders-db') ]] || { echo "SKIP: no database deployed"; return 75; }
  # A local repository instead of S3: only the restic container's mounts change.
  vm <<'SH'
mkdir -p /var/lib/aitown-test/repo /etc/systemd/system/aitown-products-backup.service.d
chmod 0777 /var/lib/aitown-test/repo
printf '[Service]\nEnvironment="RESTIC_DOCKER_ARGS=-v /var/lib/aitown-test/repo:/repo --network none"\n' \
  >/etc/systemd/system/aitown-products-backup.service.d/test-repo.conf
systemctl daemon-reload
BB=docker.io/library/busybox:1.37.0-musl@sha256:ab3c17bffe320906cb217e1ef8d840a2c188a4a133b53216f6f10acb6360981d
docker volume create --label aitown.backup=true t-files >/dev/null
docker run --rm -v t-files:/d $BB sh -c 'echo upload-42 >/d/file && chown 1234:1234 /d/file'
SH
  psql_ 1 'drop table if exists proof; create table proof(v int); insert into proof values (42)' >/dev/null
  vm 'systemctl start aitown-products-backup.service || { journalctl -u aitown-products-backup -n 25 --no-pager; exit 1; }'
  vm 'grep -q "last_run_success{backup=\"products\"} 1" /var/lib/aitown/textfile/aitown_backup_products.prom'
  psql_ 1 'drop table proof' >/dev/null
  vm <<'SH'
docker volume rm t-files >/dev/null
img=$(sed -n 's/^RESTIC_IMAGE=//p' /usr/local/sbin/aitown-products-backup)
rm -rf /var/lib/aitown-test/restore && mkdir -p /var/lib/aitown-test/restore
docker run --rm --network none --env-file /etc/aitown-products/restic.env -v /var/lib/aitown-test/repo:/repo \
  -v /var/lib/aitown-test/restore:/restore $img restore latest --tag products --target /restore >/dev/null
r=/var/lib/aitown-test/restore/backup
grep -qx upload-42 $r/volumes/t-files/file
[ "$(stat -c %u $r/volumes/t-files/file)" = 1234 ]
dump=$(ls $r/dumps/*production-orders_db.dump)
db=$(docker ps -q --filter name=production-orders-db)
docker exec -i $db psql -q -U postgres <$dump >/dev/null 2>&1 || true
rm -rf /var/lib/aitown-test/restore
SH
  [[ $(psql_ 1 'select v from proof') == 42 ]] || { echo "FAIL: row not restored"; return 1; }
  echo "ok: restic (local repository) backup by the real unit; volume file with ownership and database table restored"
}
