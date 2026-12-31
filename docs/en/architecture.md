# Architecture

The workstation manages Terraform, trusted SSH and SOPS+age. The Bright runs the factory services in Docker. Headscale provides private connectivity. The sandbox broker alone controls the Docker socket and only starts gVisor workers. The credential gateway and egress proxy mediate external traffic.

The second VPS is reserved for products. GitHub owns source, issues and CI. See [ADR-0015](adr/ADR-0015-factory-v2.md) for the deployment plan and [ADR-0016](adr/ADR-0016-agent-clis-and-coordinator.md) for the planned agent runtime.
