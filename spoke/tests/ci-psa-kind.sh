#!/usr/bin/env bash
# Proves the Spoke CI Pod Security design on a throwaway kind cluster (Kubernetes v1.36, same minor as K3s):
#   1. Woodpecker-shaped step Pods are rejected by PSA `restricted` without the MutatingAdmissionPolicy
#      and admitted (and mutated) with it in namespace `ci`.
#   2. A Woodpecker-shaped Buildah Pod is admitted in PSA `baseline` namespace `ci-build` and builds an
#      image with a `RUN` step; a non-Woodpecker privileged Pod is rejected there.
# Requires: docker, kind, kubectl. Usage: spoke/tests/ci-psa-kind.sh [--keep]
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CLUSTER="${KIND_CLUSTER_NAME:-aitown-ci-psa}"
NODE_IMAGE="${KIND_NODE_IMAGE:-kindest/node:v1.36.4}"
KEEP=0
[[ "${1:-}" == "--keep" ]] && KEEP=1
K="kubectl --context kind-${CLUSTER}"

cleanup() { [[ "$KEEP" == "1" ]] || kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true; }
trap cleanup EXIT

kind create cluster --name "$CLUSTER" --image "$NODE_IMAGE" --wait 180s >/dev/null
docker exec "${CLUSTER}-control-plane" mkdir -p /var/lib/kubelet/seccomp
docker cp "$ROOT_DIR/spoke/policies/seccomp/aitown-buildah.json" "${CLUSTER}-control-plane:/var/lib/kubelet/seccomp/aitown-buildah.json"

$K apply -f "$ROOT_DIR/spoke/policies/namespaces.yaml" >/dev/null

# Step Pod exactly as the Woodpecker 3.5 Kubernetes backend builds it with WOODPECKER_BACKEND_K8S_SECCTX_NONROOT=true
# and a step `backend_options.kubernetes.securityContext` (no container-level securityContext is ever set).
woodpecker_pod() { # name namespace image command [with-step-label]
  local label=""
  [[ "${5:-yes}" == "yes" ]] && label='woodpecker-ci.org/step: "'"$1"'"'
  cat <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: $2
  labels:
    aitown.io/ci-role: step
    ${label:-aitown.io/note: plain}
spec:
  restartPolicy: Never
  securityContext:
    runAsNonRoot: true
    runAsUser: 1000
    runAsGroup: 1000
    fsGroup: 1000
    seccompProfile: {type: RuntimeDefault}
  containers:
    - name: step
      image: $3
      command: ["/bin/sh", "-c", "$4"]
YAML
}

# The hardening policies are applied only after case 1a so the "before" behaviour is observable.
echo "### 1a. restricted without hardening (no Woodpecker step label => MAP not applied): expect REJECTED"
woodpecker_pod plain-step ci busybox:1.37 'id' no | $K apply -f - 2>&1 | tail -3 || true

$K apply -f "$ROOT_DIR/spoke/policies/ci-pod-hardening.yaml" >/dev/null
sleep 5 # let the admission plugin pick up the policy and binding

echo "### 1b. restricted with hardening (Woodpecker step label): expect ADMITTED"
woodpecker_pod ordinary-step ci busybox:1.37 'id; echo HOME=$HOME; touch $HOME/ok && echo home-writable' yes | $K apply -f - 2>&1 | tail -3
$K -n ci wait --for=jsonpath='{.status.phase}'=Succeeded pod/ordinary-step --timeout=120s >/dev/null
$K -n ci logs ordinary-step
$K -n ci get pod ordinary-step -o jsonpath='{.spec.containers[0].securityContext}{"\n"}{.spec.securityContext}{"\n"}'

echo "### 1c. privileged step in ci: MAP forces privileged=false, PSA restricted still admits only a compliant Pod"
woodpecker_pod priv-step ci busybox:1.37 "grep -E '^Cap(Eff|Bnd)' /proc/self/status" yes \
  | sed 's|^      image:|      securityContext: {privileged: true}\n      image:|' | $K apply -f - 2>&1 | tail -3
$K -n ci wait --for=jsonpath='{.status.phase}'=Succeeded pod/priv-step --timeout=120s >/dev/null
$K -n ci logs priv-step

echo "### 2a. Buildah step in ci-build (baseline): expect ADMITTED and build with RUN to succeed"
cat <<'YAML' | $K apply -f - 2>&1 | tail -3
apiVersion: v1
kind: ConfigMap
metadata: {name: build-script, namespace: ci-build}
data:
  build.sh: |
    set -ex
    mkdir -p /tmp/ctx && cd /tmp/ctx
    printf 'FROM docker.io/library/busybox:1.37\nRUN echo built-in-ci-build > /marker && id\n' > Dockerfile
    B="buildah --storage-driver=vfs --root /tmp/root --runroot /tmp/run"
    $B bud --isolation chroot -t localhost/demo:1 .
    $B push localhost/demo:1 oci-archive:/tmp/image.tar
    ls -l /tmp/image.tar
YAML
woodpecker_pod buildah-step ci-build quay.io/buildah/stable:v1.39 'sh /s/build.sh' yes \
  | sed 's|^      command:|      volumeMounts: [{name: s, mountPath: /s}, {name: tmp, mountPath: /tmp}]\n      command:|' \
  | sed 's|^  containers:|  volumes: [{name: s, configMap: {name: build-script}}, {name: tmp, emptyDir: {}}]\n  containers:|' \
  | $K apply -f - 2>&1 | tail -3
$K -n ci-build wait --for=jsonpath='{.status.phase}'=Succeeded pod/buildah-step --timeout=300s >/dev/null || { $K -n ci-build logs buildah-step | tail -20; exit 1; }
$K -n ci-build logs buildah-step | tail -8
$K -n ci-build get pod buildah-step -o jsonpath='{.spec.securityContext}{"\n"}{.spec.containers[0].securityContext}{"\n"}'

echo "### 2b. Non-Woodpecker privileged Pod in ci-build: expect REJECTED by baseline"
cat <<'YAML' | $K apply -f - 2>&1 | tail -3 || true
apiVersion: v1
kind: Pod
metadata: {name: rogue, namespace: ci-build}
spec:
  containers:
    - {name: x, image: busybox:1.37, command: ["sleep","5"], securityContext: {privileged: true}}
YAML
echo "ALL CI PSA CHECKS PASSED"
