# ADR-0018 — React e TypeScript no painel

**Status** Aceito.

## Contexto

O primeiro painel da fábrica usava HTML, CSS e módulos ES puros, sem etapa de build. Cada atualização recriava todo o DOM da tela atual, o que era simples quando as telas eram em maioria tabelas e cartões estáticos.

O projeto é de código aberto e está adotando uma identidade visual mais rica (**Acid Foundry**, veja `web/design/`), com animações ao vivo, navegação pensada primeiro para o celular, visualização interativa de orquestração multiagente e um manifest para instalação no celular. Redesenhar a árvore inteira reinicia animações CSS a cada atualização SSE e dificulta manter controles interativos acessíveis, tipados e reutilizáveis.

## Decisão

- O painel passa a usar **React 19**, **TypeScript** e **Vite**, com o código novo em `web/dashboard/src/`. O build gera arquivos estáticos em `web/dashboard/dist/`, servidos pelo despachante com compressão gzip (`internal/dispatch/static.go`).
- As telas migraram uma por uma, com uma ponte pequena que montava as antigas, para que a branch principal continuasse publicável. A última migrou na #170, e a ponte, as telas em DOM e a folha de estilos antiga foram removidas. `web/dashboard/js/` guarda o que não tem tela: o cliente da API, o estado, as ações, as atualizações ao vivo e os textos dos valores do servidor. Ele não monta DOM, exceto o renderizador seguro de Markdown.
- A política estrita de Content-Security-Policy do despachante não muda: sem scripts ou estilos inline, sem prop `style` em JSX, sem `dangerouslySetInnerHTML`, sem CDNs e sem URLs `data:` (`assetsInlineLimit: 0`).
- As fontes são auto-hospedadas via `@fontsource` (Space Grotesk 600/700, Plus Jakarta Sans 400/500/600 e JetBrains Mono 500/600; apenas `latin` e `latin-ext`).
- Os textos visíveis dos novos componentes ficam em `src/i18n/pt-BR.ts` atrás de um auxiliar tipado `t()`, pronto para um segundo catálogo de idioma sem adicionar biblioteca de i18n.
- O site entrega `manifest.webmanifest` e ícones PNG para instalação em tela cheia no celular. Não há service worker nem cache offline de dados da fábrica.
- O shell e o login seguem `web/design/acid-foundry-master-v2.html` (veja a regra de fidelidade em `web/design/AGENT.md`). Por decisão do dono, a navegação usa um único menu lateral alternado pelo botão hambúrguer no cabeçalho (faixa estreita de ícones quando fechado, deslocando o conteúdo quando aberto no desktop; gaveta sobreposta abaixo de 1024 px junto do dock inferior do protótipo). A tela de login não tem botão de tema e segue o tema salvo (escuro por padrão).

## Por que agora

- **Manutenção em código aberto:** componentes tipados, fronteiras de estado claras e ferramentas padrão facilitam contribuições em telas individuais.
- **Componentes reutilizáveis:** ícones, indicadores de status, cartões, diálogos e selos ao vivo podem ser compartilhados sem duplicar código de DOM.
- **Sem reiniciar animações:** o React atualiza apenas o que mudou em vez de substituir a página a cada evento.
- **Opção nativa no futuro:** componentes React e modelos tipados mantêm a porta aberta para um app móvel no futuro, se necessário.

## Custos e contenção

Sair de zero dependências para um build npm introduz riscos de cadeia de suprimentos e de build. Eles são contidos assim:

- **Superfície mínima em execução:** `react`, `react-dom` e os três pacotes `@fontsource` são as únicas dependências que chegam ao navegador. Qualquer outro pacote exige justificativa explícita no pull request.
- **Versões exatas e integridade:** todas as dependências usam versões exatas em `web/dashboard/package.json` e hashes de integridade em `web/dashboard/package-lock.json`.
- **Sem scripts de instalação:** a instalação usa `npm ci --ignore-scripts` tanto localmente (`Makefile`) quanto no estágio de build do Docker.
- **Espera antes de atualizar:** o Renovate está configurado com `rangeStrategy: "pin"` e `minimumReleaseAge: "7 days"` para `web/dashboard/package.json`.
- **Varredura de vulnerabilidades:** `scripts/validate.sh scan osv-scanner` verifica `web/dashboard/package-lock.json` junto aos lockfiles Go no CI.
- **Imagem de produção limpa:** o `Dockerfile` do despachante compila em um estágio Node fixado por digest SHA-256 (igual ao `.mise.toml` e registrado em `security/images.lock.yaml`) e copia apenas `dist/` para `/srv/dashboard`. Nenhum `node_modules`, `src/` ou ferramenta de desenvolvimento entra na imagem final.
- **Prova de CSP:** os testes em Chrome headless ouvem `securitypolicyviolation` em todas as rotas, temas e larguras e falham diante de qualquer requisição fora da origem do servidor.

## Consequências

- Quem roda `make dashboard-test` precisa do Node (versão fixada em `.mise.toml`) e do Chromium/Chrome; o Makefile executa `npm ci --ignore-scripts` apenas quando `package.json` ou `package-lock.json` mudam.
- O despachante serve arquivos com hash com cache imutável e revalida `index.html` e `manifest.webmanifest`. Formatos já comprimidos (`woff2`, `png`) nunca recebem gzip, e `/api` e `/api/v1/stream` nunca são comprimidos nem colocados em buffer.
- O bundle é maior do que os arquivos JS antigos: 571 kB bruto / 164 kB em gzip, com todas as telas. Dividi-lo por rota reduziria o código carregado no primeiro acesso, e isso ainda não foi feito.
