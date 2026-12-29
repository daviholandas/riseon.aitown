# AI Town

[Português](README.pt-BR.md)

AI Town is an AI-native software factory for any application stack. The factory VPS runs Headscale, Caddy, Hermes, the credential gateway, gVisor sandboxes and VictoriaMetrics. The handover VPS is reserved for Docker applications.

GitHub owns issues, source, pull requests and CI. V2 targets a staging deployment followed by owner approval for production. Products are deployed by [our own deployer](docs/v2/handover-node.md); the dispatcher is separate work.

- [Quickstart](docs/en/quickstart.md) and [CLI reference](docs/en/cli-reference.md)
- [Bright stack](docs/en/bright-stack.md) and [security model](docs/en/security-model.md)
- [V2 architecture decision](docs/en/adr/ADR-0015-factory-v2.md) and [removal map](docs/v2/removal-map.md)

Run `make cli-test` for Go vet and race tests, `make validate` for local infrastructure checks and `make e2e-bright` on a host with gVisor.
