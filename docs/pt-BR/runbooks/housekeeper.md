[English](../../en/runbooks/housekeeper.md) | [Português](housekeeper.md)

# Runbook do Housekeeper (Orca + `omp`)

O Housekeeper ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) roda direto na sua workstation ou em um terminal Orca mobile usando `omp`. Ele usa **zero containers no Hub** e funciona mesmo quando o `aitown-hermes` está fora do ar.

## Pré-requisitos

- `omp` instalado e autenticado no `PATH`
- Acesso SSH do `aitown` ao Hub configurado (`aitown preflight`)
- `gh` autenticado para abrir PRs (nunca aprovar/mergear)
- `secrets/spoke-alertmanager.sops.yaml` existente + chave age local (ou `AITOWN_HOUSEKEEPER_TELEGRAM_BOT_TOKEN` + `AITOWN_HOUSEKEEPER_TELEGRAM_CHAT_ID`) para notificações e o bot no Telegram
- `AITOWN_HOUSEKEEPER_TELEGRAM_ALLOWED_USERS` opcional (IDs positivos do Telegram separados por vírgula): obrigatório quando `chat_id` for grupo ou canal; em DM privada positiva, esse ID já é autorizado por padrão

## Paridade CLI ↔ Bot do Telegram

| CLI | Bot do Telegram | Notas |
|---|---|---|
| `aitown housekeeper status [--target hub\|spoke\|all] [--strict]` | `/status [hub\|spoke\|all]` | Executa `readiness.Doctor` + `docker ps -a` do Hub via SSH; o bot também exibe `/work` ativo. |
| `aitown housekeeper defects [--all]` | `/defects [all]` | Lê o SQLite do Kanban `factory` no Hub em modo read-only e lista containers parados. |
| `aitown housekeeper work [defect-id] [--problem "..."] [--auto] [--model <m>] [--no-telegram]` | `/work [defect-id \| --problem <desc> \| <texto>] [--model <m>]` | No bot roda sempre em `omp -p --no-session` (`--auto`, somente PR, concorrência única). |
| *(controle de job)* | `/cancel` | Cancela uma execução `/work` em andamento de forma limpa. |
| `aitown housekeeper notify --event start\|problem\|solution\|pr --title "<t>" [--body "<b>"] [--pr <url>] [--dry-run]` | `/notify <event> <title> [\| <body> [\| <pr_url>]]` ou estilo flags | Mascara segredos e escapa HTML antes do envio. |
| `aitown housekeeper --help` | `/help`, `/start` | Lista todos os comandos e exemplos de uso. |

## Comandos

```bash
# 1. Checar saúde do Hub/Spoke e estado dos containers do Hub (funciona mesmo com aitown-hermes fora do ar)
./bin/aitown housekeeper status
./bin/aitown housekeeper status --target hub --strict --json

# 2. Inspecionar defeitos abertos da fábrica e containers parados no Hub
./bin/aitown housekeeper defects
./bin/aitown housekeeper defects --all --json

# 3. Trabalhar um card de defeito específico (ou omitir o ID para pegar o mais prioritário)
./bin/aitown housekeeper work t_2a5edaea

# 4. Diagnosticar/recuperar incidente ao vivo (funciona mesmo com aitown-hermes fora do ar)
./bin/aitown housekeeper work --problem "container aitown-hermes parou"

# 5. Diagnóstico não-interativo somente PR (--auto proíbe mutações nas VPS)
./bin/aitown housekeeper work t_2a5edaea --auto

# 6. Enviar ou pré-visualizar notificação no Telegram (mascara segredos automaticamente)
./bin/aitown housekeeper notify --event start --title "Investigando" --body "Checando Hub" --dry-run
./bin/aitown housekeeper notify --event pr --title "Correção pronta" --body "Testes verdes" --pr "https://github.com/<owner>/<repo>/pull/<n>"

# 7. Rodar o bot de long-polling do Telegram na workstation (paridade 1:1 com a CLI, zero containers no Hub)
./bin/aitown housekeeper bot --dry-run --json
./bin/aitown housekeeper bot
```

## Executando o Bot como Serviço da Workstation

O Alertmanager usa apenas `sendMessage` e nunca faz polling em `getUpdates`, então o bot da workstation pode reutilizar `secrets/spoke-alertmanager.sops.yaml` com segurança desde que exista apenas **uma** instância de `aitown housekeeper bot` fazendo polling nesse token (o Telegram retorna HTTP `409` se houver duas). Você pode mantê-lo aberto em um terminal Orca ou configurar uma unit opcional `systemd --user` apontando para `/caminho/para/bin/aitown housekeeper bot` com `WorkingDirectory` no repositório.

## Limites

- Mutações ao vivo nas VPS exigem confirmação do operador dentro do terminal Orca interativo (`--auto` e `/work` no Telegram nunca alteram VPS ao vivo).
- A autorização do bot é fail-closed: apenas mensagens de IDs positivos permitidos e do `chat_id` configurado são processadas; bots, remetentes não autorizados, outros chats e mensagens antigas pré-boot são ignorados silenciosamente.
- Correções no repositório vão sempre em branch `housekeeper/<slug>` com abertura de PR; o Housekeeper **nunca aprova nem faz merge**.
- Todas as mensagens no Telegram mascaram tokens, chaves PEM, chaves age e headers Bearer antes do envio.
