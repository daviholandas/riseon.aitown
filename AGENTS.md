# AI Town repository guidelines

AI Town V2 has a factory VPS with Docker and gVisor and a separate handover VPS. GitHub owns source, issues, pull requests and CI. The migration design is in [ADR-0015](docs/en/adr/ADR-0015-factory-v2.md).

- Use Go and the existing dependencies for the CLI, broker, egress proxy and credential gateway.
- Keep Hermes and workers off the Docker socket. Hermes joins internal networks only and receives placeholders for the LLM, Telegram and Firecrawl credentials in the gateway.
- Keep outbound access allowlisted. Fetch-capable gateway routes require URL provenance. Verify project images by signature and provenance and pin external images by digest in Compose and the image lockfile.
- Keep the age private key on the workstation. Never commit infrastructure identifiers, private domains or credentials.
- Write code and primary documentation in English. Keep the Portuguese README and documentation tree in sync.
- Before finishing, run `make cli-test cli-build broker-build`, validate Bright Compose and run the relevant linters and security scanners. Run `make e2e-bright` on a Docker host with gVisor available.
