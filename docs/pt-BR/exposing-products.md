[English](../../en/exposing-products.md) | [Português](exposing-products.md)

# Exposição Segura de Produtos

No **AI Town**, nenhum serviço implantado no cluster Spoke se torna acessível pela internet por acidente. A separação entre serviços internos de operação e aplicações públicas acontece no nível de DNS, Gateway, Namespace, NetworkPolicy e Certificados TLS.

## 1. Topologia DNS na Cloudflare (Exposição Pública Mínima + Cloudflare Tunnel)

Por padrão (`public_ingress_mode = "tunnel"`, `expose_node_dns_records = false`), **somente `headscale.<dominio>`** é publicado sem proxy no DNS público; nomes dos nós (`hub.internal.<dominio>`, `spoke.internal.<dominio>`) e todos os painéis internos resolvem exclusivamente via Split-DNS do Headscale:

| Padrão DNS | Destino / Registro DNS | Visibilidade | Finalidade |
|---|---|---|---|
| `headscale.<dominio>` | IP Público do Hub (`A`/`AAAA`, `proxied = false`) | Público `:443/tcp` & `:3478/udp` | Coordenação WireGuard Headscale ACME TLS-ALPN-01 + DERP |
| `*.internal.<dominio>` (`hub`, `spoke`, `hermes`, `komodo`, `forge`, `registry`, `ci`, `argocd`, `grafana`) | IPs Tailnet (`100.64.x.x`) via Split-DNS Headscale | **Somente Tailnet** | Nós e serviços administrativos internos |
| `app-<nome>.<dominio>` (modo `tunnel` padrão) | `CNAME` `<tunnel-id>.cfargotunnel.com` (`proxied = true`) | Edge WAF/DDoS Cloudflare -> `cloudflared` outbound (**0 portas abertas no Spoke**) | Universal SSL gratuito (1º nível) + Envoy `public-gateway` (`cert-manager` DNS-01) |
| `app-<nome>.<dominio>` (modo `direct` opt-in) | IP Público do Spoke (`A`/`AAAA`, `proxied = false`) | **Não suportado** pelos manifestos distribuídos (veja abaixo) | Exposição direta opt-in no Envoy `public-gateway` |

Para ativar o túnel outbound `cloudflared` no modo padrão `tunnel`:
1. Crie um Cloudflare Tunnel em Zero Trust apontando cada `app-<nome>.<dominio>` -> `https://envoy-public-gateway.gateway-system.svc.cluster.local:443` (nunca para `internal-gateway`), com o hostname da aplicação como **Origin Server Name** (o listener é `*.<dominio>`).
2. Importe o token via perfil SOPS `spoke-cloudflared` (`secrets/examples/cloudflared-tunnel.example.yaml`), defina `cloudflare_tunnel_id` e adicione os rótulos em `public_app_subdomains` no `terraform.tfvars` (se não gerenciar o CNAME direto pelo painel Zero Trust).
3. O manifesto `spoke/clusters/main/platform/cloudflare-tunnel/deployment.yaml` executa o `cloudflared` rootless em `gateway-system`, confinado pela `NetworkPolicy` `constrain-cloudflared`.
4. Republique o overlay GitOps com `./bin/aitown gitops publish --repo-url "$GITOPS_URL" --cloudflared --json`. Sem a flag em um overlay novo, o `cloudflared` fica com zero réplicas.

**O modo `direct` não é suportado pelos manifestos distribuídos.** O `public-gateway` é um Service `ClusterIP`, porque o K3s de um nó só entrega a porta 443 do nó a um único Service `LoadBalancer`, e quem a ocupa é o `internal-gateway`. Abrir `443/tcp` no Spoke não publicaria produtos e alcançaria o gateway privado.

## 2. Dois Gateways Distintos (Envoy Gateway)

Em `spoke/clusters/main/platform/envoy-routes/internal-routes.yaml`:

1. **`internal-gateway` (`*.internal.example.com`)**:
   - Vinculado somente à interface privada Tailnet.
   - Aceita `HTTPRoute` apenas de namespaces com o rótulo `aitown.io/internal-ingress: "allowed"`.
   - Publica privadamente `forgejo-internal`, `woodpecker-internal`, `argocd-internal` e `grafana-internal`.

2. **`public-gateway` (`*.example.com` para subdomínios de 1º nível `app-<nome>.example.com`)**:
   - Escuta apenas na porta **`443/tcp`** (a porta `80/tcp` fica bloqueada no firewall `nftables`).
   - Rejeita rotas de qualquer namespace que **não** possua explicitamente o rótulo `aitown.io/public-ingress: "allowed"`.

## 3. Políticas Obrigatórias de Segurança do Gateway

Definidas em `spoke/policies/gateway-policy.yaml`:

- **`ClientTrafficPolicy`**: Exige versão mínima **TLS 1.3** e injeta nativamente os cabeçalhos de segurança (`HSTS`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy`) via `headers.lateResponseHeaders` (sem Lua).
- **`BackendTrafficPolicy`**: Limitação de taxa (`120 req/min`) contra abuso básico.

## 4. Emissão de Certificados TLS via `cert-manager` (DNS-01)

Todos os certificados (internos e de produtos públicos) são emitidos via desafio **Cloudflare DNS-01** no `cert-manager`, dispensando desafios HTTP-01 e mantendo a porta `80/tcp` fechada em ambos os servidores.

## 5. Passo a Passo para Publicar um Produto em `app-<nome>.example.com`

1. Copie `spoke/clusters/main/products/_template/` para `spoke/clusters/main/products/<app>/`. O nome do diretório vira o namespace `product-<app>`; os `ApplicationSet`s de `products/applicationsets.yaml` sincronizam `onboarding/` (namespace, quotas, NetworkPolicies; responsabilidade da plataforma) e `workload/` (seu Deployment/Service/HTTPRoute) com AppProjects distintos. Referencie imagens por digest, por exemplo `registry.internal.<dominio>/<org>/<app>@sha256:<digest>` (o pipeline `container-delivery` imprime esse valor). Mantenha o staging somente interno; a produção faz opt-in conforme abaixo.
2. O namespace usa Pod Security Admission **`restricted`** (definido em `onboarding/`).
3. A `NetworkPolicy` `default-deny` e a regra que permite tráfego **apenas** do Envoy Gateway para a porta do serviço ficam em `onboarding/` (plataforma); ajuste a porta lá — workloads de produto não podem enviar objetos `NetworkPolicy`.
4. Rotule exclusivamente o namespace do produto alvo com `aitown.io/public-ingress: "allowed"` (nunca adicione esse rótulo a `forge`, `ci`, `ci-build`, `argocd` ou `monitoring`).
5. Crie um `HTTPRoute` apontando para `public-gateway` e valide após a sincronização do Argo CD.

## 6. Entregando a Imagem de um Produto: Portões Obrigatórios, Assinatura e Promoção

Os repositórios de produto recebem o CI de `templates/pipelines/woodpecker/` (padrão: Forgejo + Woodpecker; GitHub opcional em `templates/pipelines/github/`). Instale os arquivos do seu ecossistema (`go-cli`, `node-app`, `python-app`, `dotnet-app`) com estes nomes, para que os contextos de status sejam estáveis:

| Template | Instalar como | Pool | Contexto de status (PR / push) |
|---|---|---|---|
| `<kind>.security.woodpecker.yaml` | `.woodpecker/security.yaml` | `steps` (`ci`, restricted) | `ci/woodpecker/pr/security`, `ci/woodpecker/push/security` |
| `<kind>.woodpecker.yaml` | `.woodpecker/ci.yaml` | `steps` | `ci/woodpecker/pr/ci`, `ci/woodpecker/push/ci` |
| `container-delivery.woodpecker.yaml` | `.woodpecker/container-delivery.yaml` | `build` (`ci-build`, [ADR-0007](adr/ADR-0007-ci-pod-security-and-registry-path.md)) | `ci/woodpecker/pr/container-delivery`, `ci/woodpecker/push/container-delivery` |

Workers e reviewers da factory leem esses templates Woodpecker aprovados em modo somente leitura via `factory_pipeline_template`, e os cartões `repo-onboarding` já trazem o catálogo de templates diretamente.

### Composição multi-stack, serviços de CI e testes de integração

`templates/pipelines/woodpecker/catalog.yaml`, lido com `factory_pipeline_template(ecosystem="catalog")`, é o conjunto de blocos aprovados e fixados por digest para repositórios que precisam de mais de um template de ecossistema. Componha o `.woodpecker/ci.yaml` com os templates de ecossistema mais o catálogo (por exemplo uma segunda stack, Node 22 ao lado do Node 24, checks de docs e cobertura, ou `services:`) e adicione o ruleset SAST de cada linguagem ao `.woodpecker/security.yaml`. Mantenha `labels: {pool: steps}`, o `securityContext` não-root, o `clone.git` fixado e os quatro portões de segurança, e use somente imagens fixadas por digest nesses templates.

Os `services:` rodam no mesmo namespace PSA `restricted` dos passos, portanto são não-root:

| Serviço | Imagem | UID | Observação |
|---|---|---|---|
| `postgres-17` | `postgres:17-alpine` | 70 | `PGDATA=/tmp/pgdata` |
| `redis-7` | `redis:7-alpine` | 999 | |

Não há Docker-in-Docker, então o `Testcontainers` não consegue subir containers no CI. Use o **padrão dual-mode**: a fixture de teste lê uma string de conexão opcional do ambiente (ex.: `TEST_POSTGRES_CONNECTION_STRING`) e usa o serviço do Woodpecker; sem ela, a fixture recorre ao `Testcontainers` em uma estação com Docker.

O Woodpecker 3.x nomeia um status de commit como `{{ .context }}/{{ .event }}/{{ .workflow }}` (`WOODPECKER_STATUS_CONTEXT_FORMAT`, prefixo padrão `ci/woodpecker`, evento `pr` para pull requests, workflow = nome do arquivo sem extensão; verificado no Woodpecker v3.21.0). Mantenha o nome `security.yaml`, ou o check obrigatório deixa de casar.

**Portões de segurança** (workflow `security`; todo pull request, todo push em `main`, toda tag; nenhum pode ser filtrado ou engolido, garantido pela auditoria estática):

1. `gitleaks git` sobre todo o histórico do checkout.
2. `trivy fs --scanners vuln,secret,misconfig --severity HIGH,CRITICAL --exit-code 1` (dependências, segredos e IaC: Dockerfile, Kubernetes, Terraform).
3. SAST com o motor semgrep OSS (fixado por digest) e o conjunto de regras [opengrep-rules](https://github.com/opengrep/opengrep-rules) fixado por commit (`SAST_RULES_SHA`); achados `ERROR` falham. Escolhido em vez de `semgrep --config p/...` porque não exige conta nem login, não envia telemetria e as regras são um commit imutável; a imagem do motor opengrep não pode ser baixada anonimamente do `ghcr.io`.
4. SCA com `/osv-scanner scan source --recursive` (a imagem oficial instala o binário em `/` fora do `$PATH`; qualquer vulnerabilidade conhecida em um lockfile falha; suprima com uma entrada justificada em `osv-scanner.toml`).

Os passos `fs-scan`, `sast` e `sca` têm `when: {status: [success, failure]}`: um portão que falha não pula os seguintes, então os quatro reportam achados, e o workflow continua falhando. É apenas uma condição de status; filtros `event`, `branch` ou `path` nos passos e `failure: ignore` continuam proibidos.

**Repositórios legados (`baseline-red`)** seguem uma quarentena em dois estágios: o `repo-onboarding` (`goal_mode: false`) registra o baseline, as fatias de catraca `baseline-remediation` depois o reduzem uma classe de falha por vez (merge humano, nada suprimido) e o `aitown repo harden` gradua o repositório quando `main` estiver verde. O toque único em **Enviar p/ Review** envia o cartão para revisão; quando o onboarding registra `baseline-red`, **Iniciar próximo card** seleciona automaticamente `baseline-remediation`. Veja [Software Factory](software-factory.md).

Egress durante o scan (o pool `steps` só permite HTTPS público): `github.com` (regras), `ghcr.io`/`mirror.gcr.io` (base do Trivy), `api.osv.dev`. Em ambiente isolado: versione as regras no repositório (`SAST_RULES_DIR`) e espelhe a base do Trivy (`TRIVY_DB_REPOSITORY`).

Toda imagem de todo template é fixada como `<nome>:<tag>@sha256:<digest>` (o Renovate atualiza ambos); os digests foram resolvidos com `docker buildx imagetools inspect`.

**Entrega** (`container-delivery`, só roda depois que `security` passou: `depends_on: [security]`):

| Evento | O que roda |
|---|---|
| `pull_request` | Build Buildah para um arquivo OCI, portão `trivy image` (`HIGH,CRITICAL`) e SBOM CycloneDX. **Nada é enviado, assinado ou promovido, e nenhum segredo é exposto.** |
| push em `main` | O acima, depois push por digest (`--digestfile`), assinatura cosign, `cosign attest --type cyclonedx` com o SBOM, `cosign verify` e `verify-attestation` no próprio pipeline e um PR de promoção para **staging**. |
| tag | O mesmo, depois um PR de promoção para **produção**. |

O digest é impresso como `Published immutable digest <registry>/<org>/<app>@sha256:<digest> (signed, CycloneDX attested, verified)` e também consta no PR de promoção; o Woodpecker não tem armazenamento de artefatos entre workflows.

**Convenção de assinatura (compartilhada com a admissão do cluster).** Assinatura keyless exige um emissor OIDC, que não existe on-prem; por isso o Woodpecker usa um par de chaves cosign guardado nos segredos de organização `cosign_private_key` e `cosign_password` (restrinja-os aos eventos `push`, `tag` e às imagens dos passos de assinatura). Assinaturas e atestados são enviados ao lado da imagem no registry do Forgejo (esquema de tags do cosign `sha256-<digest>.sig` / `.att`). A assinatura usa o cosign v3 (`v3.1.7`) sem log de transparência (sign e attest com `--use-signing-config=false --new-bundle-format=false --tlog-upload=false`; verify e verify-attestation com `--insecure-ignore-tlog=true --new-bundle-format=false`): nada sai do cluster e a âncora de confiança é a chave pública. O cluster guarda essa chave pública no Secret `cosign-public-key` (chave de dados `cosign.pub`, `secrets/examples/cosign-public-key.example.yaml`); nos namespaces `product-*` a admissão exige imagens de `registry.internal.<domain>`, por digest, com assinatura válida para ela. O `verify` do pipeline usa a chave derivada da chave de assinatura, então prova que os artefatos estão bem formados e assinados; a chave do cluster continua sendo a autoridade. O binário `cosign` é baixado em versão fixada e conferido contra um SHA-256 fixado (a imagem oficial não tem shell).

**Promoção.** O passo `promote` abre um pull request no repositório GitOps que reescreve o `image:` de um manifesto (`spoke/clusters/main/products/<app>-<stage>/workload/app.yaml`, veja `products/_template/`) para o digest enviado. Nunca faz push na branch base do GitOps. Push em `main` mira `GITOPS_STAGING_PATH` (a política de risco pode mesclá-lo quando os checks passarem); uma tag mira `GITOPS_PROD_PATH` (merge humano, pois produção opta por ingress público). O primeiro deploy de um app, cujo manifesto ainda tem o placeholder `<org>/<app>@sha256:<digest>`, é editado à mão. Configure pelo `environment` do passo: `GITOPS_FORGE` (`forgejo` padrão, ou `github`), `GITOPS_API_URL` (`https://forge.internal.<domain>/api/v1` ou `https://api.github.com`), `GITOPS_REPO`, `GITOPS_BASE_BRANCH`, `GITOPS_STAGING_PATH`, `GITOPS_PROD_PATH`. Os ApplicationSets deste repositório leem um repositório GitHub; para o próprio repositório da plataforma use `GITOPS_FORGE=github`.

Segredo `gitops_bot_token` (segredo do Woodpecker, eventos `push` e `tag`, restrito à imagem `python` de promoção): uma **conta bot dedicada**, restrita a um único repositório GitOps, sem admin e sem escopos de organização ou usuário. Forgejo: token apenas com `write:repository` (branch + conteúdo + pull request), bot adicionado como colaborador com *write* nesse repositório. GitHub: token fine-grained para esse único repositório com `Contents: write` e `Pull requests: write`. A proteção de branch da base do GitOps (`aitown repo harden`) impede o bot de mesclar o próprio PR. Rotacione-o como os demais tokens do forge ([runbook de segredos](runbooks/secrets.md)).

**Variante GitHub** (`templates/pipelines/github/{ci,security,container-delivery}.yml`): actions fixadas por SHA de commit, `permissions: contents: read` no workflow, `persist-credentials: false`, scanners como containers fixados por digest, check obrigatório `security`; a entrega publica no GHCR e assina **keyless** (`cosign sign`, `cosign attest --type cyclonedx`, verificados contra a identidade do workflow e `https://token.actions.githubusercontent.com`); a promoção usa `GITOPS_BOT_TOKEN` com os mesmos escopos e as variáveis de repositório `GITOPS_REPO`, `GITOPS_STAGING_PATH`, `GITOPS_PROD_PATH`.

Torne os portões obrigatórios com `aitown repo harden` (por padrão exige o contexto de status `security`) e veja o [Modelo de Segurança, Anel 5](security-model.md) para entender por que um branch de PR não consegue simplesmente removê-los.

## 7. Admissão de Imagens: o que a Sua Imagem Precisa Cumprir

O Kyverno rejeita Pods (e Deployments, StatefulSets, Jobs, … que os criam) em `product-*` e `products`, a menos que toda imagem de container, init container e container efêmero:

1. venha de **`registry.internal.<dominio>/`** (o registry OCI do Forgejo; imagens de `docker.io`, `ghcr.io` ou qualquer outro registry são rejeitadas),
2. seja referenciada **por digest** — `registry.internal.<dominio>/<org>/<app>@sha256:<64 hex>`; uma tag (mesmo de uma imagem assinada) é rejeitada, nunca resolvida silenciosamente, e
3. tenha uma **assinatura cosign** (`sha256-<digest>.sig` ao lado da imagem) que valide com a chave do cluster `kyverno/cosign-public-key`.

O pipeline `container-delivery` assina com os segredos de organização do Woodpecker `cosign_private_key` / `cosign_password` (`cosign sign --use-signing-config=false --new-bundle-format=false --tlog-upload=false`, mais um atestado CycloneDX) e imprime a referência por digest para colar em `workload/`. Imagens base de terceiros, portanto, nunca são implantadas diretamente: construa-as ou espelhe-as pelo pipeline. O webhook é limitado a namespaces com o rótulo `aitown.io/image-admission: enforced`, que o `onboarding/namespace.yaml` do template já define — **mantenha esse rótulo** em todo namespace de produto (a auditoria estática falha sem ele). A política é fail closed: enquanto o Kyverno estiver fora do ar, novos Pods de produto são rejeitados até ele voltar. Importação de chave, rotação e depuração: [Cluster do Spoke](spoke-cluster.md#admissão-de-imagens-nos-namespaces-de-produto-adr-0008); desenho: [ADR-0008](adr/ADR-0008-gitops-least-privilege-and-image-admission.md).

## Próximos Passos

- [Runbook de DNS e TLS](runbooks/dns-and-tls.md)
- [ADR-0004: Isolamento com Envoy Gateway e cert-manager DNS-01](adr/ADR-0004-envoy-gateway-cert-manager-dns01.md)
