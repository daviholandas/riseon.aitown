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
- **Plugins Hermes Pinados (`factory/config/plugins.yaml`) & Memória Nativa:** Núcleo de 8 plugins (`aitown-governance`, `aitown-sandbox`, `advanced-delegation`, `hermes-security`, `security-guidance`, `quota`, `tokeneconomizer`, `google`) combinado à memória episódica nativa `hindsight` (leitura+escrita no `architect-lead` e somente leitura nos workers). **Zero CLIs externos de agentes de código** (`claude-code`, `codex`, etc.) são instalados no Hub.
- `factory/tests/` — Suíte abrangente (`pytest`) executada localmente via `make factory-test`.

## Adaptadores de Forja Plugáveis (`ForgejoClient` & `GitHubClient`)

A fábrica suporta tanto o **Forgejo on-premise** no Spoke quanto **GitHub** (por exemplo, para repositórios open-source ou híbridos) por meio de uma interface unificada em `factory/plugin/forge/`:

- Validação estrita de nomes de repositório e referências (`valid_repo`, `valid_ref`) bloqueando traversal (`..`).
- Resolução portável de credenciais via `AITOWN_HERMES_ROOT`, `RISEON_HERMES_ROOT` ou `HERMES_HOME`.

## Roteamento de Sandbox por Nível de Risco (`RiskRoutedSandboxProvider`) & Esteiras GitSecOps

Cada tarefa no quadro Kanban é encaminhada automaticamente ao ambiente de execução proporcional ao risco:

1. **Tarefas `routine` e `feature` → `docker-gvisor` (`aitown-docker-gvisor`)**:
   - Executadas no Hub via `sandbox-broker` em containers efêmeros com runtime kernel user-space **`runsc` (gVisor)**, inicialização em subsegundos e sem acesso ao `docker.sock`.
2. **Tarefas `sensitive` e `infra` → `k8s` (`aitown-k8s-sandbox`)**:
   - Executadas no Spoke em Pods efêmeros no namespace `sandbox` sob perfil PSA `restricted` e NetworkPolicy `default-deny`.
3. **Promoção GitSecOps de Imagens**:
   - O template `templates/pipelines/woodpecker/container-delivery.woodpecker.yaml` executa `gitleaks`, scan `trivy fs`, build OCI rootless com Buildah, geração de SBOM CycloneDX + portão `trivy image` (`HIGH,CRITICAL`) e push por digest imutável (`--digestfile`) para o Forgejo Registry antes da reconciliação pelo Argo CD.

## Operação via CLI & Testes

```bash
# Inspecionar e gerenciar o estado da fábrica via CLI Go
./bin/aitown factory --help

# Executar toda a suíte de testes unitários e de comportamento da fábrica
make factory-test
```

### Autenticação do Plugin Google Gemini (`google`)

- **Google AI Ultra (OAuth PKCE + DPoP):** As credenciais são vinculadas ao dispositivo — nunca copie arquivos de autenticação da sua estação. Faça o login diretamente no container `hermes` do Hub via encaminhamento de porta SSH (`hermes model` -> Google AI Ultra).
- **Gemini API Key:** Envie `GOOGLE_API_KEY` via streaming SOPS+age para o runtime do `hermes` no Hub (`secrets/examples/hermes-runtime.example.yaml`).

## Próximos Passos

- [Pilha do Hub](hub-stack.md)
- [Cluster do Spoke](spoke-cluster.md)
- [ADR-0005: Absorção da Governance Factory & Remoção da TUI](adr/ADR-0005-absorbed-factory-governance.md)
