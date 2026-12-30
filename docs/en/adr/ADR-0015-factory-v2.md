# ADR-0015 — Factory V2

**Status** Accepted.

GitHub is the source of truth for issues, code, pull requests and CI. The factory runs on the first VPS. Its workers use the gVisor broker, and Hermes reaches external services through the credential gateway and allowlisted proxy.

The second VPS runs products on Docker with Caddy. The intended path is GitHub issue, sandboxed work, pull request, CI, staging and owner-approved production. A private deployment repository controls product deployments, applied by our own deployer (`nodes/handover/deployer`), a timer-driven program that replaced the initially planned doco-cd: doco-cd had no Compose rollback and needed a socket proxy and a separate rollback guard, and whoever could write to the repository became root on the node. The deployer enforces an allowlist policy, verifies our images against cosign keys held on the node, accepts a release only after it stays healthy, and rolls back otherwise. It runs as root with the Docker socket and is security-critical code that we maintain. See [handover-node](../../v2/handover-node.md).

The project kit publishes image digests and private CycloneDX artifacts. Factory CI signs approved delivery digests with its private key and stores signatures in the private registry. See the [Factory V2 project contract](../../v2/project-contract.md).

This supersedes the deployment and governance choices in ADRs 0002–0005, 0007–0008 and 0012–0014 where they rely on removed components. The previous ADRs document V1.
