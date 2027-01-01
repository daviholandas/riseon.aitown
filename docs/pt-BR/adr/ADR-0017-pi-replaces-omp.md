# ADR-0017 — O pi substitui o omp

**Status** Aceita.

## Contexto

A [ADR-0016](ADR-0016-agent-clis-and-coordinator.md) executa os modelos de chave de API da fábrica (Z.AI, MiniMax, Kilo) pelo `omp`. O [pi](https://github.com/earendil-works/pi) faz o mesmo trabalho: tem licença MIT, atende os mesmos provedores, tem um modo RPC documentado e MCP embutido, e é bem menor (um binário de 124 MB em vez de 394 MB; uma imagem de 330 MB em vez de 969 MB).

## Decisão

- O pi toma o lugar do `omp` em tudo: conector, imagem, gateway, ordem dos papéis, painel e linha de comando. Não há apelido.
- O conector fala o protocolo RPC do próprio pi (`pi --mode rpc`). Não há adaptador ACP. O conector ACP continua para o `agy`.
- A ordem dos papéis e os modelos padrão não mudam. A Z.AI é acessada pelo endpoint do Coding Plan, o mesmo que o Hermes usa, porque ali o pi conhece a janela de contexto e os limites de cada modelo.
- O pi não pede permissão. Ele inicia só com as ferramentas do sandbox, e uma extensão incluída na imagem bloqueia qualquer outra.
- O estado salvo com `omp` é lido como `pi`. O histórico mantém o nome do agente que fez cada execução. Uma atualização remove o que o `omp` deixou no servidor, e o operador não digita nenhuma chave de novo.

## Consequências

- O pi foi medido só com um modelo falso. A checagem com as chaves reais está pendente.
- Um resultado de ferramenta acima de 20 KB chega ao modelo sem o meio. O agente é orientado a pedir menos.
- Um modelo que o catálogo do pi não lista é recusado na Z.AI e na MiniMax até o pi ser atualizado.
