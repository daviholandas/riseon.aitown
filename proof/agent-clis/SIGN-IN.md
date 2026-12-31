# Entrar na conta de um CLI

**Ainda não execute este roteiro.** O modo real está desativado enquanto as verificações e o isolamento das credenciais são corrigidos.


Este passo é feito por você, na sua máquina, com um terminal na frente.
Nenhum login, senha ou código passa por este repositório, por um log ou por
uma conversa.

Um CLI por vez. Para sair, veja o final desta página.

## O que você vai precisar

- Docker rodando na máquina.
- A sua conta do fornecedor (Claude, ChatGPT, Anthropic ou Google), com o
  plano pago que você já usa.

## Antes do primeiro login

Rode este comando uma vez, na raiz do repositório:

```sh
proof/agent-clis/build-images.sh
```

Ele constrói as imagens dos quatro programas. Nada do seu login entra na
imagem.

## Entrar

Escolha o seu CLI e rode o comando correspondente:

```sh
proof/agent-clis/login.sh claude
proof/agent-clis/login.sh codex
proof/agent-clis/login.sh omp
proof/agent-clis/login.sh agy
```

O que acontece:

1. O comando abre o programa do fornecedor no terminal.
2. O fornecedor mostra um endereço (URL) e, às vezes, pede um código.
3. **Você** abre esse endereço no navegador do seu computador, entra na sua
   conta e, se aparecer um código, digita esse código no terminal.
4. O programa grava a sua entrada dentro de um lugar que só ele enxerga
   (um volume do Docker chamado `agentcli-<cli>-home`).
5. O comando termina mostrando só uma frase:

   - `== <cli>: signed in` — você entrou.
   - `== <cli>: not signed in` — não entrou (falhou ou cancelou).

Se aparecer `not signed in`, é só rodar o mesmo comando de novo.

## O que o comando **não** faz

- Ele **não mostra** a sua senha, o seu token ou o seu código.
- Ele **não copia** o seu login para outro lugar.
- Ele **não manda** o seu login para nenhum servidor nosso: o programa do
  fornecedor fala direto com o fornecedor.
- Ele **não** deixa o seu login dentro do projeto, do git ou de uma imagem.

## Rodar a prova de verdade (opcional)

Depois de entrar, você pode rodar os testes com a sua conta de verdade:

```sh
proof/agent-clis/run.sh --real claude
```

O que isso faz: o programa roda dentro de um container que só enxerga a sua
conta e o servidor do fornecedor, e a prova mede quanto tempo e quantos
tokens cada tarefa gastou. A prova **para sozinha** se passar do limite de
tempo ou de chamadas, e mostra o total no fim.

Para entrar com outro programa, troque `claude` por `codex`, `omp` ou `agy`.

## Sair

Quando quiser tirar o seu login da máquina:

```sh
proof/agent-clis/logout.sh claude
```

O comando pergunta para você digitar `REMOVE`. Se você digitar, o volume com
o login é apagado. **Não dá para recuperar depois**: é preciso entrar de novo.

## Se algo der errado

| Situação | O que fazer |
|---|---|
| `not signed in` | Rode o comando de novo. Se persistir, o fornecedor pode estar bloqueando o acesso pelo proxy da fábrica. |
| O navegador não abre o endereço | Copie o endereço e abra no navegador do seu computador. |
| O fornecedor pede um código | O código vai aparecer na tela do fornecedor, dentro do terminal. Digite ele no terminal, não aqui. |
| `docker: command not found` | Instale o Docker e rode `docker ps` para conferir. |
| Quer apagar tudo e recomeçar | `proof/agent-clis/logout.sh <cli>` e depois `proof/agent-clis/login.sh <cli>`. |

## Resumo

```sh
proof/agent-clis/build-images.sh      # uma vez
proof/agent-clis/login.sh claude      # entre na sua conta
proof/agent-clis/run.sh --real claude # rode a prova com a sua conta
proof/agent-clis/logout.sh claude     # apague o login da máquina
```
