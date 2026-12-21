[English](../../en/runbooks/housekeeper.md) | [Português](housekeeper.md)

# Runbook do Housekeeper (`aitown-hk` + `omp` no Hub)

O Housekeeper ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) roda **24/7 diretamente no host da VPS do Hub** sob o usuário de sistema sem privilégios `aitown-hk` (`nologin`, zero `sudo`, zero grupo `docker`, zero chave `age`). Ele adiciona **zero containers Docker ao Hub**, funciona mesmo com sua workstation desligada ou com o `aitown-hermes` fora do ar, e nunca toca no seu `~/.omp/agent` pessoal nem no seu checkout local.

## Fronteiras de Segurança

- **Isolamento de conta:** `aitown-hk` usa `/usr/sbin/nologin`, não pertence a nenhum grupo privilegiado (`docker`/`sudo`/`ops`/`root`) e não consegue ler `/opt/aitown/hub/.env` nem `/etc/sudoers.d/`.
- **Inspetor somente leitura por socket:** Saúde de containers, leitura do Kanban e tail de logs redigidos passam por `/run/aitown-hk-inspect/inspect.sock` (`0660 root:aitown-hk`), que aceita apenas consultas fixas somente leitura (`ps`, `health`, `spoke-health`, `defects`, `defect <id>`, `logs <container> [1..200]`) — zero comandos Docker mutantes.
- **Isolamento de credenciais:** `secrets/hub-housekeeper.sops.yaml` é transmitido para `/opt/aitown/hub/housekeeper/.env` (`0600 root:root`). `aitown-housekeeper-bot.service` lê esse arquivo via systemd `LoadCredential=housekeeper.env:/opt/aitown/hub/housekeeper/.env`. `buildOMPChildEnv` remove `TELEGRAM_BOT_TOKEN`, `CREDENTIALS_DIRECTORY` e `SOPS_AGE_KEY_FILE` antes de iniciar `omp` ou `git`.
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
