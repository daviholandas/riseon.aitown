[English](../../en/runbooks/housekeeper.md) | [Português](housekeeper.md)

# Runbook do Housekeeper (`aitown-hk` + `omp` no Hub)

O Housekeeper ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) roda **24/7 diretamente no host da VPS do Hub** sob o usuário de sistema sem privilégios `aitown-hk` (`nologin`, zero `sudo`, zero grupo `docker`, zero chave `age`). Ele adiciona **zero containers Docker ao Hub**, funciona mesmo com sua workstation desligada ou com o `aitown-hermes` fora do ar, e nunca toca no seu `~/.omp/agent` pessoal nem no seu checkout local.

## Fronteiras de Segurança

- **Isolamento de conta:** `aitown-hk` usa `/usr/sbin/nologin`, não pertence a nenhum grupo privilegiado (`docker`/`sudo`/`ops`/`root`) e não consegue ler `/opt/aitown/hub/.env` nem `/etc/sudoers.d/`.
- **Inspetor somente leitura por socket:** Saúde de containers, leitura do Kanban e tail de logs redigidos passam por `/run/aitown-hk-inspect/inspect.sock` (`0660 root:aitown-hk`), que aceita apenas consultas fixas somente leitura (`ps`, `health`, `spoke-health`, `defects`, `defect <id>`, `logs <container> [1..200]`) — zero comandos Docker mutantes.
- **Isolamento de credenciais:** `secrets/hub-housekeeper.sops.yaml` é transmitido para `/opt/aitown/hub/housekeeper/.env` (`0600 root:root`). `aitown-housekeeper-bot.service` lê esse arquivo via systemd `LoadCredential=housekeeper.env:/opt/aitown/hub/housekeeper/.env`. `buildOMPChildEnv` remove `TELEGRAM_BOT_TOKEN`, `CREDENTIALS_DIRECTORY`, `SOPS_AGE_KEY_FILE` e `AITOWN_HOUSEKEEPER_APPLY_SOCK` antes de iniciar `omp` ou `git`.
- **Aplicador pós-merge de ação fixa:** `/run/aitown-hk-apply/apply.sock` (`0660 root:aitown-hk`) é separado do inspetor somente leitura e aceita apenas `plan` ou `apply` sem argumentos. Ele busca `origin/main` em `/var/lib/aitown/deploy-repo` (`0700 root:root`, nunca lendo o repo do agente), exige ancestralidade fast-forward, trava `flock` + cooldown de 60s e bloqueia (fail closed) qualquer mudança de Faixa D.
- **Limite de branch e PR-only:** Um hook `pre-push` somente leitura pertencente ao `root` bloqueia qualquer push fora de `refs/heads/housekeeper/*`. `aitown housekeeper setup` rejeita PATs do GitHub com `permissions.admin == true`. O Housekeeper **nunca** aprova nem faz merge de PRs.
- **Sandboxing systemd:** `NoNewPrivileges=yes`, `CapabilityBoundingSet=`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateDevices=yes`, `PrivateTmp=yes`, `ProtectProc=invisible`, `RestrictSUIDSGID=yes`, `RestrictNamespaces=yes`, `MemoryMax=2560M`, `CPUQuota=100%`.

## Pré-requisitos

- Hub convergido com a role Ansible `hub_ops` (instala `omp` e `gh` verificados por SHA-256, `tmux`, `go`/`uv` compartilhados em modo somente leitura, `aitown-hk`, socket do inspetor e unit systemd)
- Bot dedicado do `@BotFather` (nunca reutilize o token do bot do Hermes)
- PAT fine-grained opcional do GitHub restrito ao repositório (`Contents: Read/Write`, `Pull requests: Read/Write`, **sem** Administration)

## Configurar e Implantar (`setup --apply`)

```bash
# Assistente interativo: valida o token via getMe, impede reutilizar o bot do Hermes,
# valida PAT opcional não-admin do GitHub, descobre chat_id e user ID automaticamente,
# criptografa secrets/hub-housekeeper.sops.yaml em memória, registra comandos `/`,
# transmite segredos ao Hub e habilita/reinicia aitown-housekeeper-bot.service no Hub.
./bin/aitown housekeeper setup --apply

# Pré-visualizar sem gravar segredos nem alterar o Hub
./bin/aitown housekeeper setup --dry-run

# Modo não-interativo (nunca passe tokens em flags na linha de comando)
printf '%s\n' "$BOT_TOKEN" | ./bin/aitown housekeeper setup --token-stdin --no-gh-token --chat-id <id> --allowed-users <uid> --repo-url https://github.com/<owner>/<repo>.git --apply
```

Ordem de prioridade de credenciais:
1. Systemd `$CREDENTIALS_DIRECTORY/housekeeper.env` (no Hub dentro de `aitown-housekeeper-bot.service`)
2. Variáveis de ambiente (`AITOWN_HOUSEKEEPER_TELEGRAM_BOT_TOKEN` + `AITOWN_HOUSEKEEPER_TELEGRAM_CHAT_ID`)
3. `secrets/hub-housekeeper.sops.yaml` (fail-closed se existir e estiver inválido)
4. Legado `secrets/housekeeper-bot.sops.yaml` (fail-closed se existir e estiver inválido)
5. Fallback `secrets/spoke-alertmanager.sops.yaml`

## Autenticar Providers da Factory no Hub (`login` e `models`)

O Housekeeper do Hub mantém seu **próprio** cofre isolado do `omp` em `/var/lib/aitown-housekeeper/.omp/agent` — totalmente separado do `omp` pessoal da sua workstation:

```bash
# Login interativo dentro do aitown-hk no Hub
./bin/aitown housekeeper login
./bin/aitown housekeeper login anthropic

# Listar/buscar modelos disponíveis no cofre do Hub
./bin/aitown housekeeper models
./bin/aitown housekeeper models find minimax
```

`factory/config/housekeeper-omp.yaml` fixa papéis determinísticos e fallbacks mútuos exclusivamente entre `minimax-code` e `zai`, execução stateless (`memory.backend: "off"`, `autolearn.enabled: false`, `prewalk.enabled: false`), e limites de segurança e recursos para a VPS do Hub (`browser`/`computer`/`fetch`/`web_search`/`lsp`/`eval.autoProvision`/`telemetry.otlpExportEnabled`/`task.isolation` desligados, `task.maxConcurrency: 2`, `task.workerThreads: 2`, `astGrep`/`astEdit`/`security`/`bash.gitGuard`/`bashInterceptor`/`edit.enforceSeenLines`/`tools.abortOnFabricatedResult` ligados, `compaction.enabled: true`).

## Acesso Direto (Workstation e Mobile, Mesmo com Notebook Desligado)

```bash
# Workstation: entrar na sessão persistente tmux + omp do Hub
./bin/aitown housekeeper shell

# Mobile / Orca SSH direto pela Tailnet (sem depender da workstation)
ssh <hub-tailnet-host> -t "sudo /usr/local/sbin/aitown-housekeeper-shell"
```

## Skills Especializadas

Tanto `aitown housekeeper shell` quanto `/work` iniciam o `omp` com `--no-skills` e carregam estritamente três skills focadas de `skills/housekeeper/` (embutidas no binário da CLI como fallback):
- **`factory-triage`:** mapa de diagnóstico somente leitura nos 4 planos de falha da Factory (Sandbox/Broker/Egress, Governance/Kanban/Installer, Credential Gateway/Hermes, CI/Delivery/GitOps).
- **`factory-fix-and-verify`:** invariantes de segurança, regra das fixtures espelho em `internal/security/testdata/valid/`, comandos de teste com baixo consumo de RAM no Hub e seção obrigatória de Rollout pós-merge no PR.
- **`hub-incident-recovery`:** playbooks para containers parados, `aitown/sandbox-base:1.0.0` ausente, pressão de disco e falhas de probes do Spoke.

`aitown-housekeeper-shell` também faz fast-forward best-effort de `/var/lib/aitown-housekeeper/repo` quando está limpo e na branch `main` para carregar automaticamente skills e `housekeeper-omp.yaml` atualizados.

## Apply Pós-Merge (`aitown housekeeper apply` / `/apply`)

Depois de revisar e fazer merge de um PR na `main`, aplique no Hub sem passar pelo `omp`:

```bash
# Pré-visualizar a classificação do diff (sem mutações)
./bin/aitown housekeeper apply --dry-run

# Aplicar origin/main mergeado (Faixas A/B/C; Faixa D bloqueada)
./bin/aitown housekeeper apply
```

| Faixa | Caminhos | Ação no `apply` |
|---|---|---|
| **A — Runtime Factory** | `factory/*` (exceto `tests/`, `evals/`, `housekeeper-omp.yaml`) | Sync `/opt/aitown`, recria `hermes-bootstrap` (aguarda exit 0), recria `hermes`, roda `install_profiles.py check`. |
| **B — Configs bind-mounted do Hub** | `hub/sandbox/egress-allowlist.yaml`, `hub/hermes/egress-allowlist.yaml`, `hub/credential-gateway/routes.yaml`, `hub/caddy/Caddyfile`, `hub/headscale/acl.hujson`, `hub/monitoring/vmagent-scrape.yml`, `hub/komodo/resources.toml` | Sync `/opt/aitown`, recria apenas o(s) serviço(s) afetado(s). |
| **C — Hub ops / CLI** | `cmd/aitown/*`, `skills/*`, `ansible/roles/hub_ops/*`, `internal/*` (exceto pacotes de imagem) | Sync `/opt/aitown`, roda `ansible-playbook --tags hub_ops`, agenda restart atrasado do bot (~3s). |
| **0 — Apenas sync** | `docs/*`, `factory/tests/*`, `factory/evals/*`, `factory/config/housekeeper-omp.yaml`, `tests/*`, `.github/*`, `scripts/*`, `templates/*`, configs/docs na raiz | Sync `/opt/aitown`, zero restarts de container. |
| **D — Bloqueada (fail closed)** | Imagens Hub (`hub/images/*`, `cmd/{sandbox-broker,sandbox-egress-proxy,credential-gateway}/*`, `internal/{sandboxbroker,egressproxy,credgateway}/*`, `go.mod`, `go.sum`), `hub/compose.yaml`, `hub/.env.example`, lockfiles, `spoke/*`, `terraform/*`, `secrets/*`, Ansible fora de `hub_ops`, caminhos não reconhecidos | **Recusado.** Exige digest do CI + SOPS na workstation / `aitown setup --role hub` ou `aitown gitops publish`. |

## Paridade CLI ↔ Bot do Telegram

Enviar `/start` (ou texto livre) abre um painel interativo com botões inline (`callback_query`) no mesmo padrão visual do bot da Factory.

| CLI | Bot do Telegram | Notas |
|---|---|---|
| `aitown housekeeper setup [--token-stdin] [--gh-token-stdin\|--no-gh-token] [--repo-url URL] [--chat-id ID] [--allowed-users IDS] [--apply] [--dry-run]` | *(configura perfil do Hub)* | Criptografa `secrets/hub-housekeeper.sops.yaml` e com `--apply` habilita `aitown-housekeeper-bot.service` no Hub. |
| `aitown housekeeper shell` | *(tmux+omp interativo no Hub)* | Acesso SSH/PTY direto à sessão isolada do `omp` no Hub. |
| `aitown housekeeper login [provider]` | *(auth omp no Hub)* | Autentica providers em `/var/lib/aitown-housekeeper/.omp/agent`. |
| `aitown housekeeper models [args...]` | *(catálogo omp no Hub)* | Lista modelos disponíveis ao Housekeeper do Hub. |
| `aitown housekeeper status [--target hub\|spoke\|all] [--strict] [--local]` | `/status [hub\|spoke\|all]` | Probes via SSH ou socket local do inspetor (`--local` no Hub). |
| `aitown housekeeper defects [--all] [--local]` | `/defects [all]` | Lê SQLite do Kanban `factory` no Hub em modo leitura com botões `[🔧 Trabalhar <id>]`. |
| `aitown housekeeper logs <aitown-container> [--tail 80] [--local]` | *(CLI / ferramenta omp)* | Retorna tail redigido (1–200 linhas) de um container gerenciado. |
| `aitown housekeeper work [defect-id] [--problem "..."] [--auto] [--model <m>] [--local]` | `/work [defect-id \| --problem <desc> \| <texto>] [--model <m>]` | Na workstation delega via SSH ao `aitown-hk` no Hub; o bot roda `omp -p --no-session` em git worktree efêmera. |
| `aitown housekeeper apply [--dry-run\|--plan] [--local]` | `/apply [plan\|--yes]` | Planeja ou aplica mudanças mergeadas de `origin/main` no Hub (Faixas A/B/C; Faixa D bloqueada). `/apply` no Telegram exibe plano com confirmação em 2 etapas. |
| *(controle de job)* | `/cancel` | Cancela uma execução `/work` em andamento de forma limpa. |
| `aitown housekeeper notify --event start\|problem\|solution\|pr --title "<t>" [--body "<b>"] [--pr <url>] [--dry-run]` | `/notify <event> <title> [\| <body> [\| <pr_url>]]` ou estilo flags | Mascara segredos e escapa HTML antes do envio. |
| `aitown housekeeper bot [--local] [--dry-run]` | *(serviço systemd no Hub)* | Recusa fazer polling fora do modo `--local`/Hub (exceto `--dry-run`) para impedir acoplamento à workstation. |

## Verificação

```bash
./bin/aitown housekeeper bot --dry-run --json
./bin/aitown housekeeper status --target hub --json
./bin/aitown housekeeper logs aitown-hermes --tail 40
./bin/aitown security audit --full --json   # verifica sec-hub-housekeeper-isolation e rt-hub-housekeeper
```
