# AI Town

[English](README.md)

AI Town é uma fábrica de software AI-native para aplicações em qualquer stack. A VPS da fábrica roda Headscale, Caddy, Hermes, o gateway de credenciais, sandboxes gVisor e VictoriaMetrics. A VPS handover é reservada a aplicações Docker.

O GitHub concentra issues, código, pull requests e CI. O fluxo previsto para a V2 passa por homologação e aprovação do dono para produção. Os produtos são publicados pelo [nosso próprio deployer](docs/v2/handover-node.md); o despachante é um trabalho separado.

- [Início rápido](docs/pt-BR/quickstart.md) e [referência do CLI](docs/pt-BR/cli-reference.md)
- [Stack do Bright](docs/pt-BR/bright-stack.md) e [modelo de segurança](docs/pt-BR/security-model.md)
- [Decisão de arquitetura da V2](docs/pt-BR/adr/ADR-0015-factory-v2.md) e [mapa de remoção](docs/v2/removal-map.md)

Use `make cli-test` para rodar Go vet e os testes com detector de corrida, `make validate` para validar a infraestrutura e `make e2e-bright` em um host com gVisor.
