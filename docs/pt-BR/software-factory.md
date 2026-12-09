[English](../../en/software-factory.md) | [Português](software-factory.md)

# Software Factory Absorvida (`factory/`)

A governança e o motor multiagente anteriormente mantidos em um repositório separado foram integralmente absorvidos em `factory/` dentro de `riseon.aitown` sob o paradigma **GitSecOps** e integrados à CLI via `aitown factory` (`internal/factorycli`).

## Estrutura de `factory/`

- `factory/plugin/` — Núcleo do plugin Hermes de governança:
  - `boards.py`, `factory_platform.py`, `panel.yaml` e `dashboard/manifest.json` (`tab`, `api`, `slots`, `entry`, `css`, `icon`);
  - `forge/` (`base.py`, `forgejo.py`, `github.py`) — Camada plugável de adaptadores para forjas Git.
- `factory/profiles/` — Perfis declarativos e skills dos papéis autônomos:
  - `architect-lead` — Triagem, refinamento de backlog, roteamento de risco e gates de aprovação (`operator` / `needs_operator`);
  - `engineer` — Implementação isolada em branch, execução de testes e abertura de PR;
  - `reviewer` — Revisão independente de código, verificação de critérios e sinalização de bloqueios.
- **Plugins Hermes Pinados (`factory/config/plugins.yaml`) & Memória Compartilhada Offline:** Núcleo de 10 plugins ativos (9 pinados: `aitown-governance`, `aitown-sandbox`, `advanced-delegation`, `hermes-security`, `quota`, `tokeneconomizer`, `google`, `holographic` e `hermes-mobile-app-connector` apenas no `architect-lead` + `default`, somados ao built-in `security-guidance` no `engineer`). A memória de longo prazo usa o **Holographic** (`holographic` v0.41.0, `plugins.hermes-memory-store`) sobre um único banco SQLite+FTS5+HRR offline (`/var/lib/aitown/hermes-home/memory/factory_memory.db` com `embeddings: "off"` e `rerank: "off"`, escrita somente no `architect-lead` e leitura nos workers; ~20 MB de RAM, liberando ~2 GB no Hub para escalar para até 3 sandboxes paralelos). **Zero CLIs externos de agentes de código** (`claude-code`, `codex`, etc.) são instalados no Hub.
- `factory/tests/` — Suíte abrangente (`pytest`) executada localmente via `make factory-test`.

## Adaptadores de Forja Plugáveis (`ForgejoClient` & `GitHubClient`)

A fábrica suporta tanto o **Forgejo on-premise** no Spoke quanto **GitHub** (por exemplo, para repositórios open-source ou híbridos) por meio de uma interface unificada em `factory/plugin/forge/`:

- Validação estrita de nomes de repositório e referências (`valid_repo`, `valid_ref`) bloqueando traversal (`..`).
- Resolução portável de credenciais via `AITOWN_HERMES_ROOT`, `RISEON_HERMES_ROOT` ou `HERMES_HOME`.

## Sandboxing em Containers Hub gVisor (`ContainerSandboxProvider`) & Esteiras GitSecOps

100% da execução dos workers (`engineer`, `reviewer`) roda em containers efêmeros Docker + **gVisor (`runsc`)** no Hub (`sandbox_mode: docker-gvisor` em `factory/config/execution.yaml`), enquanto os níveis de risco no Kanban (`routine`, `feature`, `sensitive`, `infra`) permanecem ativos no motor de políticas para governar gates de aprovação humana, especificações e merge:

- Classes de risco (a mais restritiva entre todos os caminhos alterados vence, incluindo o `previous_path` de renomeações):
  - `routine` (merge por checks, elegível a auto-merge): `docs/**`, Markdown e arquivos de teste puramente aditivos (sem linhas removidas, sem renomear testes existentes), até 200 linhas alteradas.
  - `feature`: `.spec/**`, `specs/**`, qualquer teste existente modificado ou removido e infraestrutura de testes (`conftest.py`, `testdata/`, `fixtures/`, `test_helpers*`, `setup_test*`); tudo fora dos caminhos routine.
  - `sensitive` (spec + merge + deploy humanos): arquivos de instrução/controle de agentes em qualquer profundidade (`AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `SOUL.md`, `SKILL.md`, `.cursorrules`, `*.prompt.md`, `prompts/**`, `.factory/**`, `factory/profiles/**`), executores de build/tarefas (`Makefile`, `Taskfile*`, `justfile`), caminhos de auth/crypto/secrets/migrations e manifestos/lockfiles de dependências.
  - `infra` (spec + merge + deploy humanos): definições de CI/CD e runtime (`.woodpecker*`, `.forgejo/**`, `.github/workflows/**`, `**/clusters/**`, `compose*.yaml`, Dockerfiles, Terraform/Ansible/Helm/K8s, `renovate.json`, `mise.toml`, `.sops.yaml`, templates de pipeline).
  - Arquivos de instrução nunca são `docs_only`: somente `.spec/**/*.md`, `docs/**/*.md` e o `README.md` da raiz recebem o escopo reduzido de verificação docs-only.

1. **Execução Isolada no Hub (`aitown-sandbox` / `aitown-docker-gvisor`)**:
   - Subprocessos sobem via `sandbox-broker` (`/run/sandbox-broker/broker.sock`, até `3` containers simultâneos) em containers efêmeros `runsc`, sem acesso ao `docker.sock`, na rede `aitown-sandbox-net` (`internal: true`) com egress restrito pelo `sandbox-egress-proxy`.
2. **Promoção GitSecOps de Imagens**:
   - O template `templates/pipelines/woodpecker/container-delivery.woodpecker.yaml` executa `gitleaks`, scan `trivy fs`, build OCI rootless com Buildah, geração de SBOM CycloneDX + portão `trivy image` (`HIGH,CRITICAL`) e push por digest imutável (`--digestfile`) para o Forgejo Registry antes da reconciliação pelo Argo CD.

## Operação via CLI & Testes

```bash
# Inspecionar e gerenciar o estado da fábrica via CLI Go
./bin/aitown factory --help
./bin/aitown factory mode docker-gvisor

# Executar toda a suíte de testes unitários e de comportamento da fábrica
make factory-test
```

### App Mobile Hermes & Autenticação Google Gemini (`google`)

- **Hermes Mobile (`hermes-mobile-app-connector`):** Ativado exclusivamente no `architect-lead` e na home `default` (nunca nos workers `engineer`/`reviewer`). Pareie o app iOS/Android exclusivamente pela URL privada na Tailscale (`https://hermes.internal.<dominio>`). A imagem `hub/images/hermes/Dockerfile` já pré-instala `cryptography>=50,<51` para previews cifrados em AES-256-GCM.
- **Google AI Ultra (OAuth PKCE + DPoP):** As credenciais são vinculadas ao dispositivo — nunca copie arquivos de autenticação da sua estação. Faça o login diretamente no container `hermes` do Hub via encaminhamento de porta SSH (`hermes model` -> Google AI Ultra).
- **Gemini API Key:** Envie `GOOGLE_API_KEY` via streaming SOPS+age para o runtime do `hermes` no Hub (`secrets/examples/hermes-runtime.example.yaml`).

## Próximos Passos

- [Pilha do Hub](hub-stack.md)
- [Cluster do Spoke](spoke-cluster.md)
- [ADR-0005: Absorção da Governance Factory & Remoção da TUI](adr/ADR-0005-absorbed-factory-governance.md)
