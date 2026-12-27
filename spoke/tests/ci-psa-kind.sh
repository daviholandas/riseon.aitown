#!/usr/bin/env bash
# Proves the Spoke CI Pod Security design on a throwaway kind cluster (Kubernetes v1.37, same minor as K3s):
#   1. Woodpecker-shaped step Pods are rejected by PSA `restricted` without the MutatingAdmissionPolicy
#      and admitted (and mutated) with it in namespace `ci`.
#   2. A Woodpecker-shaped Buildah Pod is admitted in PSA `baseline` namespace `ci-build` and builds an
#      image with a `RUN` step; a non-Woodpecker privileged Pod is rejected there.
#   3. A step Pod with the workspace-permission init container (Woodpecker >= 3.14.0) is admitted in `ci`
#      and its `workingDir` is writable by the non-root step; without that init container the same Pod
#      cannot write there (kubelet pre-creates `workingDir` as root:root 0755).
# Requires: docker, kind, kubectl. Usage: spoke/tests/ci-psa-kind.sh [--keep]
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CLUSTER="${KIND_CLUSTER_NAME:-aitown-ci-psa}"
NODE_IMAGE="${KIND_NODE_IMAGE:-kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5}"
KEEP=0
[[ "${1:-}" == "--keep" ]] && KEEP=1
K="kubectl --context kind-${CLUSTER}"

fail() { echo "FAIL: $*" >&2; exit 1; }
# expect_match <description> <regex> <text>: assert instead of only printing (a regression must turn this red).
expect_match() { grep -Eq -- "$2" <<<"$3" || fail "$1: expected /$2/ in: $3"; }

cleanup() { [[ "$KEEP" == "1" ]] || kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true; }
trap cleanup EXIT

kind create cluster --name "$CLUSTER" --image "$NODE_IMAGE" ${KIND_CONFIG:+--config "$KIND_CONFIG"} --wait 180s >/dev/null
docker exec "${CLUSTER}-control-plane" mkdir -p /var/lib/kubelet/seccomp
docker cp "$ROOT_DIR/spoke/policies/seccomp/aitown-buildah.json" "${CLUSTER}-control-plane:/var/lib/kubelet/seccomp/aitown-buildah.json"

$K apply -f "$ROOT_DIR/spoke/policies/namespaces.yaml" >/dev/null

# Step Pod exactly as the Woodpecker 3.21 Kubernetes backend builds it with WOODPECKER_BACKEND_K8S_SECCTX_NONROOT=true
# and a step `backend_options.kubernetes.securityContext` (no container-level securityContext is set for
# non-privileged steps). Pods whose pod-level `runAsUser` is non-zero additionally get the workspace-permission
# init container (case 1e).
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
out="$(woodpecker_pod plain-step ci busybox:1.37 'id' no | $K apply -f - 2>&1 || true)"
echo "$out" | tail -3
expect_match "1a restricted must reject a plain step Pod" 'violates PodSecurity "restricted' "$out"

$K apply -f "$ROOT_DIR/spoke/policies/ci-pod-hardening.yaml" >/dev/null
sleep 5 # let the admission plugin pick up the policy and binding

echo "### 1b. restricted with hardening (Woodpecker step label): expect ADMITTED"
woodpecker_pod ordinary-step ci busybox:1.37 'id; echo HOME=$HOME; touch $HOME/ok && echo home-writable' yes | $K apply -f - 2>&1 | tail -3
$K -n ci wait --for=jsonpath='{.status.phase}'=Succeeded pod/ordinary-step --timeout=120s >/dev/null
out="$($K -n ci logs ordinary-step)"
echo "$out"
expect_match "1b step runs as uid 1000 with a writable HOME" 'uid=1000' "$out"
expect_match "1b step runs as uid 1000 with a writable HOME" 'home-writable' "$out"
$K -n ci get pod ordinary-step -o jsonpath='{.spec.containers[0].securityContext}{"\n"}{.spec.securityContext}{"\n"}'
[[ "$($K -n ci get pod ordinary-step -o jsonpath='{.spec.containers[0].securityContext.allowPrivilegeEscalation}')" == "false" ]] \
  || fail "1b MAP must set allowPrivilegeEscalation=false"

echo "### 1c. privileged step in ci: MAP forces privileged=false, PSA restricted still admits only a compliant Pod"
woodpecker_pod priv-step ci busybox:1.37 "grep -E '^Cap(Eff|Bnd)' /proc/self/status" yes \
  | sed 's|^      image:|      securityContext: {privileged: true}\n      image:|' | $K apply -f - 2>&1 | tail -3
$K -n ci wait --for=jsonpath='{.status.phase}'=Succeeded pod/priv-step --timeout=120s >/dev/null
out="$($K -n ci logs priv-step)"
echo "$out"
expect_match "1c privileged request must end with an empty effective capability set" 'CapEff:[[:space:]]+0+$' "$out"
[[ "$($K -n ci get pod priv-step -o jsonpath='{.spec.containers[0].securityContext.privileged}')" == "false" ]] \
  || fail "1c MAP must force privileged=false"

echo "### 1d. PostgreSQL service Pod (UID 70) in ci: expect ADMITTED, hardened and serving queries"
cat <<'YAML' | $K apply -f - 2>&1 | tail -3
apiVersion: v1
kind: Pod
metadata:
  name: postgres-service
  namespace: ci
  labels:
    aitown.io/ci-role: step
    woodpecker-ci.org/step: postgres
spec:
  restartPolicy: Never
  securityContext:
    runAsNonRoot: true
    runAsUser: 70
    runAsGroup: 70
    fsGroup: 70
    seccompProfile: {type: RuntimeDefault}
  containers:
    - name: postgres
      image: postgres:17-alpine@sha256:84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325
      env:
        - {name: PGDATA, value: /tmp/pgdata}
        - {name: POSTGRES_USER, value: test}
        - {name: POSTGRES_PASSWORD, value: test}
        - {name: POSTGRES_DB, value: test}
      command: ["/bin/sh", "-c"]
      args:
        - |
          set -e
          docker-entrypoint.sh postgres >/tmp/pg.log 2>&1 & pid=$!
          timeout 90 sh -c 'until pg_isready -h 127.0.0.1 -U test; do sleep 1; done' || { cat /tmp/pg.log; exit 1; }
          PGPASSWORD=test psql -h 127.0.0.1 -U test -d test -c "SELECT 1;"
          kill "$pid"
          wait "$pid"
          echo POSTGRES_RESTRICTED_OK
YAML
$K -n ci wait --for=jsonpath='{.status.phase}'=Succeeded pod/postgres-service --timeout=180s >/dev/null || { $K -n ci logs postgres-service | tail -20; exit 1; }
out="$($K -n ci logs postgres-service)"
echo "$out" | tail -6
expect_match "1d postgres must serve a query as a restricted non-root Pod" 'POSTGRES_RESTRICTED_OK' "$out"
[[ "$($K -n ci get pod postgres-service -o jsonpath='{.spec.containers[0].securityContext.allowPrivilegeEscalation}')" == "false" ]] \
  || fail "1d MAP must set allowPrivilegeEscalation=false"
[[ "$($K -n ci get pod postgres-service -o jsonpath='{.spec.containers[0].securityContext.privileged}')" == "false" ]] \
  || fail "1d MAP must force privileged=false"

# The `ci`/`ci-build` LimitRanges must admit the init container's 5m CPU / 12Mi memory (resource-quotas.yaml).
$K apply -f "$ROOT_DIR/spoke/policies/resource-quotas.yaml" >/dev/null 2>&1 || true # namespaces other than ci/ci-build may not exist here
$K -n ci get limitrange ci-limits >/dev/null || fail "1e the ci LimitRange must be applied"
$K -n ci-build get limitrange ci-build-limits >/dev/null || fail "1e the ci-build LimitRange must be applied"

echo "### 1e. step Pod with the Woodpecker >= 3.14.0 workspace-permission init container: expect ADMITTED and writable workingDir"
cat <<'YAML' | $K apply -f - 2>&1 | tail -3
apiVersion: v1
kind: Pod
metadata:
  name: workdir-step
  namespace: ci
  labels:
    aitown.io/ci-role: step
    woodpecker-ci.org/step: workdir-step
spec:
  restartPolicy: Never
  securityContext:
    runAsNonRoot: true
    runAsUser: 1000
    runAsGroup: 1000
    fsGroup: 1000
    seccompProfile: {type: RuntimeDefault}
  volumes:
    - name: workspace
      emptyDir: {}
  initContainers:
    - name: init-workdir-step
      image: busybox:1.37
      args: ["mkdir", "-p", "/woodpecker/src/forge.internal.example.com/acme/sample-app"]
      securityContext:
        allowPrivilegeEscalation: false
        capabilities: {drop: ["ALL"]}
      resources:
        requests: {cpu: 5m, memory: 12Mi}
        limits: {cpu: 5m, memory: 12Mi}
      volumeMounts:
        - {name: workspace, mountPath: /woodpecker}
  containers:
    - name: step
      image: busybox:1.37
      workingDir: /woodpecker/src/forge.internal.example.com/acme/sample-app
      command: ["/bin/sh", "-c", "id; touch .git-probe && echo WORKDIR_WRITABLE"]
      volumeMounts:
        - {name: workspace, mountPath: /woodpecker}
YAML
$K -n ci wait --for=jsonpath='{.status.phase}'=Succeeded pod/workdir-step --timeout=120s >/dev/null || { $K -n ci logs workdir-step | tail -20; $K -n ci logs workdir-step -c init-workdir-step | tail -20; exit 1; }
out="$($K -n ci logs workdir-step)"
echo "$out"
expect_match "1e step must run as uid 1000" 'uid=1000' "$out"
expect_match "1e workingDir pre-created by the init container must be writable" 'WORKDIR_WRITABLE' "$out"
[[ "$($K -n ci get pod workdir-step -o jsonpath='{.spec.initContainers[0].securityContext.allowPrivilegeEscalation}')" == "false" ]] \
  || fail "1e MAP must pin allowPrivilegeEscalation=false on the init container"
[[ "$($K -n ci get pod workdir-step -o jsonpath='{.spec.initContainers[0].securityContext.capabilities.drop[0]}')" == "ALL" ]] \
  || fail "1e MAP must pin capabilities.drop=[ALL] on the init container"

echo "### 1f. same Pod WITHOUT the init container: expect the step to fail writing into the root-owned workingDir"
cat <<'YAML' | $K apply -f - 2>&1 | tail -3
apiVersion: v1
kind: Pod
metadata:
  name: no-init-step
  namespace: ci
  labels:
    aitown.io/ci-role: step
    woodpecker-ci.org/step: no-init-step
spec:
  restartPolicy: Never
  securityContext:
    runAsNonRoot: true
    runAsUser: 1000
    runAsGroup: 1000
    fsGroup: 1000
    seccompProfile: {type: RuntimeDefault}
  volumes:
    - name: workspace
      emptyDir: {}
  containers:
    - name: step
      image: busybox:1.37
      workingDir: /woodpecker/src/forge.internal.example.com/acme/sample-app
      command: ["/bin/sh", "-c", "touch .git-probe && echo WORKDIR_WRITABLE"]
      volumeMounts:
        - {name: workspace, mountPath: /woodpecker}
YAML
$K -n ci wait --for=jsonpath='{.status.phase}'=Failed pod/no-init-step --timeout=120s >/dev/null || true
out="$($K -n ci logs no-init-step 2>&1 || true)"
echo "$out" | tail -3
if grep -q 'WORKDIR_WRITABLE' <<<"$out"; then
  fail "1f without the init container the kubelet-precreated workingDir must NOT be writable by a non-root step"
fi
expect_match "1f the pre-3.14.0 failure mode must be a permission error" 'Permission denied|Read-only file system' "$out"

echo "### 2a. Buildah step in ci-build (baseline): expect ADMITTED and build with RUN to succeed"
cat <<'YAML' | $K apply -f - 2>&1 | tail -3
apiVersion: v1
kind: ConfigMap
metadata: {name: build-script, namespace: ci-build}
data:
  build.sh: |
    set -ex
    if [ -f /s/registries.conf ]; then export CONTAINERS_REGISTRIES_CONF=/s/registries.conf; fi
    mkdir -p /tmp/ctx && cd /tmp/ctx
    printf 'FROM docker.io/library/busybox:1.37\nRUN echo built-in-ci-build > /marker && id\n' > Dockerfile
    B="buildah --storage-driver=vfs --root /tmp/root --runroot /tmp/run"
    $B bud --isolation chroot -t localhost/demo:1 .
    $B push localhost/demo:1 oci-archive:/tmp/image.tar
    ls -l /tmp/image.tar
YAML
# CI only (KIND_CONFIG selects the mirror): Buildah runs inside the Pod, out of reach of the node's mirror, so it
# gets the same Docker Hub mirror here. Buildah falls back to docker.io on its own.
if [[ -n "${KIND_CONFIG:-}" ]]; then
  $K -n ci-build patch configmap build-script --type merge \
    -p '{"data":{"registries.conf":"[[registry]]\nlocation = \"docker.io\"\n[[registry.mirror]]\nlocation = \"mirror.gcr.io\"\n"}}' >/dev/null
fi
woodpecker_pod buildah-step ci-build quay.io/buildah/stable:v1.39 'sh /s/build.sh' yes \
  | sed 's|^      command:|      volumeMounts: [{name: s, mountPath: /s}, {name: tmp, mountPath: /tmp}]\n      command:|' \
  | sed 's|^  containers:|  volumes: [{name: s, configMap: {name: build-script}}, {name: tmp, emptyDir: {}}]\n  containers:|' \
  | $K apply -f - 2>&1 | tail -3
$K -n ci-build wait --for=jsonpath='{.status.phase}'=Succeeded pod/buildah-step --timeout=300s >/dev/null || { $K -n ci-build logs buildah-step | tail -20; exit 1; }
out="$($K -n ci-build logs buildah-step)"
echo "$out" | tail -8
expect_match "2a buildah built and exported the image" '-rw.* /tmp/image\.tar' "$out"
expect_match "2a buildah ran the RUN step" 'Writing manifest to image destination' "$out"
$K -n ci-build get pod buildah-step -o jsonpath='{.spec.securityContext}{"\n"}{.spec.containers[0].securityContext}{"\n"}'

echo "### 2b. Non-Woodpecker privileged Pod in ci-build: expect REJECTED by baseline"
out="$(cat <<'YAML' | $K apply -f - 2>&1 || true
apiVersion: v1
kind: Pod
metadata: {name: rogue, namespace: ci-build}
spec:
  containers:
    - {name: x, image: busybox:1.37, command: ["sleep","5"], securityContext: {privileged: true}}
YAML
)"
echo "$out" | tail -3
expect_match "2b baseline must reject a privileged Pod" 'violates PodSecurity "baseline' "$out"
echo "ALL CI PSA CHECKS PASSED"
