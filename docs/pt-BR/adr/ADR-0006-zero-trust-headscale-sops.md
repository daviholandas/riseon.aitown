[English](../../en/adr/ADR-0006-zero-trust-headscale-sops.md) | [Português](ADR-0006-zero-trust-headscale-sops.md)

# ADR-0006: Malha Privada Zero-Trust via Headscale & SOPS/age Somente na Workstation

> **Nota (V2):** os nós agora se chamam `bright` (VPS 1, antes "Hub") e `handover` (VPS 2, antes "Spoke" ou "nó de produtos"). Este registro mantém os nomes da época.

- **Status:** Aceito
- **Escopo:** Rede entre nós, identidade SSH e gerenciamento de segredos

## Contexto

Interligar dois nós VPS e a workstation de um operador pela internet pública introduz riscos: APIs do plano de controle expostas, força bruta em portas SSH, ataques MITM na verificação inicial de chaves SSH (TOFU) e dispersão centralizada de segredos caso chaves de descriptografia de longa duração ou clusters Vault residam dentro da infraestrutura das VPS.

## Decisão

1. **Tailnet Privada via Headscale & DNS Público Mínimo:** O Headscale executa no Hub (`443/tcp` TLS-ALPN-01 + `3478/udp` DERP) com ACLs explícitas (`sec-headscale-acl`) e Split-DNS privado para `hub.internal.*`, `spoke.internal.*` e todos os painéis internos (`9119`, `9120`, `8888`, `8080`, `3000`, `8000`, `3001`). Por padrão (`expose_node_dns_records = false`), `headscale.<dominio>` é o ÚNICO registro público de infraestrutura sem proxy.
2. **`nftables` Fail-Closed, `DOCKER-USER` & Lockdown SSH Pós-Bootstrap:** As cadeias públicas usam política padrão `drop`; `DOCKER-USER` bloqueia bypass de portas de containers (`sec-nftables-drop`); e `aitown security lockdown-ssh` fecha `22/tcp` pública pós-bootstrap após confirmar IP `100.x` ativo em `tailscale0` (`sec-ssh-tailnet-lockdown`).
3. **Fixação Estrita de SSH (`StrictHostKeyChecking=yes`):** `aitown` exige verificação explícita fora de banda da host key via `aitown configure host-key trust --host ... --fingerprint SHA256:...` (`internal/sshx`) — nenhuma aceitação automática por TOFU.
4. **SOPS + `age` Somente na Workstation:** Segredos criptografados `*.sops.yaml` nunca são descriptografados no Git ou dentro do cluster. A workstation do operador descriptografa localmente e transmite os segredos por streaming via SSH fixado (`aitown configure secrets apply`). Ativos de cadeia de suprimentos são pinados por digest em `security/artifacts.lock.yaml` e `security/images.lock.yaml`.

## Consequências

- **Superfície pública mínima:** Atacantes varrendo IPs públicos não encontram nenhuma porta administrativa aberta, nenhuma porta `80`, nenhuma API Kubernetes (`6443`) e nenhum registry não autenticado.
- **Nenhuma chave mestra estática nas VPS:** Comprometer um snapshot de disco do Spoke ou do Hub não expõe a chave privada `age` da workstation (`keys.txt`), limitando a exposição estritamente aos segredos em runtime já residentes naquele host específico.
