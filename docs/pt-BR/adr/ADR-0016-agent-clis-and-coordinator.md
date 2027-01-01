# ADR-0016 — Agents em CLIs coordenados pelo Hermes

> Desde a [ADR-0017](ADR-0017-pi-replaces-omp.md), o pi ocupa o lugar do `omp` nesta decisão.

**Status** Aceita. O dono aceitou a prova da [#139](https://github.com/daviholandas/riseon.aitown/issues/139) em 31/12/2026, com os limites abaixo.

## Contexto

Hoje todos os papéis rodam dentro do Hermes, uma execução curta por vez. O dono pode parar uma execução, mas não pode conversar com ela. Uma falha de provedor, uma falha do servidor e um teste que não passa parecem a mesma coisa, e quase tudo termina na estação de trabalho do dono.

O fluxo de desenvolvimento em si funciona e não muda: Backlog → Refinamento → Pronto → Em desenvolvimento → Code review → Pull request → Homologação → Concluído.

## Decisão

### O Hermes pede, a fábrica aplica

O Hermes é o Lead e o coordenador. Ele conversa com o dono pelo Telegram e pelo painel, refina itens, escreve especificações e pede para iniciar, orientar ou parar agents.

O despachante aplica os pedidos com regras fixas e sem modelo. Só ele muda etapas, exige aprovações, abre agents, sandboxes e pull requests e controla cota, limites e produção. A fábrica continua funcionando quando o Hermes está fora do ar.

### Um CLI para cada papel

| Papel | Principal | Reserva |
|---|---|---|
| Lead e coordenador | Hermes com GLM | Hermes com MiniMax |
| Engineer | Claude Code | Codex, depois `omp` |
| Reviewer, só leitura | `agy` | `omp`, depois Codex |
| Housekeeper | `omp` | Codex |

Esta é a configuração inicial. O dono a altera na tela Agentes. O Reviewer nunca usa o mesmo provedor do agent que escreveu a mudança.

Um único contrato vale para todos os CLIs: iniciar, acompanhar, enviar mensagem, cancelar e resultado final. Um conector traduz esse contrato para a interface de cada programa: ACP para `omp` e `agy`, e as interfaces estruturadas do Claude Code e do Codex.

### A fábrica decide quem age em uma falha

| Tipo | Quem age primeiro |
|---|---|
| Infraestrutura | Housekeeper |
| Provedor | Fábrica, trocando o agent |
| Task | Agent, depois o Lead |
| Decisão | Dono |

Quando um agent é substituído, a conversa não é transferida. O próximo recebe o branch com o trabalho salvo, a especificação, um resumo e o último resultado dos testes.

### O Lead orquestra, os agentes executam

Decidido pelo dono em 2027-01-01. Substitui a primeira versão desta seção, que limitava uma task a dois agentes escrevendo e dois lendo.

O Lead trabalha como um líder técnico: fixa o contrato entre as partes, divide o trabalho, inicia os agentes, acompanha, revisa o que cada um entrega, devolve ou divide de novo quando não está bom e junta o resultado. A quantidade de agentes é escolha do Lead em cada task. Uma task pequena é o mesmo fluxo com um agente.

- O dono vê o plano e o aceita junto com a aprovação da task. Mudar o plano dentro do escopo aprovado não pede nova aprovação.
- Não há número fixo de agentes. O que roda ao mesmo tempo depende da memória livre do servidor e da cota de cada CLI. As outras partes esperam em uma fila, e o painel diz por quê.
- Um agente não inicia outros agentes. Só o Lead pede, e o dispatcher aplica.
- A task tem um único orçamento de tokens, e o dono decide quando ele acaba.
- O resultado reunido passa pelas verificações normais, Code review e pull request.

### A fábrica fica com o servidor maior

O `bright` passa para o servidor de 4 vCPU e 16 GB, e o `handover` para o de 2 vCPU e 8 GB. Os nomes acompanham o papel.

## Regras de segurança

- Cada CLI roda sem modificação, isolado, só com o próprio login e com acesso ao próprio provedor. Um login nunca é copiado para outra ferramenta. O login do Claude sai do Hermes.
- Arquivos e comandos do projeto ficam no sandbox gVisor, sem credenciais. Um CLI cujas ferramentas próprias não possam ser desligadas ou confinadas não trabalha com código de projeto.
- Só o broker de sandboxes usa o `docker.sock`.
- Só o dono e o Lead mandam instruções a um agente em execução, e cada mensagem mostra o autor. O Lead fica dentro do escopo aprovado. Texto de repositório e saída de comandos nunca entram nesse canal.
- Uma mensagem ou um pedido do Hermes nunca vale como aprovação.

## Resultado da prova

| CLI | Resultado | O que foi executado |
|---|---|---|
| Claude Code 2.1.358 | Aprovado | Todas as verificações, com login real |
| `omp` 19.9.1 | Aprovado | Todas as verificações, com GLM pelo gateway de credenciais |
| Codex 0.180.0 | Aprovado com limites | Todas as verificações e a troca de agent, só com modelo falso |
| `agy` 1.6.7 | Ainda não aprovado | Não abre sessão sem login |

O dono aceitou as execuções reais do Claude Code e do `omp` como suficientes para começar a construção. Disso saem três regras:

- Uma CLI só recebe trabalho depois que a própria verificação passa no servidor, com o login real. É assim que o Codex e o `agy` entram.
- Até o `agy` passar, o `omp` é o primeiro Reviewer. O Reviewer continua sem usar o provedor do agent que escreveu a mudança.
- Um repositório hostil não alcançou nenhum login no Claude Code, no Codex e no `omp`. Esses casos viram testes automáticos da nova execução, que também os repete no gVisor: a prova rodou em Docker comum.

A troca de agent depois de um erro real de cota e o custo de uma tarefa comparado ao do runner do Hermes não foram medidos. Interfaces, medições e termos estão em [agent-clis.md](../../v2/agent-clis.md).

## Consequências

- O quadro, o despachante, os sandboxes, o gateway de credenciais e a integração com o GitHub são mantidos. O executor atual do Hermes é substituído depois que a nova execução passar nos mesmos testes.
- Os logins dos CLIs não podem ficar atrás do gateway de credenciais como as chaves de API, porque os programas originais os guardam. É um risco novo que o isolamento precisa cobrir, e a prova o testa com repositórios hostis.
- Assinaturas têm cotas, e provedores podem restringir o uso automatizado. Todo papel tem reserva, e os termos são conferidos de novo na prova.
- Há mais programas para fixar, verificar e atualizar, e mais memória em uso.
- Os produtos têm menos espaço no servidor menor e precisam de limites próprios.

## Alternativas

- **Manter tudo dentro do Hermes.** Mais simples, mas uma falha para todos os papéis e o dono não consegue conversar com o agent que está trabalhando.
- **Deixar o Hermes controlar o fluxo.** Rejeitada: um modelo errado ou manipulado poderia pular uma etapa ou uma aprovação.
- **Deixar o modelo controlar também as etapas.** Rejeitada: o Lead planeja e coordena o trabalho dentro de uma task, mas as etapas do fluxo são fixas e aplicadas por código.
- **Instalar o Orca no servidor.** O modelo dele, de um conector por CLI, é a referência aqui, mas é uma ferramenta de estação de trabalho e não oferece as aprovações e o isolamento da fábrica.

## Ordem

1. [Base estável e troca dos servidores](https://github.com/daviholandas/riseon.aitown/milestone/1)
2. [Agents em CLIs](https://github.com/daviholandas/riseon.aitown/milestone/2)
3. [Housekeeper](https://github.com/daviholandas/riseon.aitown/milestone/3)
4. [Entrega e custo](https://github.com/daviholandas/riseon.aitown/milestone/4)

Esta decisão muda a distribuição das máquinas do [ADR-0015](ADR-0015-factory-v2.md). O restante daquela decisão continua em vigor.
