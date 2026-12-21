[English](../../en/adr/ADR-0013-factory-housekeeper.md) | [Português](ADR-0013-factory-housekeeper.md)

# ADR-0013: Factory Housekeeper — Agente Ágil via Orca + `omp` (Zero Containers no Hub)

- **Status:** Aceita (substitui o desenho anterior de 5 containers no Hub)
- **Escopo:** `skills/aitown-housekeeper/SKILL.md`, `internal/housekeeper/{defects,telegram,prompt,bot}.go`, `cmd/aitown/housekeeper_ops.go`, `.github/CODEOWNERS`

## Contexto

Os agentes de produto da fábrica (`architect-lead`, `engineer`, `reviewer`) nunca devem alterar seus próprios guardrails, pipelines de CI, stack Compose do Hub ou políticas do Spoke. Quando um card trava por defeito estrutural (`DF — …` no Kanban `factory` do Hub) ou um container cai (por exemplo `aitown-hermes` ou `aitown-caddy`), é necessário um agente outside-in.

Uma implementação anterior adicionou cinco containers permanentes no Compose do Hub (`housekeeper-api`, `housekeeper-poller`, `housekeeper-gateway`, `housekeeper-egress-proxy`, `housekeeper-scheduler`), um segundo socket Unix do `sandbox-broker`, duas imagens extras, cinco perfis SOPS e ~23k LOC. Na prática apresentou falhas graves:
- **Não conseguia** recuperar um `aitown-hermes` caído (não tinha SSH/Docker e dependia do plugin do próprio Hermes para publicar defeitos).
- Rejeitava o fluxo real do operador: abrir o `omp` rapidamente num terminal Orca (workstation ou celular).
- Carregava complexidade pesada e não verificada (`housekeeper-api` sem egress para `api.github.com`, polling queimando limite de tentativas e `/retry` sem resetar contadores).

## Decisão

Substituir a stack de 5 containers no Hub por um **Housekeeper enxuto via Orca + `omp`** executado na workstation (ou terminal Orca mobile):

1. **Zero containers no Hub, zero perfis SOPS novos.** Sem serviços Compose `housekeeper-*`, imagens extras, redes, volumes, sockets do broker ou espelhos de auditoria dedicados.
2. **Inspeção direta e read-only no Hub (`internal/housekeeper/defects.go`).** `aitown housekeeper status`, `defects` e `work` consultam probes do Hub/Spoke e o SQLite do Kanban `factory` em modo somente leitura direto no volume Docker `aitown-hub_hermes-home` via SSH fixado, além de `docker ps -a`. Funciona **mesmo com o `aitown-hermes` fora do ar**.
3. **Orca + `omp` interativo por padrão (`cmd/aitown/housekeeper_ops.go`).** `aitown housekeeper work [defect-id]` ou `--problem "<incidente>"` inicia o `omp` com a skill embarcada `skills/aitown-housekeeper/SKILL.md` e o estado real dos containers do Hub (`--auto` roda `omp -p --no-session` e proíbe mutações ao vivo nas VPS).
4. **Notificações e bot 1:1 no Telegram reutilizando o bot de alertas existente (`internal/housekeeper/{telegram,bot}.go`).** `aitown housekeeper notify --event start|problem|solution|pr` mascara segredos, escapa HTML e reaproveita `secrets/spoke-alertmanager.sops.yaml` (ou overrides opcionais `AITOWN_HOUSEKEEPER_TELEGRAM_BOT_TOKEN` / `AITOWN_HOUSEKEEPER_TELEGRAM_CHAT_ID`). `aitown housekeeper bot` roda long-polling (`getUpdates`) exclusivamente na workstation com allowlist fail-closed (`AITOWN_HOUSEKEEPER_TELEGRAM_ALLOWED_USERS`, ou `chat_id` privado positivo por padrão), expondo `/status`, `/defects`, `/work` (sempre `--auto`, somente PR e concorrência única), `/cancel`, `/notify` e `/help`.
5. **Limite estrito de PR.** O Housekeeper cria branches `housekeeper/<slug>`, executa `make cli-test`, `make factory-test` e `./bin/aitown security audit --static --json`, e abre PR via `gh pr create`. **Nunca aprova nem faz merge**; `.github/CODEOWNERS` e proteção de branch mantêm a decisão com o operador.

## Consequências

- Remoção de 5 containers no Hub, 2 imagens de CI, 5 perfis SOPS, 10 checks `sec-hk-*` + 14 shadow fixtures e >22k LOC de manutenção.
- Recuperação de incidentes funciona mesmo com Hermes ou Caddy parados.
- Fluxo único e rápido na workstation e no Orca mobile, com avisos no Telegram para `start`, `problem`, `solution` e `pr`.
- Execução autônoma em segundo plano com a workstation desligada é trocada deliberadamente por simplicidade e confiabilidade real.
