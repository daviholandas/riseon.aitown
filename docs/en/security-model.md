# Security model

- Headscale tags restrict Tailnet access. Bootstrap SSH uses verified host keys. The host firewall defaults to dropping unsolicited traffic.
- Hermes joins internal Docker networks. It uses a dedicated allowlisted proxy for direct OAuth hosts. The credential gateway injects API credentials on fixed routes and strips caller credentials. Firecrawl reads are limited by URL provenance.
- The broker creates gVisor workers with task-specific workspaces, bounded resources, read-only toolchains and a dedicated outbound proxy. Hermes and workers have no Docker socket.
- SOPS decryption runs on the workstation. Only profile data is streamed to the Bright. CI scans dependencies and checks Compose isolation. The Bright verifies signed project images before pulling.
