[English](../../en/runbooks/recovery.md) | [Português](recovery.md)

# Runbook: Backup, Resposta a Incidentes e Recuperação de Nós

Como o Hub armazena dados de runtime com estado (banco SQLite/estado do Headscale, memória SQLite compartilhada Holographic em `hermes-home`, estado do Komodo e quadros da Factory) enquanto o Spoke armazena repositórios Git do Forgejo, pacotes, estado do Woodpecker CI e estado do K3s, a recuperação segue uma separação limpa entre **reconstrução declarativa** e **restauração de estado**.

## 1. Princípio de Reconstrução Declarativa

Cada digest de binário (`security/artifacts.lock.yaml`), digest de container (`security/images.lock.yaml`), regra de firewall, política K3s e manifesto GitOps é rastreado declarativamente em `riseon.aitown`. Você nunca corrige manualmente uma VPS quebrada no local — converja uma imagem limpa de SO ou reexecute o playbook idempotente e o sync do Argo CD.

## 2. Reconstruindo o Nó Hub (2 vCPU / 8 GB)

1. Provisione uma nova instância VPS (ou reinstale a imagem via Terraform/provedor).
2. Obtenha o novo fingerprint da host key SSH fora de banda e atualize a confiança local:

```bash
./bin/aitown host-key trust --host <hub-host> --fingerprint SHA256:<novo-hub-fp>
```

3. Execute `aitown host init`, `make bootstrap-vps-tools` e a convergência do Hub:

```bash
make setup-hub-plan
make setup-hub
```

4. Reenvie os segredos pela workstation (`make secrets-apply`).
5. Restaure os volumes persistentes Docker (estado/SQLite do Headscale, volume compartilhado `hermes-home` incluindo `memory/factory_memory.db` e quadros de runtime da factory, estado do Komodo) nos respectivos pontos de montagem e reinicie a stack Compose do Hub (`docker compose up -d`).
6. Confirme o reingresso do nó Spoke na Tailnet (`aitown smoke`).

## 3. Reconstruindo o Nó Spoke (4 vCPU / 16 GB)

1. Provisione uma nova VPS e fixe o novo fingerprint SSH via `aitown host-key trust`.
2. Reexecute a inicialização de host e a convergência do Spoke:

```bash
make setup-spoke-plan
make setup-spoke
```

3. Reenvie os segredos do cluster Spoke (`make secrets-apply`) e reconecte o nó Spoke à Tailnet do Hub usando uma pre-auth key do Headscale.
4. O Argo CD reconcilia automaticamente `spoke/clusters/main/` (Envoy Gateway, cert-manager, Forgejo, Woodpecker CI, VictoriaMetrics, Grafana, Renovate).
5. Restaure os repositórios e o dump de banco do Forgejo no volume persistente do Forgejo e valide a conectividade dos webhooks do Woodpecker CI.

## 4. Tratando um Sandbox ou Evento de Agente Comprometido

- **Sandbox de Container no Hub (`docker-gvisor`)**: Cada worker executa exclusivamente sob `runsc` via `sandbox-broker` com capabilities removidas, rootfs somente leitura onde aplicável, quotas rígidas de CPU/memória/PIDs, rede interna isolada (`sandbox-egress-proxy`) e nenhum acesso ao `docker.sock`. Encerre o container ofensivo via `sandbox-broker`/Docker e inspecione os logs de auditoria do `sandbox-broker` e `sandbox-egress-proxy`.
- **Isolamento de CI / Workloads no Spoke**: Pods do Woodpecker CI (`ci`) e apps publicados (`products`) impõem Pod Security Admission `restricted` e NetworkPolicies `default-deny`, enquanto o `hermes-observer` possui apenas RBAC de leitura. Delete imediatamente qualquer Job/Pod suspeito e revise os logs de auditoria do K3s.
- **Comprometimento de Credenciais**: Siga [Rotação de Segredos](secrets.md#4-rotacionando-a-chave-destinataria-age) imediatamente antes de reabilitar a automação dos agentes.

## 5. Portão de Verificação Pós-Recuperação

Uma recuperação só é considerada concluída quando todas as três verificações passarem:

```bash
make validate
./bin/aitown security audit --static --repo .
make smoke
```

## Documentação Relacionada

- [Runbook de Bootstrap](bootstrap.md)
- [Runbook de Segredos](secrets.md)
- [Modelo de Segurança](../security-model.md)
