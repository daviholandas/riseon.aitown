[English](../../en/security-model.md) | [Português](security-model.md)

# Modelo de Segurança

A arquitetura de segurança do **AI Town** foi desenhada em **cinco anéis GitSecOps de defesa em profundidade** para impedir exposição acidental da superfície administrativa, escalonamento de privilégios por código gerado por IA e vazamento de segredos ou dados pessoais.

## Anel 1: Perímetro de Host, DNS Mínimo & SSH na Tailnet

- **Firewall `nftables` Fail-Closed + `DOCKER-USER`**: Política padrão `drop`. No Hub, `22/tcp` fica aberta apenas durante o bootstrap inicial (fechada pós-bootstrap por `aitown security lockdown-ssh` após validar o IP `100.x` em `tailscale0`), permanecendo abertas publicamente somente `443/tcp` (Headscale TLS-ALPN-01) e `3478/udp` (DERP STUN). A cadeia `DOCKER-USER` impede que mapeamentos de porta do Docker contornem as regras do host.
- **Spoke com Zero Portas HTTP Públicas por Padrão**: Com `spoke_public_ingress_mode: "tunnel"`, **nenhuma porta HTTP/HTTPS pública** (`80` ou `443`) permanece aberta no Spoke (`cloudflared` inicia túnel outbound até a Cloudflare Edge e entrega somente ao Envoy `public-gateway`); `22/tcp` fecha após `lockdown-ssh` e API K3s (`6443`), etcd, kubelet e NodePorts sofrem `drop` fora da `tailscale0`.
- **DNS Público Mínimo**: Por padrão o Terraform publica sem proxy apenas `headscale.<dominio>` (`A`/`AAAA`) e CNAMEs proxied opcionais de Tunnel para subdomínios de 1º nível (`app-<nome>.<dominio>` listados em `public_app_subdomains`, compatíveis com Universal SSL gratuito), mantendo `hub.*` e `spoke.*` privados no Split-DNS do Headscale (`expose_node_dns_records = false`).
- **Autenticação SSH Estrita (`StrictHostKeyChecking=yes`)**: A CLI (`internal/sshx`) recusa Trust On First Use (TOFU). Todo operador deve verificar a impressão digital da host key fora de banda junto ao provedor VPS e fixá-la explicitamente via `aitown host-key trust --host <host> --fingerprint SHA256:...`.

## Anel 2: Isolamento de Containers & Sandbox no Hub

- **Zero `docker.sock` no Hermes**: O container do `hermes` nunca recebe acesso ao socket do Docker.
- **`sandbox-broker` + gVisor (`runsc`) + `sandbox-egress-proxy`**: 100% da execução dos workers ocorre no Hub passando pelo `sandbox-broker` (`cmd/sandbox-broker`, `internal/sandboxbroker`), que valida imagens contra `security/images.lock.yaml`, força o runtime kernel user-space **`runsc` (gVisor)**, remove capabilities Linux, aplica limites rígidos (até `3` workers simultâneos, CPU/memória/PIDs) e injeta `HTTP_PROXY`/`HTTPS_PROXY` para o `sandbox-egress-proxy` em rede Docker `internal: true`, liberando apenas registries/Git de `hub/sandbox/egress-allowlist.yaml` com filtro anti-SSRF/anti-DNS-rebinding.
  - **Exec/delete somente em sandboxes gerenciadas:** `exec`/`DELETE` exigem o rótulo `aitown.io/managed-by=sandbox-broker` e `HostConfig.Runtime == "runsc"` (caso contrário `404`), com `workdir` confinado ao workspace da tarefa.
  - **Isolamento:** workspace por tarefa via `Subpath` de volume, `/toolchains` somente leitura, tmpfs de cache privado por sandbox, timeouts de exec aplicados dentro do container, checagem de concorrência serializada, broker não-root com `network_mode: none` e grupo de socket `0660` compartilhado apenas com o Hermes (veja `hub-stack.md`).
- **Memória Offline Compartilhada (`holographic`) & Hermes Mobile na Tailnet:** O banco de fatos `holographic` roda 100% offline em SQLite (`embeddings: "off"`, `rerank: "off"`, escrita restrita ao `architect-lead` via `factory/plugin/guards.py`); o `hermes-mobile-app-connector` fica habilitado apenas no `architect-lead` e na home do dashboard, pareado exclusivamente via HTTPS na Tailnet (`https://hermes.internal.<dominio>`).

## Anel 3: Malha Privada & Isolamento do Cluster Spoke

- **Headscale ACLs**: A política da malha restringe o tráfego entre `workstation`, `hub` e `spoke` apenas às portas estritamente necessárias.
- **Pod Security Admission (PSA)**:
  - `restricted`: `ci`, `renovate`, `products`.
  - `baseline`: `argocd`, `forge`, `monitoring`.
- **NetworkPolicies Default-Deny**: Todo namespace gerenciado no Spoke inicia bloqueando todo tráfego de entrada e saída (`default-deny`), liberando apenas fluxos explícitos baseados em rótulos concretos.
- **Separação de Ingress no Envoy Gateway**:
  - `internal-gateway` (`*.internal.example.com`): Acessível somente via Tailnet (`aitown.io/internal-ingress: "allowed"`).
  - `public-gateway` (`*.example.com` para subdomínios de 1º nível `app-<nome>.example.com`): Somente `443/tcp`, exigindo explicitamente o rótulo `aitown.io/public-ingress: "allowed"` no namespace além de políticas em `spoke/policies/gateway-policy.yaml` (TLS mínimo `1.3`, limite de `120 req/min`, cabeçalhos `HSTS`, `X-Content-Type-Options: nosniff` e `X-Frame-Options: DENY`).
- **Woodpecker CI sem DinD**: Builds no K3s usam Buildah rootless em pods `restricted`.
- **RBAC `hermes-observer` somente leitura**: Acesso do Hub ao cluster K3s restrito a leitura não destrutiva no namespace `monitoring`, com zero permissões de criar ou executar Pods no Spoke.

## Anel 4: Segredos & Cadeia de Suprimentos

- **SOPS + `age` Apenas na Workstation**: A chave privada (`~/.config/sops/age/keys.txt`) nunca entra no Git nem em nenhuma VPS. O comando `aitown secrets apply` descriptografa na estação do operador e injeta segredos via streaming SSH.
- **Binários e Imagens Pinados por Digest**:
  - `security/artifacts.lock.yaml`: Checksums SHA-256 de binários de host.
  - `security/images.lock.yaml`: **21 imagens** de container (incluindo as bases de build das imagens do Hub) pinadas por digest imutável `sha256:...` (incluindo `cloudflared`). A auditoria cruza ambos os lockfiles com os arquivos que os usam (veja o Anel 5).
- **A própria CI/CD segue o mesmo padrão (GitSecOps aplicado a si mesmo):** toda GitHub Action é fixada por commit SHA completo (o Renovate mantém os SHAs atualizados), os workflows usam `permissions: contents: read` por padrão e escalam por job somente quando necessário, os checkouts usam `persist-credentials: false`, workflows de PR usam grupos de `concurrency` e o `workflow-lint` (`actionlint` + `zizmor` fixados) falha diante de achados. O `scripts/validate.sh scan` (chamado por `.github/workflows/validate.yml` com `REQUIRE_ALL_TOOLS=1`) executa `gitleaks` sobre todo o histórico git, `govulncheck`, `trivy fs` (`vuln,secret,misconfig`, `.trivyignore.yaml`), `kubeconform` sobre `spoke/` e `osv-scanner` sobre `factory/uv.lock`. Os binários dos scanners da CI são fixados por versão e SHA-256 em `.github/actions/setup-scanners`.
- **Releases assinadas e atestadas:** o `release.yml` constrói `aitown`, `sandbox-broker` e `sandbox-egress-proxy` de forma reproduzível (`-trimpath`, `CGO_ENABLED=0`, `-buildvcs`), publica `SHA256SUMS.txt`, um SBOM CycloneDX, bundles cosign keyless e atestados SLSA/SBOM do GitHub (passos de verificação: [runbook de bootstrap](runbooks/bootstrap.md#verificar-uma-release)). As imagens do Hub são construídas, escaneadas, assinadas e atestadas pelo `hub-images.yml` e implantadas por digest após `make hub-images-verify` (veja [Pilha do Hub](hub-stack.md#cadeia-de-suprimentos-das-imagens-do-hub-build-no-ci-deploy-por-digest)).

## Anel 5: Esteira GitSecOps & Auditoria Estática Automatizada (29 Verificações)

- `templates/pipelines/woodpecker/container-delivery.woodpecker.yaml` aplica portões GitSecOps antes de enviar ao Forgejo Registry: detecção de segredos `gitleaks`, scan `trivy fs`, build OCI rootless com Buildah, geração de SBOM CycloneDX + portão `HIGH,CRITICAL` no `trivy image` e push imutável `--digestfile`.
- Execute a auditoria offline antes de qualquer alteração de infraestrutura ou commit:

```bash
./bin/aitown security audit --static --repo . --json
```

As **29 verificações** implementadas em `internal/security/static.go` cobrem:

| Categoria | IDs de Verificação |
|---|---|
| Cadeia de Suprimentos | `sec-artifacts-lock`, `sec-images-lock`, `sec-images-lock-unblocked`, `sec-images-lock-crossref`, `sec-images-lock-used`, `sec-artifacts-lock-crossref` |
| Hub Docker, Broker & Egress | `sec-hub-compose-exists`, `sec-hub-compose-digests`, `sec-hub-hermes-no-docker-sock`, `sec-hub-broker-runsc`, `sec-hub-headscale-ports`, `sec-docker-gvisor`, `sec-broker-policy`, `sec-hub-sandbox-egress` |
| Rede & Host | `sec-headscale-acl`, `sec-nftables-drop`, `sec-k3s-hardening`, `sec-ssh-tailnet-lockdown` |
| Spoke GitSecOps & Ingress | `sec-spoke-psa`, `sec-spoke-netpol-deny`, `sec-spoke-gateway-isolation`, `sec-spoke-certmanager-dns01`, `sec-spoke-woodpecker-k8s`, `sec-spoke-zero-port-tunnel`, `sec-gitsecops-pipeline` |
| Segredos, Vazamentos & Factory | `sec-sops-rules`, `sec-no-plaintext-keys`, `sec-no-personal-data`, `sec-factory-sandbox` |

A auditoria faz o parse das entradas (YAML multi-documento, HuJSON, Compose, código Go) e valida propriedades semânticas, de modo que comentários ou strings parecidas não satisfazem uma verificação. As verificações do Spoke são orientadas a dados: todo manifesto `Namespace` sob `spoke/` deve ter o label `pod-security.kubernetes.io/enforce` (`restricted` para `ci`, `ci-build`, `renovate`, `products` e `product-*`; `baseline` é a exceção documentada para namespaces de plataforma) e uma NetworkPolicy default-deny (`podSelector` vazio, `Ingress` + `Egress`, sem regras), exceto as isenções documentadas do control plane: `argocd`, `gateway-system` e `cert-manager`.

Verificações cruzadas dos lockfiles:

- `sec-hub-compose-digests`: imagens de terceiros do Hub devem ter digest `@sha256` literal. Imagens próprias do Hub são construídas, assinadas e atestadas na CI e nunca construídas no host: nenhum serviço pode ter chave `build:`, e uma imagem própria é uma referência com digest literal ou `<prefixo>/aitown-<nome>@${AITOWN_<NOME>_DIGEST:?...}` (variável obrigatória `:?`, sem tag, com o nome de variável correspondente), cujo valor em `hub/.env.example` deve corresponder a `^sha256:[0-9a-f]{64}$`.
- `sec-images-lock-crossref`: toda imagem de terceiros pinada por digest em `hub/compose.yaml`, nas linhas `FROM` de `hub/images/**/Dockerfile` e nos manifestos `spoke/**` deve constar em `security/images.lock.yaml` com o mesmo digest. Imagens Hub construídas internamente (seção `build:`, ou imagem chamada `aitown/*`, `*/aitown-*` ou `*/aitown/*` pinada por digest, p. ex. no GHCR) não são de terceiros e ficam isentas de constar no lock; sem `build:` ainda precisam de digest. Toda linha `FROM` em `hub/images/**/Dockerfile` (exceto `scratch` e nomes de estágios anteriores) deve ter um digest `@sha256`.
- `sec-images-lock-used`: toda entrada do lock deve ser referenciada ou ter `indirect: true` (opcional `via: "<motivo>"`), marcador para imagens puxadas por um chart Helm ou pelo próprio K3s.
- `sec-artifacts-lock-crossref`: todo par `ARG <NOME>_VERSION` / `ARG <NOME>_SHA256` em `hub/images/**/Dockerfile` deve coincidir com a entrada `<nome>` de `security/artifacts.lock.yaml`. Quando o Dockerfile baixa um asset de release diferente do instalador do host, a entrada traz `dockerfile_sha256` e o `ARG` é comparado com ele em vez de `sha256`.
- `internal/security/audit_mutation_test.go` executa todas as verificações contra um fixture válido mínimo (`internal/security/testdata/valid/`) e prova que cada uma falha quando exatamente uma mutação direcionada é aplicada.

## Próximos Passos

- [Runbook de Segredos (SOPS/age)](runbooks/secrets.md)
- [Exposição Segura de Produtos](exposing-products.md)
- [ADR-0006: Malha Zero-Trust e SOPS](adr/ADR-0006-zero-trust-headscale-sops.md)
