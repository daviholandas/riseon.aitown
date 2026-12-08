[English](../../en/adr/ADR-0006-zero-trust-headscale-sops.md) | [Português](ADR-0006-zero-trust-headscale-sops.md)

# ADR-0006: Malha Privada Zero-Trust via Headscale & SOPS/age Somente na Workstation

- **Status:** Aceito
- **Escopo:** Rede entre nós, identidade SSH e gerenciamento de segredos

## Contexto

Interligar dois nós VPS e a workstation de um operador pela internet pública introduz riscos: APIs do plano de controle expostas, força bruta em portas SSH, ataques MITM na verificação inicial de chaves SSH (TOFU) e dispersão centralizada de segredos caso chaves de descriptografia de longa duração ou clusters Vault residam dentro da infraestrutura das VPS.

## Decisão

1. **Tailnet Privada via Headscale Auto-Hospedado:** O Headscale executa no Hub (`443/tcp` TLS-ALPN-01 + `3478/udp` DERP) com políticas de ACL explícitas (`sec-headscale-acl`) restringindo a comunicação de `workstation`, `hub` e `spoke` às portas exatas necessárias. Todos os painéis administrativos (`9119`, `9120`, `8888`, `8080`, `3000`, `8000`, `3001`) permanecem privados na Tailnet/loopback (`*.internal.example.com`) ou via `aitown tunnel`.
2. **`nftables` Fail-Closed no Host + `DOCKER-USER`:** As cadeias públicas de firewall usam política padrão `drop`; a cadeia `DOCKER-USER` do Docker garante que mapeamentos de porta de containers não possam contornar silenciosamente o firewall do host (`sec-nftables-drop`).
3. **Fixação Estrita de SSH (`StrictHostKeyChecking=yes`):** `aitown` exige verificação explícita fora de banda da host key via `aitown host-key trust --host ... --fingerprint SHA256:...` (`internal/sshx`) — nenhuma aceitação automática por TOFU.
4. **SOPS + `age` Somente na Workstation:** Segredos criptografados `*.sops.yaml` nunca são descriptografados no Git ou dentro do cluster. A workstation do operador descriptografa localmente e transmite os segredos por streaming via SSH fixado (`aitown secrets apply`). Ativos de cadeia de suprimentos são pinados por digest em `security/artifacts.lock.yaml` e `security/images.lock.yaml`.

## Consequências

- **Superfície pública mínima:** Atacantes varrendo IPs públicos não encontram nenhuma porta administrativa aberta, nenhuma porta `80`, nenhuma API Kubernetes (`6443`) e nenhum registry não autenticado.
- **Nenhuma chave mestra estática nas VPS:** Comprometer um snapshot de disco do Spoke ou do Hub não expõe a chave privada `age` da workstation (`keys.txt`), limitando a exposição estritamente aos segredos em runtime já residentes naquele host específico.
