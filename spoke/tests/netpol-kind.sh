#!/usr/bin/env bash
# Proves the control-plane default-deny NetworkPolicies (ADR-0008) on a throwaway kind cluster (Kubernetes v1.37):
# `argocd`, `gateway-system` and `cert-manager` are default-deny, yet
#   - Argo CD still renders (repo-server -> Git and Helm hosts on 443) and syncs (controller -> kube-apiserver);
#     a control run without the repo-server egress rule shows the policy is really enforced;
#   - cert-manager still installs (kube-apiserver webhook calls, hook Job), issues a Certificate, and its controller
#     (only) reaches the public Cloudflare/ACME endpoints and public DNS;
#   - Envoy Gateway still routes: CI-style client -> Envoy internal-gateway (container port 10443) -> Forgejo-shaped
#     and Argo CD backends, and the public-gateway proxy accepts only cloudflared.
# Uses the REAL spoke/policies/{namespaces,network-policies}.yaml, the real Helm values and the real routes
# (domain rewritten to a test name). Needs network access (GitHub, Helm repos, container registries).
# Requires: docker, kind, kubectl, helm, openssl. Usage: spoke/tests/netpol-kind.sh [--keep]
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CLUSTER="${KIND_CLUSTER_NAME:-aitown-netpol}"
NODE_IMAGE="${KIND_NODE_IMAGE:-kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5}"
CURL_IMAGE="docker.io/curlimages/curl:8.11.1@sha256:c1fe1679c34d9784c1b0d1e5f62ac0a79fca01fb6377cdd33e90473c6f9f9a69"
BUSYBOX_IMAGE="docker.io/library/busybox:1.37@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"
KEEP=0
[[ "${1:-}" == "--keep" ]] && KEEP=1
K="kubectl --context kind-${CLUSTER}"
H="helm --kube-context kind-${CLUSTER}"
WORK="$(mktemp -d)"
FAILED=0
POLICIES="$ROOT_DIR/spoke/policies"
ROUTES_DOMAIN="test.invalid"

# Hosts with a low fs.inotify.max_user_instances (several kind clusters at once) crash-loop kube-proxy with
# "too many open files": retry until it stays up, so a transient shortage does not fail the test spuriously.
ensure_kube_proxy() {
  for _ in $(seq 1 40); do
    $K -n kube-system wait pod -l k8s-app=kube-proxy --for=condition=Ready --timeout=20s >/dev/null 2>&1 && return 0
    $K -n kube-system delete pod -l k8s-app=kube-proxy >/dev/null 2>&1 || true
  done
  echo "kube-proxy never became Ready (host inotify/file-descriptor limits?)"; return 1
}
# ...and keep restarting it during the run if the shortage comes back (killed by the cleanup trap).
keep_kube_proxy_alive() {
  ( while sleep 10; do
      $K -n kube-system get pod -l k8s-app=kube-proxy --no-headers 2>/dev/null | grep -Eq 'Error|CrashLoopBackOff' && $K -n kube-system delete pod -l k8s-app=kube-proxy >/dev/null 2>&1
    done ) &
  KEEPER_PID=$!
}

cleanup() { [[ -n "${KEEPER_PID:-}" ]] && kill "$KEEPER_PID" 2>/dev/null; rm -rf "$WORK"; [[ "$KEEP" == "1" ]] || kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true; }
trap cleanup EXIT

ok()   { echo "PASS  $1"; }
bad()  { echo "FAIL  $1"; FAILED=1; }
yaml_values() { # file -> Helm values (valuesObject) on stdout
  awk '/valuesObject:/{f=1;next} /^  destination:/{f=0} f' "$1" | sed 's/^        //' | sed '/^---/,$d'
}
chart_version() { # file -> spec.source.targetRevision on stdout
  awk '/targetRevision:/{gsub(/"/,"",$2); print $2; exit}' "$1"
}
wait_argocd_rollout() {
  local res p ready
  for res in deploy/argocd-redis deploy/argocd-repo-server deploy/argocd-server statefulset/argocd-application-controller; do
    if ! $K -n argocd rollout status "$res" --timeout=300s; then
      echo "FAIL  rollout status timed out for argocd/${res}" >&2
      $K -n argocd get pods -o wide >&2 || true
      $K -n argocd get events --sort-by=.lastTimestamp 2>&1 | tail -n 40 >&2 || true
      while IFS= read -r p; do
        [[ -z "$p" ]] && continue
        ready="$($K -n argocd get pod "$p" -o jsonpath='{range .status.containerStatuses[*]}{.ready}{" "}{end}' 2>/dev/null || true)"
        if [[ -z "$ready" || "$ready" == *"false"* ]]; then
          echo "--- describe argocd/${p} ---" >&2
          $K -n argocd describe pod "$p" 2>&1 | tail -n 60 >&2 || true
          echo "--- logs argocd/${p} ---" >&2
          $K -n argocd logs "$p" --all-containers --tail=40 >&2 || true
        fi
      done < <($K -n argocd get pods -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null || true)
      return 1
    fi
  done
}

# probe <namespace> <labels k=v,k=v> <image> <timeout-seconds> <command...>: runs a restricted-compliant Pod to
# completion; returns 0 when the command succeeded.
probe() {
  local ns="$1" labels="$2" image="$3" timeout="$4"; shift 4
  local name="probe-$RANDOM" lbl="" kv phase
  IFS=',' read -ra pairs <<<"$labels"
  for kv in "${pairs[@]}"; do lbl+="    ${kv%%=*}: \"${kv#*=}\""$'\n'; done
  cat <<YAML | $K apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata:
  name: $name
  namespace: $ns
  labels:
$lbl
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  securityContext: {runAsNonRoot: true, runAsUser: 1000, runAsGroup: 1000, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: probe
      image: $image
      command: ["/bin/sh", "-c", "$*"]
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}}
YAML
  for _ in $(seq 1 $((timeout + 90))); do
    phase="$($K -n "$ns" get pod "$name" -o jsonpath='{.status.phase}' 2>/dev/null || true)"
    [[ "$phase" == "Succeeded" || "$phase" == "Failed" ]] && break
    sleep 1
  done
  $K -n "$ns" logs "$name" 2>/dev/null | tail -3 | sed 's/^/        /' || true
  $K -n "$ns" delete pod "$name" --wait=false >/dev/null 2>&1 || true
  [[ "$phase" == "Succeeded" ]]
}

app_state() { $K -n argocd get application "$1" -o jsonpath='{.status.sync.status}|{range .status.conditions[*]}{.type},{end}' 2>/dev/null || true; }
wait_app() { # name, expected-regex, timeout seconds
  local s
  for _ in $(seq 1 "$3"); do
    s="$(app_state "$1")"
    [[ "$s" =~ $2 ]] && { echo "$s"; return 0; }
    sleep 1
  done
  echo "$s"; return 1
}

echo "### setup: kind cluster, namespaces (PSA), Argo CD install, default-deny seed (first-boot order)"
kind create cluster --name "$CLUSTER" --image "$NODE_IMAGE" ${KIND_CONFIG:+--config "$KIND_CONFIG"} --wait 180s >/dev/null
ensure_kube_proxy
keep_kube_proxy_alive
$K apply -f "$POLICIES/namespaces.yaml" >/dev/null

# The artifact is the one `security/artifacts.lock.yaml` pins (checksum-verified).
ARGO_URL="$(awk '/name: argocd/{f=1} f&&/url:/{gsub(/"/,"",$2); print $2; exit}' "$ROOT_DIR/security/artifacts.lock.yaml")"
ARGO_SHA="$(awk '/name: argocd/{f=1} f&&/sha256:/{gsub(/"/,"",$2); print $2; exit}' "$ROOT_DIR/security/artifacts.lock.yaml")"
curl -fsSL "$ARGO_URL" -o "$WORK/argocd-install.yaml"
echo "${ARGO_SHA}  $WORK/argocd-install.yaml" | sha256sum -c - >/dev/null
$K apply --server-side --force-conflicts -n argocd -f "$WORK/argocd-install.yaml" >/dev/null
$K -n argocd patch configmap argocd-cmd-params-cm --type merge -p '{"data":{"server.insecure":"true"}}' >/dev/null
$K -n argocd rollout restart deploy/argocd-server >/dev/null
wait_argocd_rollout

# Control: prove the CNI enforces NetworkPolicy at all before trusting any PASS below.
$K create namespace netpol-control >/dev/null
$K label namespace netpol-control pod-security.kubernetes.io/enforce=restricted >/dev/null
$K apply -f - >/dev/null <<'YAML'
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: default-deny-all, namespace: netpol-control}
spec: {podSelector: {}, policyTypes: [Ingress, Egress]}
YAML
if probe netpol-control "app=control" "$CURL_IMAGE" 30 "sleep 6; curl -sS -m 8 -o /dev/null https://acme-staging-v02.api.letsencrypt.org/directory"; then
  bad "CNI does not enforce NetworkPolicy (control pod reached the internet under default-deny): results below are meaningless"
else
  ok "control: default-deny blocks egress in this CNI"
fi

$K apply -f "$POLICIES/network-policies.yaml" >/dev/null
sleep 5

echo "### argocd: render and sync still work under default-deny"
CM_VERSION="$(chart_version "$ROOT_DIR/spoke/clusters/main/platform/cert-manager.yaml")"
cat <<YAML | $K apply -f - >/dev/null
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: render-helm, namespace: argocd}
spec:
  project: default
  source:
    repoURL: https://charts.jetstack.io
    chart: cert-manager
    targetRevision: ${CM_VERSION}
    helm: {valuesObject: {crds: {enabled: true}}}
  destination: {server: "https://kubernetes.default.svc", namespace: default}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: render-git, namespace: argocd}
spec:
  project: default
  source: {repoURL: "https://github.com/argoproj/argocd-example-apps.git", targetRevision: HEAD, path: guestbook}
  destination: {server: "https://kubernetes.default.svc", namespace: default}
  syncPolicy: {automated: {selfHeal: true}}
YAML
if s="$(wait_app render-helm '^(OutOfSync|Synced)\|$' 240)"; then ok "repo-server rendered a Helm chart from a public Helm host (state: $s)"; else bad "repo-server could not render the Helm chart (state: $s)"; fi
if s="$(wait_app render-git '^Synced\|$' 240)"; then ok "repo-server cloned Git and the controller synced through the kube-apiserver (state: $s)"; else bad "Git render/sync failed (state: $s)"; fi

echo "### argocd control: without the repo-server egress rule the same render must fail"
$K -n argocd get networkpolicy allow-argocd-repo-server-egress -o yaml > "$WORK/repo-egress.yaml"
$K -n argocd delete networkpolicy allow-argocd-repo-server-egress >/dev/null
$K -n argocd rollout restart deploy/argocd-repo-server >/dev/null # drop cached connections/state
$K -n argocd rollout status deploy/argocd-repo-server --timeout=180s >/dev/null
cat <<'YAML' | $K apply -f - >/dev/null
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: render-denied, namespace: argocd}
spec:
  project: default
  source: {repoURL: "https://github.com/argoproj/argocd-example-apps.git", targetRevision: HEAD, path: helm-guestbook}
  destination: {server: "https://kubernetes.default.svc", namespace: default}
YAML
if s="$(wait_app render-denied 'ComparisonError' 300)"; then ok "without the egress rule the render fails (state: $s): the policy is what allows it"; else bad "render still worked without the egress rule (state: $s)"; fi
$K apply -f "$WORK/repo-egress.yaml" >/dev/null 2>&1 || $K apply -f "$POLICIES/network-policies.yaml" >/dev/null
$K -n argocd rollout restart deploy/argocd-repo-server >/dev/null
$K -n argocd rollout status deploy/argocd-repo-server --timeout=180s >/dev/null

echo "### cert-manager: install, issue and reach Cloudflare/ACME only from the controller"
$H repo add jetstack https://charts.jetstack.io >/dev/null 2>&1 || true
$H repo update jetstack >/dev/null
yaml_values "$ROOT_DIR/spoke/clusters/main/platform/cert-manager.yaml" > "$WORK/cm-values.yaml"
if $H upgrade --install cert-manager jetstack/cert-manager --version "$CM_VERSION" -n cert-manager -f "$WORK/cm-values.yaml" --wait --timeout 300s >"$WORK/cm-helm.log" 2>&1; then
  ok "cert-manager installs (kube-apiserver, webhook 10250, startupapicheck hook) under default-deny"
else
  tail -n 30 "$WORK/cm-helm.log" 2>&1 | sed 's/^/        /' || true
  $K -n cert-manager get pods -o wide 2>&1 | sed 's/^/        /' || true
  $K -n cert-manager get events --sort-by=.lastTimestamp 2>&1 | tail -n 20 | sed 's/^/        /' || true
  bad "cert-manager install failed under default-deny"
fi
$K apply -f - >/dev/null <<'YAML' || bad "applying issuer/certificate through the cert-manager webhook failed"
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata: {name: selfsigned-test}
spec: {selfSigned: {}}
---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: test, namespace: default}
spec: {secretName: test-tls, dnsNames: [test.invalid], issuerRef: {name: selfsigned-test, kind: ClusterIssuer}}
YAML
if $K -n default wait certificate/test --for=condition=Ready --timeout=120s >/dev/null 2>&1; then ok "cert-manager issued a Certificate (controller -> kube-apiserver and webhook)"; else bad "Certificate not issued"; fi
CTRL="app.kubernetes.io/component=controller,app.kubernetes.io/name=cert-manager"
if probe cert-manager "$CTRL" "$CURL_IMAGE" 30 "curl -sS -m 10 -o /dev/null -w 'cloudflare api %{http_code}\n' https://api.cloudflare.com/client/v4/ && curl -sS -m 10 -o /dev/null -w 'acme %{http_code}\n' https://acme-staging-v02.api.letsencrypt.org/directory"; then
  ok "controller Pod reaches the Cloudflare API and the ACME directory on 443"; else bad "controller Pod cannot reach Cloudflare/ACME"; fi
if probe cert-manager "$CTRL" "$BUSYBOX_IMAGE" 30 "nslookup example.com 1.1.1.1 >/dev/null"; then
  ok "controller Pod reaches public DNS on 53 (DNS-01 self-check)"; else bad "controller Pod cannot reach public DNS on 53"; fi
if probe cert-manager "app.kubernetes.io/name=other" "$CURL_IMAGE" 30 "sleep 6; curl -sS -m 8 -o /dev/null https://acme-staging-v02.api.letsencrypt.org/directory"; then
  bad "a non-controller Pod in cert-manager reached the internet"; else ok "other Pods in cert-manager stay confined"; fi

echo "### gateway-system: Envoy Gateway still routes under default-deny"
mkdir -p "$WORK/tls"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -keyout "$WORK/tls/tls.key" -out "$WORK/tls/tls.crt" -subj "/CN=test" \
  -addext "subjectAltName=DNS:*.internal.${ROUTES_DOMAIN},DNS:*.${ROUTES_DOMAIN}" >/dev/null 2>&1
for s in internal-wildcard-tls apps-wildcard-tls; do
  $K -n gateway-system create secret tls "$s" --cert="$WORK/tls/tls.crt" --key="$WORK/tls/tls.key" >/dev/null
done
yaml_values "$ROOT_DIR/spoke/clusters/main/platform/envoy-gateway.yaml" > "$WORK/eg-values.yaml"
# Helm pulls the chart itself (no daemon or containerd mirror applies): in CI (KIND_CONFIG selects the mirror) try
# Google's Docker Hub cache first; Docker Hub is the default and the fallback.
EG_VERSION="$(chart_version "$ROOT_DIR/spoke/clusters/main/platform/envoy-gateway.yaml")"
eg_chart() { $H pull "oci://$1/envoyproxy/gateway-helm" --version "$EG_VERSION" -d "$WORK" >/dev/null 2>&1; }
if { { [[ -n "${KIND_CONFIG:-}" ]] && eg_chart mirror.gcr.io; } || eg_chart docker.io; } \
  && $H upgrade --install eg "$WORK/gateway-helm-${EG_VERSION}.tgz" -n gateway-system -f "$WORK/eg-values.yaml" --wait --timeout 300s >"$WORK/eg-helm.log" 2>&1; then
  ok "Envoy Gateway installs (certgen hook, controller -> kube-apiserver, webhook 9443) under default-deny"
else
  tail -n 30 "$WORK/eg-helm.log" 2>&1 | sed 's/^/        /' || true
  $K -n gateway-system get pods -o wide 2>&1 | sed 's/^/        /' || true
  bad "Envoy Gateway install failed under default-deny"
fi
$K apply -f "$POLICIES/gateway-policy.yaml" >/dev/null
sed "s/internal\.example\.com/internal.${ROUTES_DOMAIN}/g; s/example\.com/${ROUTES_DOMAIN}/g" \
  "$ROOT_DIR/spoke/clusters/main/platform/envoy-routes/internal-routes.yaml" | $K apply -f - >/dev/null
# Forgejo-shaped backend (container port 3000) in `forge`.
$K apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: forgejo, namespace: forge}
spec:
  selector: {matchLabels: {app: forgejo}}
  template:
    metadata: {labels: {app: forgejo}}
    spec:
      automountServiceAccountToken: false
      securityContext: {runAsNonRoot: true, runAsUser: 1000, runAsGroup: 1000, seccompProfile: {type: RuntimeDefault}}
      containers:
        - name: web
          image: $BUSYBOX_IMAGE
          command: ["/bin/sh", "-c", "mkdir -p /tmp/www && echo forge-backend > /tmp/www/index.html && exec httpd -f -p 3000 -h /tmp/www"]
          securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}}
---
apiVersion: v1
kind: Service
metadata: {name: forgejo-http, namespace: forge}
spec: {selector: {app: forgejo}, ports: [{port: 3000, targetPort: 3000}]}
YAML
$K -n forge rollout status deploy/forgejo --timeout=180s >/dev/null
for _ in $(seq 1 90); do
  n="$($K -n gateway-system get pods -l app.kubernetes.io/component=proxy,gateway.envoyproxy.io/owning-gateway-name=internal-gateway -o name 2>/dev/null | wc -l)"
  [[ "$n" -ge 1 ]] && break; sleep 2
done
if [[ "${n:-0}" -ge 1 ]]; then ok "internal-gateway proxy Pods carry the labels the NetworkPolicies select"; else bad "no Envoy proxy Pod with the expected labels (NetworkPolicy selectors are wrong)"; fi
$K -n gateway-system wait pod -l gateway.envoyproxy.io/owning-gateway-name=internal-gateway --for=condition=Ready --timeout=240s >/dev/null || bad "internal-gateway proxy not Ready under default-deny"
sleep 10 # xDS config propagation
STEP="aitown.io/ci-role=step"
# Envoy selects the listener by SNI, so request the real hostnames and pin them to the Service ClusterIP.
INT_IP="$($K -n gateway-system get svc -l gateway.envoyproxy.io/owning-gateway-name=internal-gateway -o jsonpath='{.items[0].spec.clusterIP}')"
fwd() { echo "curl -sSk -m ${3:-10} --resolve $1:443:$INT_IP ${2:-} https://$1/"; } # host, extra curl args, timeout
if probe ci "$STEP" "$CURL_IMAGE" 45 "$(fwd forge.internal.${ROUTES_DOMAIN}) | grep -q forge-backend && echo routed-to-forge"; then
  ok "ci step Pod -> Envoy internal-gateway -> forge backend (xDS, ingress 10443 and backend egress rules)"; else bad "routing through Envoy to the forge backend failed"; fi
if probe ci "$STEP" "$CURL_IMAGE" 45 "$(fwd argocd.internal.${ROUTES_DOMAIN} "-o /dev/null -w '%{http_code}\n'") | grep -q '^200$'"; then
  ok "Envoy -> argocd-server (HTTP backend mode, container port 8080)"; else bad "routing through Envoy to argocd-server failed"; fi
$K -n gateway-system get networkpolicy allow-envoy-internal-gateway -o yaml > "$WORK/envoy-internal.yaml"
$K -n gateway-system delete networkpolicy allow-envoy-internal-gateway >/dev/null
sleep 5
if probe ci "$STEP" "$CURL_IMAGE" 20 "$(fwd forge.internal.${ROUTES_DOMAIN} '' 6) | grep -q forge-backend"; then
  bad "routing still worked without the Envoy ingress rule (default-deny not effective)"; else ok "control: without allow-envoy-internal-gateway the route is blocked"; fi
$K apply -f "$WORK/envoy-internal.yaml" >/dev/null 2>&1 || $K apply -f "$POLICIES/network-policies.yaml" >/dev/null
sleep 5
if probe ci "$STEP" "$CURL_IMAGE" 45 "$(fwd forge.internal.${ROUTES_DOMAIN}) | grep -q forge-backend"; then
  ok "routing restored after re-applying the policy (self-heal path)"; else bad "routing not restored"; fi
PUB="$($K -n gateway-system get svc -l gateway.envoyproxy.io/owning-gateway-name=public-gateway -o jsonpath='{.items[0].spec.clusterIP}' 2>/dev/null || true)"
if [[ -n "$PUB" ]]; then
  $K -n gateway-system wait pod -l gateway.envoyproxy.io/owning-gateway-name=public-gateway --for=condition=Ready --timeout=240s >/dev/null || true
  for pol in clienttrafficpolicy/public-tls-policy backendtrafficpolicy/public-ratelimit-policy; do
    pol_ok=0
    for _ in $(seq 1 15); do
      pol_status="$($K -n gateway-system get "$pol" -o jsonpath='{range .status.ancestors[*].conditions[*]}{.type}={.status}{"\n"}{end}' 2>/dev/null || true)"
      if grep -qx 'Accepted=True' <<<"$pol_status"; then
        pol_ok=1
        break
      fi
      sleep 2
    done
    if [[ "$pol_ok" == "1" ]]; then
      ok "Envoy Gateway accepted ${pol}"
    else
      $K -n gateway-system get "$pol" -o jsonpath='{.status}' 2>&1 | sed 's/^/        /' || true
      bad "Envoy Gateway did not accept ${pol}"
    fi
  done
  if probe gateway-system "app.kubernetes.io/name=cloudflared" "$CURL_IMAGE" 45 "curl -sSk -m 10 -o /dev/null --resolve app.${ROUTES_DOMAIN}:443:${PUB} https://app.${ROUTES_DOMAIN}/"; then
    ok "cloudflared-labelled Pod reaches the public-gateway proxy (Service 443 -> container 10443)"; else bad "cloudflared cannot reach the public-gateway proxy"; fi
  if probe gateway-system "app.kubernetes.io/name=other" "$CURL_IMAGE" 30 "sleep 6; curl -sSk -m 6 -o /dev/null --resolve app.${ROUTES_DOMAIN}:443:${PUB} https://app.${ROUTES_DOMAIN}/"; then
    bad "a non-cloudflared Pod reached the public-gateway proxy"; else ok "public-gateway proxy accepts only cloudflared"; fi
else
  echo "SKIP  public-gateway Service not found (no public route attached); cloudflared path not exercised"
fi

if [[ "$FAILED" == "0" ]]; then echo "ALL NETWORK POLICY CASES PASSED"; else echo "SOME NETWORK POLICY CASES FAILED"; exit 1; fi
