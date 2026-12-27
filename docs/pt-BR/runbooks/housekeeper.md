[English](../../en/runbooks/housekeeper.md) | [Português](housekeeper.md)

# Runbook do Housekeeper (`aitown-hk` + `omp` no Hub)

O Housekeeper ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) roda **24/7 diretamente no host da VPS do Hub** sob o usuário de sistema sem privilégios `aitown-hk` (`nologin`, zero `sudo`, zero grupo `docker`, zero chave `age`). Ele adiciona **zero containers Docker ao Hub**, funciona mesmo com sua workstation desligada ou com o `aitown-hermes` fora do ar, e nunca toca no seu `~/.omp/agent` pessoal nem no seu checkout local.

## Fronteiras de Segurança

- **Isolamento de conta:** `aitown-hk` usa `/usr/sbin/nologin`, não pertence a nenhum grupo privilegiado (`docker`/`sudo`/`ops`/`root`) e não consegue ler `/opt/aitown/hub/.env` nem `/etc/sudoers.d/`.
- **Inspetor somente leitura por socket:** Saúde de containers, leitura do Kanban e tail de logs redigidos passam por `/run/aitown-hk-inspect/inspect.sock` (`0660 root:aitown-hk`), que aceita apenas consultas fixas somente leitura (`ps`, `health`, `spoke-health`, `defects`, `defect <id>`, `logs <container> [1..200]`, `boards`, `cards <board> [all]`, `card <board> <id>`, `hermes-status`, `spoke-k8s`, `spoke-forge`, `spoke-ci`) — zero comandos Docker mutantes.
- **Socket de ops de ação fixa:** `/run/aitown-hk-ops/ops.sock` (`0660 root:aitown-hk`) aceita apenas as ações listadas em [Operações controladas](#operações-controladas). A confirmação do operador antes de usá-lo é uma regra de prompt, não um controle técnico (veja a [ADR-0013](../adr/ADR-0013-factory-housekeeper.md)).
- **Isolamento de credenciais:** `secrets/hub-housekeeper.sops.yaml` é transmitido para `/opt/aitown/hub/housekeeper/.env` (`0600 root:root`). `aitown-housekeeper-bot.service` lê esse arquivo via systemd `LoadCredential=housekeeper.env:/opt/aitown/hub/housekeeper/.env`. `buildOMPChildEnv` remove `TELEGRAM_BOT_TOKEN`, `CREDENTIALS_DIRECTORY`, e `SOPS_AGE_KEY_FILE` antes de iniciar `omp` ou `git`; apenas os caminhos dos sockets são repassados. Isto é limpeza de ambiente, não controle de acesso: o `omp` roda como o mesmo usuário e poderia ler o arquivo de credencial.
- **Aplicador pós-merge de ação fixa:** `/run/aitown-hk-apply/apply.sock` (`0660 root:aitown-hk`) é separado do inspetor somente leitura e aceita apenas `plan`, `apply` ou `apply-with-approval <rev-40-hex>`. Ele busca `origin/main` em `/var/lib/aitown/deploy-repo` (`0700 root:root`, nunca lendo o repo do agente), exige ancestralidade fast-forward, trava `flock` + cooldown de 60s, aplica apenas as Faixas 0/A/B/C, responde `approval_required` à Faixa D e bloqueia a Faixa E.
- **Faixa D somente pelo operador:** há duas vias. (1) Uma pessoa usa `sudo` fora dos sockets (`sudo aitown-hk-apply apply`, que é o que `aitown housekeeper apply` faz a partir da workstation); pedidos comuns via socket e o `aitown-hk-ops` (que executa o aplicador como root, sem `SUDO_USER`) são recusados. (2) Um toque no [bot aprovador](#aprovação-da-faixa-d-pelo-telefone) dedicado, cujo token só o root lê. O bot do Housekeeper não serve para isso: qualquer processo do `aitown-hk` (inclusive o `omp`) lê o token dele, e quem tem o token consegue ler de volta as mensagens que o bot enviou.
- **Limite de branch e PR-only:** Um hook `pre-push` somente leitura pertencente ao `root` bloqueia qualquer push fora de `refs/heads/housekeeper/*`. `aitown housekeeper setup` rejeita PATs do GitHub com `permissions.admin == true`. O Housekeeper **nunca** aprova nem faz merge de PRs.
- **Sandboxing systemd:** `NoNewPrivileges=yes`, `CapabilityBoundingSet=`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateDevices=yes`, `PrivateTmp=yes`, `ProtectProc=invisible`, `RestrictSUIDSGID=yes`, `RestrictNamespaces=yes`, `MemoryMax=2560M`, `CPUQuota=100%`.

## Pré-requisitos

- Hub convergido com a role Ansible `hub_ops` (instala `omp`, `gh`, `herdr` e `herdr-core`/`hc` verificados por SHA-256, `go`/`uv` compartilhados em modo somente leitura, `aitown-hk`, sockets de inspeção/ops/apply e unit systemd)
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

`factory/config/housekeeper-omp.yaml` fixa papéis determinísticos e fallbacks mútuos exclusivamente entre `minimax-code` e `zai`, execução stateless (`memory.backend: "off"`, `autolearn.enabled: false`, `prewalk.enabled: false`), e limites de segurança e recursos para a VPS do Hub (`fetch`/`web_search` ligados; `browser`/`computer`/`lsp`/`eval.autoProvision`/`telemetry.otlpExportEnabled`/`task.isolation` desligados, `task.maxConcurrency: 2`, `task.workerThreads: 2`, `astGrep`/`astEdit`/`security`/`bash.gitGuard`/`bashInterceptor`/`edit.enforceSeenLines`/`tools.abortOnFabricatedResult` ligados, `compaction.enabled: true`).

## Acesso Direto (Workstation e Mobile, Mesmo com Notebook Desligado)

```bash
# Workstation: conectar ao omp no terminal hc persistente (desconecte com ctrl+\; sobrevive a quedas do SSH)
./bin/aitown housekeeper shell

# omp direto no terminal SSH, sem multiplexador (flags do omp depois de `--`)
./bin/aitown housekeeper omp
./bin/aitown housekeeper omp -- --model zai/glm-5.4

# Sessão TUI completa do Herdr
./bin/aitown housekeeper shell --tui

# Mobile / Orca SSH direto pela Tailnet (sem depender da workstation)
ssh <hub-tailnet-host> -t "sudo /usr/local/sbin/aitown-housekeeper-shell"
```

## Operações Controladas

`inspect` é somente leitura; `ops` e `apply` alteram estado. Na workstation eles vão via SSH; dentro do `aitown-hk` adicione `--local`.

```bash
./bin/aitown housekeeper inspect boards
./bin/aitown housekeeper inspect card factory <task-id>
./bin/aitown housekeeper inspect spoke-k8s pods ci

./bin/aitown housekeeper ops restart-hermes
./bin/aitown housekeeper ops restart-service caddy
./bin/aitown housekeeper ops kanban-action factory <task-id> unblock "nota"
./bin/aitown housekeeper ops kanban-switch factory
./bin/aitown housekeeper ops sandbox-prune
```

`restart-service` aceita `hermes`, `sandbox-broker`, `sandbox-egress-proxy`, `hermes-egress-proxy`, `credential-gateway`, `caddy`, `vmagent`, `komodo-core` e `komodo-periphery`. `kanban-action` aceita `unblock`, `archive`, `approve_gate`, `promote`, `reopen` (devolve um card em revisão com ajustes solicitados) e `conclude` (marca um cartão de defeito da factory como `done`, para a recuperação retomar os cartões que ele acompanha; exige nota de prova e nunca conclui cartões de produto). `archive` recusa cartões de defeito da factory: um defeito arquivado os deixaria órfãos. `ops apply-plan|apply` delegam ao aplicador abaixo.

Após um upgrade do Hub, um terminal `hc` em execução mantém o ambiente antigo: encerre-o com `hc kill housekeeper` ou reinicie antes do próximo `shell`.

## Skills Especializadas

`aitown housekeeper shell`, `aitown housekeeper omp` e `/work` iniciam o `omp` com `--no-skills` e carregam estritamente três skills focadas de `skills/housekeeper/` (embutidas no binário da CLI como fallback):
- **`factory-triage`:** mapa de diagnóstico somente leitura nos 4 planos de falha da Factory (Sandbox/Broker/Egress, Governance/Kanban/Installer, Credential Gateway/Hermes, CI/Delivery/GitOps).
- **`factory-fix-and-verify`:** invariantes de segurança, regra das fixtures espelho em `internal/security/testdata/valid/`, comandos de teste com baixo consumo de RAM no Hub e seção obrigatória de Rollout pós-merge no PR.
- **`hub-incident-recovery`:** playbooks para containers parados, `aitown/sandbox-base:1.0.0` ausente, pressão de disco e falhas de probes do Spoke.

`aitown-housekeeper-shell` também faz fast-forward best-effort de `/var/lib/aitown-housekeeper/repo` quando está limpo e na branch `main` para carregar automaticamente skills e `housekeeper-omp.yaml` atualizados.

## Apply Pós-Merge (`aitown housekeeper apply` / `/apply`)

Depois de revisar e fazer merge de um PR na `main`, aplique no Hub sem passar pelo `omp`:

```bash
# Pré-visualizar a classificação do diff (sem mutações)
./bin/aitown housekeeper apply --dry-run

# Aplicar origin/main mergeado (na workstation: Faixas 0/A/B/C/D; a Faixa E é sempre bloqueada)
./bin/aitown housekeeper apply
```

| Faixa | Caminhos | Ação no `apply` |
|---|---|---|
| **A — Runtime Factory** | `factory/*` (exceto `tests/`, `evals/`, `housekeeper-omp.yaml`) | Sync `/opt/aitown`, recria `hermes-bootstrap` (aguarda exit 0), recria `hermes`, roda `install_profiles.py check`. |
| **B — Configs bind-mounted do Hub** | `hub/sandbox/egress-allowlist.yaml`, `hub/hermes/egress-allowlist.yaml`, `hub/caddy/Caddyfile`, `hub/monitoring/vmagent-scrape.yml`, `hub/komodo/resources.toml` | Sync `/opt/aitown`, recria apenas o(s) serviço(s) afetado(s). |
| **C — Hub ops / CLI** | `cmd/aitown/*`, `skills/*`, `ansible/roles/hub_ops/*`, `internal/*` (exceto pacotes de imagem e código de segredos) | Sync `/opt/aitown`, roda `ansible-playbook --tags hub_ops`, agenda restart atrasado do bot (~3s). |
| **0 — Apenas sync** | `docs/*`, `factory/tests/*`, `factory/evals/*`, `factory/config/housekeeper-omp.yaml`, `tests/*`, `.github/*`, `scripts/*`, `templates/*`, `secrets/examples/*`, `spoke/tests/*`, configs/docs na raiz | Sync `/opt/aitown`, zero restarts de container. |
| **D — Imagens / toolchains** (só operador) | `hub/images/*`, `cmd/{sandbox-broker,sandbox-egress-proxy,credential-gateway}/*`, `internal/{sandboxbroker,egressproxy,credgateway}/*`, `hub/sandbox/mise.toml`, `go.mod`, `go.sum` | `aitown setup hub-images-sync` (ou `waiting_ci`), `make hub-images-pull`, `docker compose up -d`; `mise.toml` e `sandbox-base` também rodam `hub-toolchains-sync` e refazem o probe de capacidades. |
| **D — Compose / lockfiles** (só operador) | `hub/compose.yaml`, `hub/.env.example`, `security/images.lock.yaml`, `security/artifacts.lock.yaml` | `make hub-images-pull`, `docker compose up -d`; `artifacts.lock.yaml` também converge `hub_ops`. |
| **D — GitOps do Spoke** (só operador) | todo `spoke/*` exceto `spoke/tests/*` | `aitown gitops publish` com `gitops.env`, hard refresh imediato do Argo CD (best-effort, exige `spoke-ops.env`), depois `spoke-health`. |
| **D — Código de segredos** (só operador) | `internal/secrets/*`, `cmd/aitown/secrets_*.go` | Sync `/opt/aitown`, roda `ansible-playbook --tags hub_ops` (recompila a CLI do Hub), agenda restart atrasado do bot. |
| **E — Somente workstation** | `secrets/*` (exceto `secrets/examples/*`), `.sops.yaml`, `hub/headscale/{config.yaml.tmpl,acl.hujson}`, `hub/credential-gateway/routes.yaml`, demais `hub/*` fora da allowlist, `terraform/*`, `bootstrap/*`, `ansible/{hub,spoke}.yml`, `ansible/group_vars/*`, `ansible/roles/{base,nftables,tailscale,docker_gvisor,k3s,spoke_ops}/*`, qualquer caminho não reconhecido | **Bloqueada** em qualquer via. |

Antes de qualquer mutação de Faixa D, o aplicador extrai o commit alvo e exige que `aitown security audit --static` passe nele. Um rollout que falha mantém o `/opt/aitown/.aitown-revision` anterior, para que o `apply` possa ser repetido.

- `waiting_ci`: o `hub-images.yml` ainda não publicou todas as imagens assinadas do commit alvo. Nada foi modificado; rode `apply` de novo depois.
- `approval_required`: um apply comum via socket encontrou a Faixa D, o bot aprovador não está utilizável ou a `origin/main` mudou. Use o botão de aprovação ou rode `aitown housekeeper apply` na workstation.
- `denied` / `approval_expired`: o operador recusou ou não respondeu em 120s. Nada foi modificado.
- **Publicações no Spoke** exigem o perfil opcional, somente root, `hub-gitops-publisher` (`secrets/hub-gitops-publisher.sops.yaml`, transmitido por `aitown secrets apply` para `/opt/aitown/hub/housekeeper/gitops.env`, `0600 root:root`; dê ao token fine-grained apenas `Contents: Read/Write` no repositório privado do overlay). Sem ele o status é `blocked` e nada é modificado.
- A auditoria e a verificação de imagens usam o `/usr/local/bin/aitown` instalado. Quando um merge também adiciona regras de auditoria ou comandos que o binário instalado não tem, convirja o Hub antes (`aitown setup --role hub`).

## Aprovação da Faixa D pelo telefone

Opcional. Sem ela, a Faixa D é aplicada pela workstation ou por SSH.

1. Crie um terceiro bot no `@BotFather`, usado só para aprovar (nunca o bot do Hermes nem o do Housekeeper), e envie `/start` a ele.
2. Criptografe `secrets/hub-apply-approver.sops.yaml` a partir de `secrets/examples/hub-apply-approver.example.yaml` (`APPROVER_TELEGRAM_BOT_TOKEN`, `APPROVER_TELEGRAM_CHAT_ID`, `APPROVER_TELEGRAM_ALLOWED_USERS`) e rode `aitown secrets apply`. O arquivo vai para `/opt/aitown/hub/housekeeper/approver.env` (`0600 root:root`) e nunca é um `LoadCredential`.
3. Com o auto-apply ligado, o pedido é enviado sozinho após um merge de Faixa D. Caso contrário, toque em **Aprovar Faixa D** no alerta da release, ou envie `/apply` no bot do Housekeeper e toque no botão.
4. O bot aprovador mostra o commit, o assunto e os arquivos da Faixa D. Toque em **Autorizar** ou **Recusar** em até 2 minutos; o bot do Housekeeper informa o resultado.

O próprio aplicador (root) envia a mensagem e faz polling com `getUpdates` durante esse pedido, sem daemon extra. Os botões levam um nonce de 96 bits e uso único, nunca armazenado nem impresso. Só contam os IDs de usuário listados, naquele chat; envia-se no máximo um pedido a cada 60s; e a aprovação vale apenas para o commit mostrado: se a `origin/main` mudou, nada é aplicado. A Faixa E continua bloqueada, e um token configurado igual ao do Housekeeper é recusado. O rollout roda dentro da unit do socket de apply (`ProtectHome=yes`), então imagens em registry privado exigem a via da workstation.

## Vigia Proativo de Defeitos e `/autowork`

O bot do Hub vigia o board `factory` e os containers do Hub pelo inspetor somente leitura, para você saber do problema sem precisar perguntar.

- **Intervalo:** `--watch-interval`. Com `--local` (o serviço no Hub) o padrão é `AITOWN_HOUSEKEEPER_WATCH_INTERVAL` ou `2m`; `0` desliga. Sem `--local` fica desligado, a menos que a flag seja passada.
- **Alertas:** um por novo defeito aberto (com `🔧 Corrigir agora`, `📋 Ver defeitos` e o botão do Auto-work) e um por container que parou. Um defeito resolvido ou container recuperado volta a alertar se o problema reaparecer. Containers de inicialização concluídos com sucesso (`aitown-hermes-bootstrap`, `aitown-sandbox-toolchains-init` com `Exited (0)`) são ignorados.
- **Reinícios:** os IDs de defeitos já vistos (até 200) persistem em `autowork.json` (`0600`) e são removidos quando resolvidos, então um restart do bot (inclusive o que o `/apply` agenda) não os alerta nem os inicia de novo. Um `/work` interrompido pelo restart não é relançado: use `/work <id>`. Os containers parados ficam só em memória, então um que continue parado é alertado de novo após o restart.

`/autowork on|off|status` (ou o botão inline) define se um novo defeito também inicia o `/work`. O padrão é **desligado**; `--auto-work` ou `AITOWN_HOUSEKEEPER_AUTO_WORK=1` muda o estado inicial. A escolha é salva em `/var/lib/aitown-housekeeper/autowork.json` (`0600`) e o valor salvo prevalece sobre a flag e a variável.

Limites de segurança, também com o Auto-work ligado:

- Somente PR em `housekeeper/*`; o Housekeeper nunca aprova nem faz merge.
- Nunca inicia sozinho um defeito com `Responsável: operator` (como `ci_repo_not_activated`) ou `Categoria: needs_credential`, nem um card sem alguma dessas linhas (como um escrito à mão).
- No máximo um job por vez (`/work` ou `/apply`). Defeitos vistos pela primeira vez com um job em andamento, e os excedentes do mesmo ciclo, são alertados mas **não entram em fila**: inicie pelo botão ou com `/work <id>`.
- `/autowork off` não interrompe um job em execução; use `/cancel`.

## Entrega Proativa Pós-Merge e `/autoapply`

A cada ciclo do vigia (mesmo intervalo do vigia de defeitos; uma falha na leitura de defeitos não o interrompe), o bot pede ao aplicador o plano de `origin/main`, então um merge é entregue sem você rodar nada.

| Plano | Auto-apply LIGADO | Auto-apply DESLIGADO |
|---|---|---|
| Faixas 0/A/B/C | Aplica e informa o resultado | Um alerta com `🚀 Aplicar agora`, `📋 Ver plano` e o botão da opção |
| Faixa D | Envia o pedido de 1 toque ao [bot aprovador](#aprovação-da-faixa-d-pelo-telefone) | Um alerta com `🔐 Aprovar Faixa D`, `📋 Ver plano` e o botão da opção |
| Faixa E (`blocked`) | Um alerta listando até 10 arquivos bloqueados | Igual |
| `waiting_ci` | Silencioso; verificado de novo no próximo ciclo | Igual |

`/autoapply on|off|status` (ou o botão inline) muda o modo. Com `--local` (o serviço no Hub) o padrão é **ligado**; `--auto-apply=false` ou `AITOWN_HOUSEKEEPER_AUTO_APPLY=0|false` muda o estado inicial (`1|true` liga nos demais casos; qualquer outro valor é erro). A escolha é salva em `autowork.json` (`0600`) e o valor salvo prevalece sobre a flag e a variável.

- **Uma vez por commit:** `handled_release_rev` é salvo em `autowork.json` antes de qualquer apply, pedido ou alerta, então restarts, recusas, expirações e falhas nunca entram em loop. Para repetir o mesmo commit, use `/apply`. Ligar o auto-apply não revisita um commit já alertado: use o botão dele. O registro é limpo quando o Hub fica atualizado.
- **Um job por vez:** enquanto um `/work` ou `/apply` roda, a release espera um ciclo posterior.
- O pedido da Faixa D depende do bot aprovador; sem ele o resultado é `approval_required` e você aplica pela workstation.

## Paridade CLI ↔ Bot do Telegram

Enviar `/start` (ou texto livre) abre um painel interativo com botões inline (`callback_query`) no mesmo padrão visual do bot da Factory.

| CLI | Bot do Telegram | Notas |
|---|---|---|
| `aitown housekeeper setup [--token-stdin] [--gh-token-stdin\|--no-gh-token] [--repo-url URL] [--chat-id ID] [--allowed-users IDS] [--apply] [--dry-run]` | *(configura perfil do Hub)* | Criptografa `secrets/hub-housekeeper.sops.yaml` e com `--apply` habilita `aitown-housekeeper-bot.service` no Hub. |
| `aitown housekeeper shell [--direct\|--tui]` | *(`omp` interativo no Hub)* | Terminal `hc` persistente; `--direct` roda o `omp` puro, `--tui` abre o Herdr. |
| `aitown housekeeper omp [-- args...]` | *(`omp` interativo no Hub)* | `omp` no PTY do SSH, sem multiplexador. |
| `aitown housekeeper inspect <cmd> [args...] [--local]` | *(CLI / ferramenta omp)* | Comandos somente leitura do inspetor. |
| `aitown housekeeper ops <cmd> [args...] [--local]` | *(CLI / ferramenta omp)* | Operações de ação fixa da Factory. |
| `aitown housekeeper login [provider]` | *(auth omp no Hub)* | Autentica providers em `/var/lib/aitown-housekeeper/.omp/agent`. |
| `aitown housekeeper models [args...]` | *(catálogo omp no Hub)* | Lista modelos disponíveis ao Housekeeper do Hub. |
| `aitown housekeeper status [--target hub\|spoke\|all] [--strict] [--local]` | `/status [hub\|spoke\|all]` | Probes via SSH ou socket local do inspetor (`--local` no Hub). |
| `aitown housekeeper defects [--all] [--local]` | `/defects [all]` | Lê SQLite do Kanban `factory` no Hub em modo leitura com botões `[🔧 Trabalhar <id>]`. |
| `aitown housekeeper logs <aitown-container> [--tail 80] [--local]` | *(CLI / ferramenta omp)* | Retorna tail redigido (1–200 linhas) de um container gerenciado. |
| `aitown housekeeper work [defect-id] [--problem "..."] [--auto] [--model <m>] [--local]` | `/work [defect-id \| --problem <desc> \| <texto>] [--model <m>]` | Na workstation delega via SSH ao `aitown-hk` no Hub; o bot roda `omp -p --no-session` em git worktree efêmera. |
| `aitown housekeeper apply [--dry-run\|--plan] [--local]` | `/apply [plan\|--yes]` | Planeja ou aplica mudanças mergeadas de `origin/main` no Hub (Faixas 0/A/B/C; Faixa D só pelo operador, na workstation; Faixa E bloqueada). `/apply` no Telegram exibe plano com confirmação em 2 etapas, substituída, na Faixa D, pelo botão de aprovação. |
| `aitown housekeeper bot [--auto-apply]` | `/autoapply [on\|off\|status]` | Liga ou desliga a entrega proativa de releases mergeadas (padrão LIGADO com `--local`). |
| `aitown housekeeper bot [--watch-interval 2m] [--auto-work]` | `/autowork [on\|off\|status]` | Liga ou desliga o `/work` automático (somente PR) para novos defeitos elegíveis. |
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
