# Entrar na conta de um CLI

Este roteiro é feito por você, na sua máquina, em um terminal interativo.
Nenhum login, senha, código ou chave passa pelo repositório, pelos logs ou pela
conversa.

## O que você vai precisar

- Docker rodando na máquina.
- Suas contas de Claude, ChatGPT (com login por código de dispositivo ativado
  nas configurações de segurança) e Google Antigravity (`agy`).
- Uma chave de API da Z.AI (GLM) para o `omp` (o `omp` **não** usa o login do
  Claude).

## 1. Construir as imagens (uma vez, ~2-4 min)

Na raiz do repositório:

```sh
proof/agent-clis/build-images.sh
```

## 2. Entrar em `claude`, `codex` e `agy`

Os três rodam em rede interna isolada e só alcançam o fornecedor pelo proxy de
saída da fábrica. Se algo falhar, o script mostra os hosts que o proxy recusou.

```sh
proof/agent-clis/login.sh claude
proof/agent-clis/login.sh codex
proof/agent-clis/login.sh agy
```

O que você vê e quanto tempo leva:

| CLI | O que aparece no terminal | Tempo aproximado |
|---|---|---|
| `claude` | Uma URL da Anthropic; abra no navegador, autorize e cole o código no terminal | 1–2 min |
| `codex` | Uma URL da OpenAI e um código de dispositivo; abra no navegador, entre e digite o código | 1–2 min |
| `agy` | Uma URL do Google (`--no-browser`); abra no navegador, entre e cole o código no terminal | 1–2 min |

Ao final, aparece apenas `== <cli>: signed in` ou `== <cli>: not signed in`
(com a lista de hosts recusados pelo proxy, se houver).

## 3. Configurar a chave da Z.AI para o `omp` (~30 s)

```sh
proof/agent-clis/login.sh omp
```

O comando pede a chave `Z.AI API key (hidden):` sem mostrar o que você digita e
grava em `${XDG_CONFIG_HOME:-$HOME/.config}/aitown/omp-gateway.env` (permissão
`0600`). Só o container do `credential-gateway` recebe essa chave; o `omp`
recebe apenas um placeholder e chama o GLM (`zai/glm-5.4`) pelo gateway.

## 4. Rodar tudo que está conectado

Um comando roda todos os CLIs que têm login ou chave, depois o takeover
(`claude -> codex`) se ambos estiverem conectados, e gera um único resumo sem
segredos:

```sh
proof/agent-clis/run.sh --real --all-signed-in
```

O arquivo para compartilhar fica em:

```sh
proof/agent-clis/results/real-summary.txt
```

Ele contém apenas resultado (`ok=true/false`), verificações que falharam,
contagem reportada pelo CLI (`num_turns`, `token_usage_updates` ou
`usage_updates`), tempo gasto, estado do gateway e hosts recusados pelo proxy.

## Cota e limites esperados

Os prompts de `session`, `message`, `cancel` e `fix` são curtos. Por padrão,
cada CLI tem limite de **10 minutos** e **25 chamadas reportadas** (o tempo é
o limite rígido, porque o Claude só informa `num_turns` ao final do turno).
Na prática, cada CLI deve gastar cerca de **10 a 15 chamadas curtas** no fluxo
completo; o `takeover` soma mais algumas chamadas curtas de `claude` e `codex`.

Para um CLI específico ou limite menor:

```sh
proof/agent-clis/run.sh --real claude -max-minutes 10 -max-calls 25
proof/agent-clis/run.sh --real agy --own-tools
```

## 5. Sair (apagar logins e chave)

```sh
proof/agent-clis/logout.sh claude
proof/agent-clis/logout.sh codex
proof/agent-clis/logout.sh agy
proof/agent-clis/logout.sh omp
```

Cada comando pede para digitar `REMOVE`. Volumes de login são apagados e, no
caso do `omp`, o arquivo `omp-gateway.env` também é removido.

## Problemas reais

| Situação | O que fazer |
|---|---|
| `not signed in` seguido de `proxy refused hosts:` | Falta um host na allowlist do CLI; envie os nomes exibidos (não contêm segredos). |
| `codex`: erro no login por código de dispositivo | Ative o login por código de dispositivo nas configurações de segurança da conta/workspace ChatGPT. |
| `omp`: `key file missing` | Rode `proof/agent-clis/login.sh omp` e informe a chave da Z.AI. |
| `run.sh --real` sai com código diferente de zero | Abra `proof/agent-clis/results/real-summary.txt` e veja `failed=[...]`. |
| `docker: command not found` | Instale/inicie o Docker e confira com `docker ps`. |
| Recomeçar do zero | `proof/agent-clis/logout.sh <cli>` e depois `proof/agent-clis/login.sh <cli>`. |
