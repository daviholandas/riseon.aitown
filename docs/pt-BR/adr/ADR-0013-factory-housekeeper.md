[English](../../en/adr/ADR-0013-factory-housekeeper.md) | [Português](ADR-0013-factory-housekeeper.md)

# ADR-0013: Factory Housekeeper — Agente `aitown-hk` + `omp` Endurecido no Hub (24/7, Zero Acoplamento com a Workstation)

- **Status:** Aceita (substitui tanto a stack de 5 containers no Hub quanto o bot restrito à workstation)
- **Escopo:** `ansible/roles/hub_ops/{tasks/housekeeper.yml,files/aitown-hk-inspect,files/aitown-housekeeper-shell,files/aitown-hk-pre-push,templates/aitown-hk-inspect.*,templates/aitown-housekeeper-bot.service.j2}`, `security/artifacts.lock.yaml`, `skills/aitown-housekeeper/SKILL.md`, `factory/config/housekeeper-omp.yaml`, `internal/housekeeper/{defects,inspect,telegram,prompt,bot,setup}.go`, `cmd/aitown/housekeeper_ops.go`, `internal/security/{hubchecks,runtime}.go`, `secrets/examples/hub-housekeeper.example.yaml`, `.github/CODEOWNERS`

## Contexto

Os agentes de produto da fábrica (`architect-lead`, `engineer`, `reviewer`) nunca devem alterar seus próprios guardrails, pipelines de CI, stack Compose do Hub ou políticas do Spoke. Quando um card trava por defeito estrutural (`DF — …` no Kanban `factory` do Hub) ou um container cai (por exemplo `aitown-hermes` ou `aitown-caddy`), é necessário um agente outside-in.

Dois desenhos anteriores se mostraram inadequados:
- A **stack de 5 containers no Compose do Hub** (~23k LOC, 2 imagens extras, 5 perfis SOPS) não recuperava um `aitown-hermes` parado, tinha falhas não verificadas de egress e adicionava alto custo de manutenção.
- Rodar o **bot do Telegram e o `omp` na workstation do operador** eliminou overhead no Hub, mas acoplou a recuperação da fábrica ao notebook estar ligado, colidiu com o `~/.omp/agent` pessoal e alterou o checkout local do operador.

## Decisão

Executar um **Housekeeper enxuto e endurecido 24/7 diretamente no host da VPS do Hub** sob uma conta de sistema sem privilégios (`aitown-hk`), com zero containers extras no `hub/compose.yaml` e zero acoplamento com a workstation:

1. **Conta sem privilégios (`aitown-hk`).** Usuário de sistema com `/usr/sbin/nologin`, **zero** `sudo`, **zero** grupo `docker`/`ops`/`root` e sem chave privada `age`. As ferramentas (`omp` v19.8.6, `gh` v2.106.1) são verificadas por SHA-256 em `security/artifacts.lock.yaml`, além de `go` e `uv` compartilhados em modo somente leitura via symlinks em `/usr/local/bin`.
2. **Inspetor somente leitura ativado por socket (`aitown-hk-inspect.socket`).** `aitown-hk` nunca executa `sudo` nem acessa `/var/run/docker.sock`. Consultas somente leitura (`ps`, `health`, `spoke-health`, `defects`, `defect <id>`, `logs <container> [1..200]` com redação de segredos) passam por `/run/aitown-hk-inspect/inspect.sock` (`0660 root:aitown-hk`). Verbos Docker mutantes são estruturalmente proibidos e auditados por `sec-hub-housekeeper-isolation`.
3. **Hardening systemd + `LoadCredential`.** `secrets/hub-housekeeper.sops.yaml` (perfil opcional do Hub em `internal/secrets/secrets.go`) é transmitido para `/opt/aitown/hub/housekeeper/.env` (`0600 root:root`). `aitown-housekeeper-bot.service` lê esse arquivo estritamente via `LoadCredential=housekeeper.env:/opt/aitown/hub/housekeeper/.env` com `NoNewPrivileges=yes`, `CapabilityBoundingSet=`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateDevices=yes`, `PrivateTmp=yes`, `ProtectProc=invisible`, `RestrictSUIDSGID=yes`, `RestrictNamespaces=yes`, `MemoryMax=2560M` e `CPUQuota=100%`.
4. **Ambiente limpo do `omp` + worktrees efêmeras + hook `pre-push`.** `buildOMPChildEnv` repassa apenas uma allowlist explícita de variáveis para `omp` e `git` — `TELEGRAM_BOT_TOKEN`, `CREDENTIALS_DIRECTORY`, `SOPS_AGE_KEY_FILE` e variáveis externas do pai nunca ficam expostas. Cada execução de `/work` roda em uma git worktree destacada e descartável em `/var/lib/aitown-housekeeper/worktrees/` com hook `pre-push` pertencente ao `root` rejeitando qualquer push fora de `refs/heads/housekeeper/*`.
5. **Acesso direto da workstation e mobile.** De qualquer workstation ou terminal Orca mobile (mesmo com o notebook principal desligado), o operador entra direto na sessão isolada `tmux` + `omp` do Hub via `aitown housekeeper shell` (ou `sudo /usr/local/sbin/aitown-housekeeper-shell`), gerencia logins exclusivos da Factory com `aitown housekeeper login|models` ou aciona o bot 24/7 no Telegram (`/start`, `/status`, `/defects`, `/work`, `/cancel`, `/notify`, `/help`).
6. **Limite estrito de PR.** O validador de token GitHub (`ValidateHousekeeperGHToken`) rejeita PATs com `permissions.admin == true`. O Housekeeper nunca aprova nem faz merge de PRs; `.github/CODEOWNERS` e proteção de branch mantêm a decisão com o operador.
7. **Auditoria contínua.** O check estático `sec-hub-housekeeper-isolation` (#32) e a probe de runtime `rt-hub-housekeeper` (#27) validam a fronteira `aitown-hk` em toda execução.

## Consequências

- Zero dependência da workstation: `/work` no Telegram e diagnóstico de incidentes funcionam 24/7 mesmo com qualquer notebook desligado.
- Isolamento total entre o `omp`/checkout pessoal do operador e o Housekeeper da Factory.
- Zero containers extras no Hub e nenhum `docker.sock` ou `sudo` concedido a contas de agente.
- Mutações ao vivo no Hub/Spoke permanecem comandos explícitos do operador via SSH `ops` (o Housekeeper diagnostica em modo leitura, abre PRs em `housekeeper/*` e exibe o comando exato de recuperação).
