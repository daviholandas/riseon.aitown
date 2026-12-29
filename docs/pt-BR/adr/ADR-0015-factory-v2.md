# ADR-0015 — Fábrica V2

**Status** Aceita.

O GitHub é a fonte de verdade para issues, código, pull requests e CI. A fábrica roda na primeira VPS. Seus workers usam o broker com gVisor, e o Hermes acessa serviços externos pelo gateway de credenciais e pelo proxy com lista de permissões.

A segunda VPS roda produtos em Docker com Caddy. O fluxo previsto passa por issue no GitHub, execução em sandbox, pull request, CI, homologação e aprovação do dono para produção. Um repositório privado de deploy lido pelo doco-cd vai controlar as implantações. Aprovação em produção, rollback por digest e segredos de deploy fazem parte dessa implementação posterior.

O kit de projetos publica os digests das imagens e guarda os SBOMs CycloneDX como artefatos privados. O Factory CI assina os digests de entregas aprovadas com sua chave privada e guarda as assinaturas no registry privado. Consulte o [contrato de projeto da Fábrica V2](../../v2/project-contract.md).

Esta decisão substitui as escolhas de implantação e governança dos ADRs 0002–0005, 0007–0008 e 0012–0014 que dependem de componentes removidos. Os ADRs anteriores documentam a V1.
