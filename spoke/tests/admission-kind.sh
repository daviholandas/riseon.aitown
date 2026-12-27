#!/usr/bin/env bash
# Proves the signed-image admission design (ADR-0008) on a throwaway kind cluster (Kubernetes v1.37):
#   - a signed digest from the platform registry is ADMITTED in a product namespace;
#   - an unsigned digest, a tag-only reference (even of a signed image) and an image from another registry are REJECTED;
#   - a Deployment with an unsigned image is rejected too (policy autogen);
#   - a namespace without the `aitown.io/image-admission` label is not evaluated (the webhook is scoped);
#   - fail closed: with Kyverno unavailable, creating a Pod in a product namespace is REJECTED.
# The registry is a throwaway local `registry:3` (plain HTTP, hence Kyverno's --allowInsecureRegistry and cosign's
# --allow-http-registry); the policy under test is the real spoke/admission/image-policy.yaml with its registry
# host rewritten to the local one. Signing uses a throwaway cosign key pair (no Rekor, like the on-prem pipeline).
# Requires: docker, kind, kubectl, helm (network access for the Kyverno chart and images).
# Usage: spoke/tests/admission-kind.sh [--keep]
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CLUSTER="${KIND_CLUSTER_NAME:-aitown-admission}"
NODE_IMAGE="${KIND_NODE_IMAGE:-kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5}"
REGISTRY_IMAGE="registry:3@sha256:82f6ff4a7f982960c8aa51617fea3aabc485df6e55cce80d22deb1de36f1bc3c"
COSIGN_IMAGE="gcr.io/projectsigstore/cosign@sha256:14c59b6bf8c81a92558aef3628978860e0ca4997797cff8d1bb363d61266134d" # v3.1.7
REG_NAME="${CLUSTER}-registry"
REG_HOST="${REG_NAME}:5000"
KEEP=0
[[ "${1:-}" == "--keep" ]] && KEEP=1
K="kubectl --context kind-${CLUSTER}"
WORK="$(mktemp -d)"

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
      grep -Eq 'Error|CrashLoopBackOff' < <($K -n kube-system get pod -l k8s-app=kube-proxy --no-headers 2>/dev/null) && $K -n kube-system delete pod -l k8s-app=kube-proxy >/dev/null 2>&1
    done ) &
  KEEPER_PID=$!
}

dump_kyverno_diag() {
  echo "### kyverno diagnostics"
  $K get imagevalidatingpolicy.policies.kyverno.io/verify-product-images -o yaml 2>&1 || true
  $K get validatingwebhookconfiguration -o wide 2>&1 || true
  $K -n kyverno logs -l app.kubernetes.io/component=admission-controller --tail=120 2>&1 || true
}

cleanup() {
  [[ -n "${KEEPER_PID:-}" ]] && kill "$KEEPER_PID" 2>/dev/null
  rm -rf "$WORK"
  [[ "$KEEP" == "1" ]] && return 0
  kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
  docker rm -f "$REG_NAME" >/dev/null 2>&1 || true
}
trap cleanup EXIT

expect() { # description, expected (admit|reject), manifest on stdin
  local desc="$1" want="$2" out rc=0
  out="$($K apply --dry-run=server -f - 2>&1)" || rc=$?
  if [[ "$want" == "admit" && $rc -eq 0 ]] || [[ "$want" == "reject" && $rc -ne 0 ]]; then
    echo "PASS  $desc ($want)"
    if [[ "$want" == "reject" ]]; then echo "        $(echo "$out" | tr '\n' ' ' | cut -c1-230)"; fi
  else
    echo "FAIL  $desc: expected $want, got rc=$rc"; printf '        %s\n' "${out//$'\n'/$'\n        '}"
    touch "$WORK/failed"   # expect runs in a pipeline subshell: a variable would be lost
  fi
  return 0
}

pod() { # name namespace image
  cat <<YAML
apiVersion: v1
kind: Pod
metadata: {name: $1, namespace: $2}
spec:
  automountServiceAccountToken: false
  securityContext: {runAsNonRoot: true, runAsUser: 1000, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: app
      image: $3
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}}
YAML
}

echo "### setup: kind cluster, local registry, throwaway cosign key"
docker rm -f "$REG_NAME" >/dev/null 2>&1 || true
kind create cluster --name "$CLUSTER" --image "$NODE_IMAGE" ${KIND_CONFIG:+--config "$KIND_CONFIG"} --wait 180s >/dev/null
ensure_kube_proxy
keep_kube_proxy_alive
docker run -d --restart=always --name "$REG_NAME" --network kind -p "127.0.0.1::5000" "$REGISTRY_IMAGE" >/dev/null
REG_PORT="$(docker port "$REG_NAME" 5000/tcp | head -1 | sed 's/.*://')"
cosign() { docker run --rm --network kind --user "$(id -u):$(id -g)" -e COSIGN_PASSWORD=test-password -v "$WORK:/work" -w /work "$COSIGN_IMAGE" "$@"; }
cosign generate-key-pair >/dev/null
docker build -q -t "localhost:${REG_PORT}/test/signed:v1" - >/dev/null <<'EOF'
FROM busybox:1.37
LABEL aitown.test="signed"
EOF
docker build -q -t "localhost:${REG_PORT}/test/unsigned:v1" - >/dev/null <<'EOF'
FROM busybox:1.37
LABEL aitown.test="unsigned"
EOF
docker push -q "localhost:${REG_PORT}/test/signed:v1" >/dev/null
docker push -q "localhost:${REG_PORT}/test/unsigned:v1" >/dev/null
digest_of() { docker inspect --format '{{index .RepoDigests 0}}' "localhost:${REG_PORT}/test/$1:v1" | sed 's/.*@//'; }
SIGNED_DIGEST="$(digest_of signed)"
UNSIGNED_DIGEST="$(digest_of unsigned)"
cosign sign --yes --key cosign.key --allow-http-registry --use-signing-config=false --new-bundle-format=false --tlog-upload=false "${REG_HOST}/test/signed@${SIGNED_DIGEST}" >/dev/null
echo "signed=${SIGNED_DIGEST} unsigned=${UNSIGNED_DIGEST}"

echo "### setup: namespaces, public key Secret, Kyverno (values from platform/kyverno.yaml) and the real policy"
$K apply -f "$ROOT_DIR/spoke/policies/namespaces.yaml" >/dev/null
$K create namespace product-demo-prod >/dev/null
$K label namespace product-demo-prod aitown.io/image-admission=enforced pod-security.kubernetes.io/enforce=restricted --overwrite >/dev/null
$K create secret generic cosign-public-key -n kyverno --from-file=cosign.pub="$WORK/cosign.pub" >/dev/null
awk '/valuesObject:/{f=1;next} /^  destination:/{f=0} f' "$ROOT_DIR/spoke/clusters/main/platform/kyverno.yaml" | sed 's/^        //' | sed '/^---/,$d' > "$WORK/kyverno-values.yaml"
helm repo add kyverno https://kyverno.github.io/kyverno/ >/dev/null 2>&1 || true
helm repo update kyverno >/dev/null
KYVERNO_VERSION="$(awk '/targetRevision:/ {print $2; exit}' "$ROOT_DIR/spoke/clusters/main/platform/kyverno.yaml")"
helm upgrade --install kyverno kyverno/kyverno --version "$KYVERNO_VERSION" -n kyverno --kube-context "kind-${CLUSTER}" \
  -f "$WORK/kyverno-values.yaml" --set admissionController.container.extraArgs.allowInsecureRegistry=true --wait --timeout 300s >/dev/null
sed "s#registry.internal.example.com#${REG_HOST}#g" \
  "$ROOT_DIR/spoke/admission/image-policy.yaml" > "$WORK/policy.yaml"
# The policy webhooks may need a moment right after the rollout (Service endpoints, kube-proxy rules).
for attempt in $(seq 1 18); do
  $K apply -f "$WORK/policy.yaml" >/dev/null 2>"$WORK/apply.err" && break
  [[ "$attempt" == "18" ]] && { cat "$WORK/apply.err"; exit 1; }
  sleep 10
done
if ! $K wait imagevalidatingpolicy.policies.kyverno.io/verify-product-images --for=jsonpath='{.status.conditionStatus.ready}'=true --timeout=120s >/dev/null; then
  dump_kyverno_diag
  exit 1
fi
sleep 5 # let the generated webhook configuration settle

echo "### cases"
pod signed product-demo-prod "${REG_HOST}/test/signed@${SIGNED_DIGEST}" | expect "signed digest from the platform registry" admit
pod unsigned product-demo-prod "${REG_HOST}/test/unsigned@${UNSIGNED_DIGEST}" | expect "unsigned digest" reject
pod tagonly product-demo-prod "${REG_HOST}/test/signed:v1" | expect "tag-only reference (of a signed image)" reject
pod foreign product-demo-prod "docker.io/library/busybox@sha256:${SIGNED_DIGEST#sha256:}" | expect "digest on another registry" reject
pod foreign-tag product-demo-prod "docker.io/library/busybox:1.37" | expect "tag on another registry" reject
cat <<YAML | expect "Deployment with an unsigned image (autogen)" reject
apiVersion: apps/v1
kind: Deployment
metadata: {name: unsigned, namespace: product-demo-prod}
spec:
  selector: {matchLabels: {app: unsigned}}
  template:
    metadata: {labels: {app: unsigned}}
    spec:
      securityContext: {runAsNonRoot: true, runAsUser: 1000, seccompProfile: {type: RuntimeDefault}}
      containers:
        - name: app
          image: ${REG_HOST}/test/unsigned@${UNSIGNED_DIGEST}
          securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}}
YAML
pod initcontainer product-demo-prod "${REG_HOST}/test/signed@${SIGNED_DIGEST}" \
  | sed 's|^  containers:|  initContainers:\n    - {name: init, image: docker.io/library/busybox:1.37, command: ["true"], securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}}}\n  containers:|' \
  | expect "unsigned init container next to a signed app container" reject
pod outside default "docker.io/library/busybox:1.37" | sed 's/^  securityContext.*$/  securityContext: {}/' | expect "namespace without the image-admission label is not evaluated" admit

echo "### fail closed: Kyverno unreachable (webhooks registered, no endpoints)"
# Scaling the Deployment to 0 is NOT a valid simulation: Kyverno deletes its own webhook configurations on graceful
# shutdown, which fails open. A crash or network partition leaves them in place, so empty the Service endpoints instead.
$K -n kyverno wait --for=condition=Ready pod -l app.kubernetes.io/component=admission-controller --timeout=180s >/dev/null
for _ in $(seq 1 30); do
  grep -q 'ivpol.validate.kyverno.svc' < <($K get validatingwebhookconfiguration kyverno-resource-validating-webhook-cfg -o json) && break
  sleep 2
done
grep -q 'ivpol.validate.kyverno.svc' < <($K get validatingwebhookconfiguration kyverno-resource-validating-webhook-cfg -o json) || { echo 'IVP webhook missing'; dump_kyverno_diag; exit 1; }
$K -n kyverno patch svc kyverno-svc --type=json -p '[{"op":"add","path":"/spec/selector/aitown-test","value":"unreachable"}]' >/dev/null
# The apiserver keeps its HTTP/2 connection to the old Pod alive, so also delete the Pod (a crash): the replacement
# is not selected by the Service, hence no endpoints and no webhook reachability.
$K -n kyverno delete pod -l app.kubernetes.io/component=admission-controller --wait=true >/dev/null
sleep 2
pod signed-while-down product-demo-prod "${REG_HOST}/test/signed@${SIGNED_DIGEST}" | expect "signed digest while the admission controller is unreachable (fail closed)" reject
$K -n kyverno patch svc kyverno-svc --type=json -p '[{"op":"remove","path":"/spec/selector/aitown-test"}]' >/dev/null
$K -n kyverno wait --for=condition=Ready pod -l app.kubernetes.io/component=admission-controller --timeout=180s >/dev/null
sleep 5
pod signed-again product-demo-prod "${REG_HOST}/test/signed@${SIGNED_DIGEST}" | expect "signed digest after Kyverno is reachable again" admit

echo "### footprint"
$K top pod -n kyverno 2>/dev/null || echo "(metrics-server not installed in kind; see ADR-0008 for requests/limits)"

if [[ ! -e "$WORK/failed" ]]; then echo "ALL ADMISSION CASES PASSED"; else dump_kyverno_diag; echo "SOME ADMISSION CASES FAILED"; exit 1; fi
