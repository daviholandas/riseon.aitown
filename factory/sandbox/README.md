# `aitown-sandbox` Terminal Environment Backend

Provides isolated ephemeral container sandboxes for AI Town factory workers (`engineer`, `reviewer`):

- **`aitown-sandbox` / `aitown-docker-gvisor` (`docker-gvisor` mode — Hub):** Spawns ephemeral containers on the Hub via the restricted `sandbox-broker` Unix socket (`/run/sandbox-broker/broker.sock`), enforcing gVisor (`runsc`), pinned allowlisted images, dropped capabilities (`ALL`), `no-new-privileges`, read-only rootfs, and isolated internal networking (`aitown-sandbox-net`) routed strictly through `sandbox-egress-proxy`. Agents never access `/var/run/docker.sock`.
