# Arquitetura

A estação de trabalho administra Terraform, SSH com chaves verificadas e SOPS+age. O Bright roda os serviços da fábrica em Docker. O Headscale fornece conectividade privada. Só o broker de sandboxes controla o socket do Docker, e ele só inicia workers gVisor. O gateway de credenciais e o proxy de saída intermediam o tráfego externo.

A segunda VPS é reservada a produtos. O GitHub concentra código, issues e CI. Consulte o [ADR-0015](adr/ADR-0015-factory-v2.md) para o plano de deploy e o [ADR-0016](adr/ADR-0016-agent-clis-and-coordinator.md) para a execução de agents planejada.
