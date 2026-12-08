# `aitown-sandbox` Terminal Environment Backend

Provides dual-tier isolated container sandboxes for AI Town factory workers (`engineer`, `reviewer`):

1. **`docker-gvisor` (Default — Hub):** Spawns ephemeral containers on the Hub via the restricted `sandbox-broker` Unix socket (`/run/sandbox-broker/broker.sock`), enforcing gVisor (`runsc`), pinned allowlisted images, dropped capabilities (`ALL`), `no-new-privileges`, read-only rootfs, and isolated networking (`aitown-sandbox-net`). Agents never access `/var/run/docker.sock`.
2. **`k8s` (Optional / High-Risk — Spoke):** Spawns ephemeral Pods in the Spoke cluster's `sandbox` namespace (PSA `restricted`, `NetworkPolicy` default-deny) via `kubectl` and the namespace-scoped `hermes-k8s-sandbox` kubeconfig.
3. **`risk` (Default policy):** Automatically routes `routine` and `feature` tasks to `docker-gvisor`, and `sensitive` / `infra` tasks to remote `k8s`.
