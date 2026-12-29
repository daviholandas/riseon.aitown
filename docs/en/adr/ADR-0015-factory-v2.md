# ADR-0015 — Factory V2

**Status** Accepted.

GitHub is the source of truth for issues, code, pull requests and CI. The factory runs on the first VPS. Its workers use the gVisor broker, and Hermes reaches external services through the credential gateway and allowlisted proxy.

The second VPS runs products on Docker with Caddy. The intended path is GitHub issue, sandboxed work, pull request, CI, staging and owner-approved production. A private deployment repository read by doco-cd will control product deployments. Production approval, digest-based rollback and deployment secrets are part of that subsequent implementation.

The project kit publishes image digests and private CycloneDX artifacts. Factory CI signs approved delivery digests with its private key and stores signatures in the private registry. See the [Factory V2 project contract](../../v2/project-contract.md).

This supersedes the deployment and governance choices in ADRs 0002–0005, 0007–0008 and 0012–0014 where they rely on removed components. The previous ADRs document V1.
