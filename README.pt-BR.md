# AI Town (`riseon.aitown`)

[![Licença](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
[![Go CLI](https://img.shields.io/badge/Go-1.27-00ADD8.svg)](go.mod)
[![Kubernetes](https://img.shields.io/badge/K3s-GitOps%20ArgoCD-326CE5.svg)](spoke/clusters/main/root-application.yaml)

**[English](README.md) | [Português (BR)](README.pt-BR.md)**

O **AI Town** é uma plataforma open-source de **Software Factory Autônoma Hub & Spoke em Duas VPS** orientada a **GitSecOps**, conectada exclusivamente por uma malha Zero-Trust Headscale/Tailscale — com **zero portas HTTP/HTTPS abertas no Spoke**, **SSH restrito à Tailnet após o bootstrap** e **apenas `headscale.<dominio>` sem proxy no DNS público**.

> Todos os serviços do **Hub** executam em containers endurecidos com sandboxing de workers via **gVisor (`runsc`)** (zero acesso ao `docker.sock` dentro dos containers de agentes). Todas as cargas do **Spoke** executam em **K3s + Argo CD + Forgejo + Woodpecker CI (backend Kubernetes)** com **portões GitSecOps** (`gitleaks`, varredura de SBOM/CVE `trivy`, promoção por `--digestfile`), **Envoy Gateway** e **Cloudflare Tunnel (`cloudflared`) + TLS DNS-01**.

---

## Visão Geral da Arquitetura

```mermaid
flowchart LR
  subgraph WS["Estação do Operador (Controle Outside-In)"]
    CLI["CLI aitown & streaming de segredos (chave age fica local)"]
    TF["terraform/ & playbooks ansible/"]
  end

  subgraph HUB["VPS Hub (2 vCPU / 8 GB / 100 GB) - Docker + gVisor"]
    HS["Headscale (:443 TLS-ALPN-01, :3478 UDP DERP)"]
    CADDY["Caddy (TLS na Tailnet via Cloudflare DNS-01)"]
    KOMODO["Komodo (Gerenciador GitOps de Containers)"]
    HERMES["Hermes Agent + Governança factory/ Absorvida"]
    BROKER["sandbox-broker (Executor gVisor runsc)"]
    SBX["Sandboxes Efêmeras (aitown-sandbox / docker-gvisor, máx 3)"]
    HOLO["Memória Holographic só do Lead (SQLite + FTS5 + HRR offline)"]
    HERMES -->|"/run/sandbox-broker/broker.sock"| BROKER
    BROKER --> SBX
    HERMES --> HOLO
  end

  subgraph SPOKE["VPS Spoke (4 vCPU / 16 GB / 200 GB) - Cluster K3s (Zero Portas HTTP Públicas)"]
    CFD["cloudflared (Túnel Outbound até Cloudflare Edge)"]
    ENVOY_INT["Envoy internal-gateway (HTTPS apenas Tailnet)"]
    ENVOY_PUB["Envoy public-gateway (public-ingress opt-in via Túnel)"]
    ARGO["Argo CD (App-of-Apps GitSecOps)"]
    FORGEJO["Forgejo (Forja Git + Registry OCI)"]
    WOODPECKER["Woodpecker CI (Pods Kubernetes, Buildah rootless + gitleaks/Trivy)"]
    CERT["cert-manager (Cloudflare DNS-01)"]
    APPS["Workloads de Produto (PSA restricted, NetPol default-deny)"]
    VM["VictoriaMetrics + Grafana + Renovate"]
    CFD -->|"Cluster-local :443"| ENVOY_PUB
  end

  CF_EDGE["Cloudflare Edge (CNAME &lt;app&gt;.&lt;dominio&gt; proxied + WAF/DDoS)"] <-->|"Outbound 7844/443"| CFD
  CLI -->|"SSH StrictHostKeyChecking=yes (Apenas Tailnet pós-lockdown)"| HUB
  CLI -->|"SSH StrictHostKeyChecking=yes (Apenas Tailnet pós-lockdown)"| SPOKE
  HERMES -->|"API Forgejo/Woodpecker & kubectl somente leitura na Tailnet"| SPOKE
  HS ---|"Malha WireGuard + ACL Zero-Trust"| ENVOY_INT
```

---

## Princípios Arquiteturais

1. **Separação Dual-VPS Hub & Spoke:** O plano de controle de IA (`Hub 2 vCPU / 8 GB`) nunca compartilha kernel do host, socket Docker ou credenciais administrativas Kubernetes com pipelines de build ou aplicações (`Spoke 4 vCPU / 16 GB`).
2. **Hub Containerizado com gVisor (`runsc`) & Egress com Allowlist:** O Hermes roda sem privilégios, sem `/var/run/docker.sock` e sem CLIs externos de agentes de código. Sandboxes efêmeras (`engineer` / `reviewer`) sobem via `cmd/sandbox-broker` em kernels user-space gVisor na rede Docker `internal: true`, acessando apenas registries de pacotes liberados via `cmd/sandbox-egress-proxy` com filtro anti-SSRF. O próprio Hermes não guarda credencial de LLM, Telegram ou Woodpecker e só tem redes `internal: true`: o `cmd/credential-gateway` injeta essas credenciais em rotas fixas e uma segunda instância do proxy de egress libera o resto por allowlist ([ADR-0010](docs/pt-BR/adr/ADR-0010-credential-gateway-hermes-egress.md)).
3. **Forja GitSecOps On-Premises & CI Nativa Kubernetes:** O Forgejo entrega Git e Registry OCI privados, enquanto o Woodpecker CI cria Pods nativos no namespace `ci` (`PSA restricted`) com portões de `gitleaks`, `trivy` FS/imagem/SBOM CycloneDX, Buildah rootless (`--digestfile`) e zero DinD privilegiado.
4. **Spoke com Porta Zero & Defesa em Profundidade:**
   - `nftables` nos dois nós opera fail-closed (`policy drop`) com guarda adicional `DOCKER-USER` no Hub.
   - **DNS público mínimo:** Por padrão apenas `headscale.<dominio>` (`A`/`AAAA`, `proxied = false`) é publicado diretamente para coordenação WireGuard (`:443/tcp` TLS-ALPN-01, `:3478/udp` DERP). Nomes internos (`hub.internal.*`, `spoke.internal.*`) e painéis operam só via Split-DNS do Headscale.
   - **Apps públicas com porta zero no Spoke (modo `tunnel` padrão):** Subdomínios explícitos de 1º nível `<app>.<dominio>` (convenção `app-<nome>.<dominio>`, compatível com o Universal SSL gratuito da Cloudflare via `public_app_subdomains`) entram por CNAMEs com proxy/WAF/DDoS da Cloudflare através de túnel outbound `cloudflared` até o Envoy `public-gateway`, mantendo `:443/tcp` e `:80/tcp` fechados no firewall do Spoke (modo direto `:443` é opt-in). Somente namespaces com `aitown.io/public-ingress: "allowed"` anexam rotas.
   - **SSH apenas na Tailnet pós-bootstrap:** Execute `./bin/aitown security lockdown-ssh` após ingressar na Headscale para validar IPs `100.x` ativos e fechar a porta `22/tcp` pública em ambos os nós.
   - Painéis internos (Komodo, Hermes, Argo CD, Forgejo, Woodpecker, Grafana) são acessíveis apenas na Tailnet ou via `aitown tunnel`.
5. **Software Factory Absorvida (`factory/`):** Governança multi-agente SDLC (perfis Lead, Engineer, Reviewer, máquina de estados Kanban, motor de políticas, meso-loop de CI/review, painéis Desktop/Telegram e `hermes-mobile-app-connector` pareado via Tailnet no `architect-lead`) incorporada em `factory/` com adaptador plugável (`ForgejoClient` padrão, `GitHubClient` opcional) e sandboxing 100% em containers Docker+gVisor no Hub (`docker-gvisor`).
6. **Segredos Somente na Estação:** Chaves privadas SOPS+age nunca entram no Git nem nas VPS. Os segredos são descriptografados localmente em memória e enviados via streaming por `aitown configure secrets apply`.

---

## Estrutura do Repositório

| Caminho | Propósito |
|---|---|
| `cmd/aitown/` & `internal/` | CLI Go enxuto em inglês (`config`, `sshx`, `provider`, `secrets`, `security`, `provision`, `readiness`, `tunnel`, `repoharden`, `factorycli`, `agents`, `credentials`) + skills embutidas (`skills/`) |
| `cmd/sandbox-broker/` & `cmd/sandbox-egress-proxy/` | Broker Go de sandboxes gVisor (`internal/sandboxbroker/`) e proxy L7 com allowlist anti-SSRF (`internal/egressproxy/`) |
| `cmd/credential-gateway/` | Proxy reverso que injeta credenciais para o Hermes (`internal/credgateway/`): único detentor das chaves de API de LLM, do token do Telegram e do token do Woodpecker |
| `terraform/` | Provisionamento modular (`providers/hostinger/` + `dns/cloudflare/` DNS-only) sem lock-in de backend remoto |
| `ansible/` | Convergência em roles (`base`, `nftables`, `tailscale`, `docker_gvisor`, `k3s`) com `hub.yml` e `spoke.yml` |
| `hub/` | Stack Docker Compose endurecido (`headscale`, `caddy`, `komodo` + `komodo-mongo`, `hermes` + `hermes-bootstrap`, `credential-gateway`, `hermes-egress-proxy`, `sandbox-broker`, `sandbox-egress-proxy`), ACLs Headscale, Caddyfile e Dockerfiles |
| `spoke/` | Políticas K3s (`namespaces.yaml` PSA, `network-policies.yaml` default-deny, `gateway-policy.yaml`, `rbac-hermes.yaml`) e App-of-Apps Argo CD (`platform/`, `forge/`, `products/_template/`) |
| `factory/` | Software Factory absorvida (`config/`, `profiles/`, `plugin/` com adaptadores `forge/`, `sandbox/` Hub Docker+gVisor, `scripts/install_profiles.py`, suíte pytest) |
| `templates/pipelines/` | Templates Woodpecker CI (`go-cli`, `node-app`, `python-app`, `container-delivery`) e template opcional GitHub Actions |
| `security/` | Lockfiles pinados (`artifacts.lock.yaml`, `images.lock.yaml`) validados por `aitown security audit --static` |
| `docs/en/` & `docs/pt-BR/` | Documentação bilíngue completa 1:1, runbooks operacionais e ADRs |

---

## Início Rápido

```bash
# 1. Compilar CLI, broker e proxy de egress e inspecionar capacidades
make cli-build broker-build egress-proxy-build
./bin/aitown skills capabilities --json

# 2. Inicializar ~/.config/aitown/config.yaml e rodar preflight + auditoria estática
export HOSTINGER_API_TOKEN=...   # opcional, só neste shell: o aitown nunca guarda um token de provedor
./bin/aitown configure                     # TUI guiada: domínio, descoberta das VPS, chaves, DNS, Hub, tailnet, Spoke
# sem terminal / CI: ./bin/aitown configure config set --derive domain=<dominio> hub.host=<ip-do-hub> spoke.host=<ip-do-spoke>
./bin/aitown preflight
./bin/aitown security audit --static --json

# 3. Provisionar infraestrutura e DNS Cloudflare (módulo Hostinger ou qualquer VPS Ubuntu 26.04 LTS)
cd terraform && terraform init -backend=false && terraform plan

# 4. Confiar fingerprints SSH out-of-band e inicializar usuário admin (IPs ou hosts iniciais)
./bin/aitown configure host-key trust --host <ip-ou-host-hub> --fingerprint SHA256:...
./bin/aitown configure host-key trust --host <ip-ou-host-spoke> --fingerprint SHA256:...
./bin/aitown provision init --target hub
./bin/aitown provision init --target spoke
./bin/aitown provision sync --target all   # git archive do HEAD em /opt/aitown; depois rode bootstrap/install-vps-tools.sh lá

# 5. Enviar os segredos do Hub (o hub-core traz os digests das imagens) e convergir o Hub (primeira vez: só Headscale)
./bin/aitown configure secrets apply --target hub
./bin/aitown provision --target hub --dry-run
./bin/aitown provision --target hub --approve-plan <hash>

# 6. Entrar na Tailnet, definir HUB_TAILNET_IP/SPOKE_TAILNET_IP no hub-core, concluir o Hub e convergir o Spoke
./bin/aitown configure tailnet join --target hub    # depois --target spoke e --target workstation
./bin/aitown configure secrets apply --target hub && ./bin/aitown provision --target hub --approve-plan <hash>
./bin/aitown provision --target spoke --approve-plan <hash> --gitops-repo <url-do-overlay-privado>

# 7. Enviar os segredos do Spoke, travar SSH só na Tailnet e validar ponta a ponta
./bin/aitown configure secrets apply --target spoke
./bin/aitown security lockdown-ssh --target all
./bin/aitown smoke
./bin/aitown tunnel
```

---

## Índice da Documentação

- **Português (BR):** [Arquitetura](docs/pt-BR/architecture.md) · [Modelo de Segurança](docs/pt-BR/security-model.md) · [Início Rápido](docs/pt-BR/quickstart.md) · [Stack do Hub](docs/pt-BR/hub-stack.md) · [Cluster Spoke](docs/pt-BR/spoke-cluster.md) · [Fábrica de Software](docs/pt-BR/software-factory.md) · [Exposição de Produtos](docs/pt-BR/exposing-products.md) · [Referência do CLI](docs/pt-BR/cli-reference.md) · [ADRs](docs/pt-BR/adr/README.md) · [Runbooks](docs/pt-BR/runbooks/bootstrap.md)
- **English:** [Architecture](docs/en/architecture.md) · [Security Model](docs/en/security-model.md) · [Quickstart](docs/en/quickstart.md) · [Hub Stack](docs/en/hub-stack.md) · [Spoke Cluster](docs/en/spoke-cluster.md) · [Software Factory](docs/en/software-factory.md) · [Exposing Products](docs/en/exposing-products.md) · [CLI Reference](docs/en/cli-reference.md) · [ADRs](docs/en/adr/README.md) · [Runbooks](docs/en/runbooks/bootstrap.md)

---

## Comunidade e Segurança

- Contribuições são bem-vindas — consulte [CONTRIBUTING.md](CONTRIBUTING.md) e [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).
- Relatos de vulnerabilidade seguem [SECURITY.md](SECURITY.md).
- Distribuído sob a licença [Apache License 2.0](LICENSE).
