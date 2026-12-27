[English](../../en/runbooks/secrets.md) | [Português](secrets.md)

# Runbook: Ciclo de Vida de Segredos SOPS & age

O **AI Town** segue um modelo estrito de **descriptografia somente na workstation**. Nenhuma chave privada `age`, chave mestra Vault ou arquivo de segredo em texto plano é armazenado no Git ou provisionado em qualquer VPS.

## 1. Regras Fundamentais de Segurança

- Apenas arquivos `.sops.yaml` criptografados com destinatários `age` (`$SOPS_AGE_RECIPIENTS`) podem existir no controle de versão.
- As regras em `.sops.yaml` exigem criptografia dos campos `data`, `stringData` e payloads secretos, mantendo chaves de metadados Kubernetes legíveis para verificações estruturais de GitOps.
- A descriptografia ocorre estritamente na workstation do operador (`~/.config/sops/age/keys.txt`), e os payloads em texto plano são transmitidos via SSH (`StrictHostKeyChecking=yes`) para alvos temporários em memória ou `kubectl apply -f -` (`aitown configure secrets apply`).
- A CI e a validação local impõem `sec-sops-rules` e `sec-no-plaintext-keys` via `aitown security audit --static`.

## 2. Configuração na Workstation & Higiene de Chaves

Faça backup de `~/.config/sops/age/keys.txt` em um gerenciador de senhas offline ou mídia física segura. Extraia o destinatário público para o seu ambiente antes de criptografar arquivos:

```bash
export SOPS_AGE_RECIPIENTS="$(grep '# public key:' ~/.config/sops/age/keys.txt | awk '{print $NF}')"
```

Nunca faça commit de `keys.txt` ou de qualquer chave `AGE-SECRET-KEY-*` dentro do repositório ou em imagens de container.

## 3. Importando e Rotacionando Segredos

Use o grupo de comandos `aitown configure secrets` para gerenciar perfis de segredos sem deixar artefatos em texto plano para trás:

- **Assistente guiado da 1ª onda na TUI (ou fallback CLI TTY):** abra `./bin/aitown configure` -> Hub -> **Configure Wave-1 secrets (guided wizard)** (ou execute `./bin/aitown configure secrets init --bootstrap` em um terminal interativo local) para buscar automaticamente os digests assinados de `Hub Images`, ler instruções passo a passo de como obter cada credencial, escolher **Cloudflare R2** (derivando automaticamente `s3:https://<account-id>.r2.cloudflarestorage.com/<bucket>/{hub,spoke-forgejo,spoke-k3s,spoke-woodpecker}` e gravando seu R2 Access Key ID / Secret Access Key nas variáveis `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` e `AWS_DEFAULT_REGION=auto` exigidas pelo Restic) ou um bucket S3 HTTPS genérico, e criptografar `hub-core` e os perfis da 1ª onda em memória antes de validar com `--dry-run`.
- **Importação de perfil avulso por arquivo:**
  1. Prepare o valor secreto temporário fora do repositório (ou encaminhe diretamente de um gerenciador de senhas). Os templates ficam em `secrets/examples/` (incluindo `hub-core.example.yaml`, `hermes-runtime.example.yaml` para o perfil `hub-hermes-env`, `hub-credential-gateway.example.yaml` e `spoke-argocd-repo.example.yaml` para um overlay GitOps privado; perfis do Hub escritos em YAML `stringData` são convertidos automaticamente para formato `.env` `KEY=VALUE` no streaming do `aitown configure secrets apply`). O `hub-core` vira o `.env` inteiro do Hub, então também carrega os pins não secretos das imagens do Hub (`AITOWN_IMAGE_PREFIX`, `AITOWN_REPOSITORY`, os cinco `AITOWN_*_DIGEST`, `SANDBOX_BASE_IMAGE`).
  2. Importe e criptografe no repositório SOPS (apagando o arquivo em texto claro imediatamente depois):

```bash
./bin/aitown configure secrets import-file <perfil> --source /caminho/para/plaintext.yaml
```

  3. Verifique se o arquivo criptografa apenas payloads `ENC[AES256_GCM,...]` e mantém os metadados legíveis.
  4. Transmita os segredos atualizados para os hosts Hub e Spoke ativos:

```bash
make secrets-apply
```

## 4. Rotacionando a Chave Destinatária `age`

Caso uma workstation de operador seja desativada ou comprometida:

1. Gere um novo par de chaves `age` na workstation limpa (`age-keygen`).
2. Atualize `.sops.yaml` com o novo destinatário público e remova o destinatário antigo.
3. Re-criptografe cada arquivo `*.sops.yaml` usando `sops updatekeys`.
4. Rotacione todas as credenciais subjacentes (token de API Cloudflare, segredos OAuth/agent do Forgejo/Woodpecker, senha admin do Grafana, tokens de modelo/forja do Hermes) e execute novamente `make secrets-apply`.
5. Execute `./bin/aitown smoke` e `./bin/aitown security audit --static`.

## 5. Auditoria de Emergência de Segredos

Caso suspeite de exposição acidental em texto plano na árvore de trabalho:

```bash
./bin/aitown security audit --static --repo . --json
make validate
```

Corrija ou revogue imediatamente qualquer material sinalizado antes de fazer stage ou commit das alterações.

## 6. Tokens de Forja por Papel, Escopos e Rotação

A factory age no forge com três identidades bot para que a separação de funções valha no nível da credencial, e não apenas nos prompts. Crie três usuários bot no Forgejo (nunca use uma conta humana ou admin) e emita um token de acesso por bot:

| Variável | Bot | Escopos do token | Permissão no repositório | Deve conseguir |
|---|---|---|---|---|
| `AITOWN_FORGEJO_LEAD_TOKEN` | bot do lead | `read:repository`, `read:issue`, `write:issue` (issues/labels/comentários), `read:user`, `read:organization` | Leitura | Ler repositórios, gerir issues e labels, ler commit statuses e status de CI. Nunca fazer push nem merge. |
| `AITOWN_FORGEJO_ENGINEER_TOKEN` | bot do engineer | `read:repository`, `write:repository`, `write:issue`, `read:user`, `read:organization` | Escrita, mas **fora** de qualquer whitelist de aprovação/merge e sem ser admin/owner | Fazer push de branches `feat/*` e `fix/*`, abrir PRs, comentar. Não pode fazer merge, aprovar, alterar proteção de branch nem escrever commit statuses. |
| `AITOWN_FORGEJO_REVIEWER_TOKEN` | bot do reviewer | `read:repository`, `write:issue` (somente comentários), `read:user`, `read:organization` | Leitura (adicione como colaborador com Leitura) | Ler código e PRs e postar comentários de revisão. Não pode fazer push. |
| `AITOWN_WOODPECKER_TOKEN` | usuário de leitura da CI | Token pessoal do Woodpecker de um usuário somente leitura | Leitura | Fica só no gateway de credenciais (perfil `hub-credential-gateway`); o plugin no Hermes lê o status de CI pela rota `woodpecker` do gateway (só `GET`/`HEAD`). Nunca repassado a um sandbox. |
| `AITOWN_OBSERVER_TOKEN` | `kube` → API K3s pela Tailnet (bearer, caminhos exatos de listagem somente leitura) | `AITOWN_OBSERVER_URL=…/kube`; sem token ou kubeconfig |
| `AITOWN_OBSERVER_CA` | CA PEM em base64 exclusiva do upstream `kube`; verificação TLS permanece habilitada | Nada |
| `AITOWN_VM_READ_TOKEN` | `victoriametrics` → vmauth interno (somente `GET /api/v1/query`) | `AITOWN_VICTORIAMETRICS_URL=…/victoriametrics`; sem token |

Adaptador GitHub (opcional): `AITOWN_GITHUB_LEAD_TOKEN`, `AITOWN_GITHUB_ENGINEER_TOKEN`, `AITOWN_GITHUB_REVIEWER_TOKEN`, tokens fine-grained ou de App restritos aos repositórios-alvo com `Contents: read` (engineer: `read and write`), `Pull requests: write` (engineer) / `read` (lead, reviewer), `Issues: read and write`, `Checks`/`Commit statuses: read`; nunca `Administration`.

Regras:

1. **Provisionamento automatizado da 2ª onda (recomendado):** com o Forgejo ativo, abra `./bin/aitown configure` -> Spoke -> **Provision Forgejo bots & Wave-2 secrets** (ou execute `./bin/aitown configure secrets bootstrap-forgejo` no seu TTY local, com `--via-ssh-port-forward` se necessário antes do DNS da Tailnet). Ele usa as credenciais admin de `spoke-forgejo` em memória para criar os quatro usuários/tokens bot segregados (`lead-bot`, `engineer-bot`, `reviewer-bot`, `renovate-bot`) mais a organização privada `riseon` de importação, seu bot dedicado e suas equipes por papel (`factory-readers`, `factory-engineers`, `factory-renovate`), cria o app OAuth2 do Woodpecker, coleta `RENOVATE_GITHUB_COM_TOKEN` (somente leitura de release notes públicas) e criptografa `hub-hermes-env`, `spoke-woodpecker` e `spoke-renovate`. Para configuração manual, coloque os tokens de forge em `secrets/hub-hermes.sops.yaml` (perfil `hub-hermes-env`, modelo: `secrets/examples/hermes-runtime.example.yaml`) e o token do Woodpecker em `secrets/hub-credential-gateway.sops.yaml` (seção 7), e aplique com `aitown configure secrets apply --target hub`. O `AITOWN_FORGEJO_TOKEN` compartilhado legado é um fallback obsoleto, só do plugin (emite aviso e nunca é repassado aos sandboxes); apague-o após a migração.

   **Credenciais do Renovate.** O CronJob do Renovate no Spoke usa apenas `RENOVATE_TOKEN` (o `renovate-bot` do Forgejo) e um `RENOVATE_GITHUB_COM_TOKEN` somente leitura (release notes e consulta de versões). O próprio `riseon.aitown` é gerido pelo GitHub App Mend Renovate, então nenhum PAT do GitHub com escrita é armazenado no Spoke ([runbook de upgrades](upgrades.md#6-atualizações-de-dependências-e-freshness)).

   **Uma nova execução rotaciona tokens inválidos.** Quando `hub-hermes-env` ou `spoke-renovate` já existe, o `bootstrap-forgejo` testa cada token bot armazenado em `GET /api/v1/user` e `GET /api/v1/orgs/riseon/repos`, e o token importador armazenado também em `POST /api/v1/repos/migrate` e `POST /api/v1/orgs/riseon/repos` com um corpo incompleto (verificações de escopo que não criam nada), de modo que um token emitido antes do import de snapshot é rotacionado. Um token vazio, ou um 401/403 (revogado ou sem escopos), faz o comando redefinir a senha do bot, emitir um novo token com escopos e recriptografar o perfil; tokens válidos não são alterados e uma configuração totalmente válida retorna `already_configured`. Depois de uma rotação, aplique o perfil alterado (`aitown configure secrets apply --target hub`, ou `--target spoke` para `spoke-renovate`).
2. Faça o harden de cada repositório-alvo na workstation com um token admin, listando os humanos que podem aprovar e fazer merge e as contas bot que nunca devem fazê-lo:
   `aitown repo harden <owner>/<repo> --url https://forge.example.com --approvals-whitelist-users maintainer-a --merge-whitelist-users maintainer-a --agent-bots lead-bot,engineer-bot,reviewer-bot --checks verify [--require-signed-commits]`
3. O provider de sandbox repassa o token do engineer ou do reviewer como `AITOWN_FORGE_TOKEN` (e `GITHUB_TOKEN` no GitHub) somente dentro do sandbox daquele papel; os sandboxes alcançam o Forgejo por `allowed_tailnet_hosts` em `hub/sandbox/egress-allowlist.yaml`.
4. **Rotação:** rotacione cada token de forma independente (no mínimo a cada 90 dias e imediatamente após suspeita de incidente de prompt injection): crie o novo token na conta bot, atualize o arquivo SOPS, `aitown configure secrets apply --target hub`, reinicie o Hermes (`docker compose up -d hermes`), valide com `aitown status --strict` e então revogue o token antigo no Forgejo. Sandboxes efêmeros adotam o novo valor no próximo exec.
5. **Verificação:** o token do engineer deve receber `403` em `POST /repos/<owner>/<repo>/pulls/<n>/merge` e em `/branch_protections`; o token do reviewer deve receber `403` em `git push`; o token do Lead deve receber `403` em qualquer escrita de conteúdo.

Limitação conhecida e próximo passo: um único container do Hermes ainda carrega os três tokens de papel no ambiente (o plugin precisa do token do papel atuante em processo). Tokens de capacidade curtos, por sandbox, emitidos pelo broker removeriam isso (fase 2 do [ADR-0010](../adr/ADR-0010-credential-gateway-hermes-egress.md)); até lá, o sandbox, as guardas e a allowlist de egress do Hermes mantêm os tokens longe da execução controlada pelo modelo e de hosts arbitrários.

## 7. Gateway de Credenciais do Hub (credenciais de LLM, Telegram, Woodpecker e Firecrawl)

As chaves de API de LLM, o token do bot do Telegram, o token do Woodpecker e a chave do Firecrawl nunca entram no container do Hermes ([ADR-0010](../adr/ADR-0010-credential-gateway-hermes-egress.md), [ADR-0011](../adr/ADR-0011-web-research-provenance.md)). Elas pertencem ao perfil `hub-credential-gateway` (`…` abaixo é o endereço do gateway, `http://aitown-credential-gateway:8080`):

| Variável | Rota do gateway | O Hermes recebe |
|---|---|---|
| `ANTHROPIC_API_KEY` | `anthropic` → `https://api.anthropic.com` (`x-api-key`) | `ANTHROPIC_API_KEY=aitown-credential-gateway`, `ANTHROPIC_BASE_URL=…/anthropic` |
| `OPENAI_API_KEY` | `openai` → `https://api.openai.com` (bearer) | placeholder + `OPENAI_BASE_URL=…/openai/v1` |
| `KILOCODE_API_KEY` | `kilocode` → `https://api.kilo.ai/api/gateway` (bearer) | placeholder + `KILOCODE_BASE_URL=…/kilocode` |
| `MINIMAX_API_KEY` | `minimax` → `https://api.minimax.io/anthropic` (bearer, `strip_betas`) | placeholder + `MINIMAX_BASE_URL=…/minimax/anthropic` |
| `ZAI_API_KEY` | `zai` → `https://api.z.ai` (bearer, Z.AI Coding Plan) | placeholder + `GLM_API_KEY` + `GLM_BASE_URL=…/zai/api/coding/paas/v4` |
| `GOOGLE_API_KEY` | `google` → `https://generativelanguage.googleapis.com` (`x-goog-api-key`) | placeholders `GOOGLE_API_KEY`/`GEMINI_API_KEY` + `GEMINI_BASE_URL=…/google` |
| `TELEGRAM_BOT_TOKEN` | `telegram` → `https://api.telegram.org` (token no caminho `/bot<token>/`) | `TELEGRAM_BOT_TOKEN=0:aitown-credential-gateway`; o instalador define `platforms.telegram.extra.base_url` |
| `AITOWN_WOODPECKER_TOKEN` | `woodpecker` → `AITOWN_WOODPECKER_URL` na Tailnet (bearer, `GET`/`HEAD`) | `AITOWN_WOODPECKER_URL=…/woodpecker` (sem token) |
| `FIRECRAWL_API_KEY` | `firecrawl` → `https://api.firecrawl.dev` (bearer; `/v2/search` e `/v2/scrape` com proveniência de URL) | placeholder + `FIRECRAWL_API_URL` apontando para o alias `aitown-firecrawl` do gateway (porta 8080, sem caminho) |

1. Preencha `secrets/examples/hub-credential-gateway.example.yaml` fora do repositório com as chaves que você usa (todas opcionais; deixe `ANTHROPIC_API_KEY`, `GOOGLE_API_KEY` e `OPENAI_API_KEY` vazias ao usar suas assinaturas diretas Claude Pro/Max, Google AI Ultra e ChatGPT/Codex) e importe: `./bin/aitown configure secrets import-file hub-credential-gateway --source /caminho/para/texto-claro.yaml`.
2. `aitown configure secrets apply --target hub` envia os valores reais para `/opt/aitown/hub/credential-gateway/.env` e deriva `/opt/aitown/hub/hermes/credential-gateway.env` (placeholders e URLs base das chaves presentes). Uma chave sem rota no gateway é recusada antes de qualquer escrita. `--dry-run` lista os dois destinos.
3. Reinicie os dois containers: `docker compose -f hub/compose.yaml up -d credential-gateway hermes`. O gateway registra as rotas que habilitou (só os nomes).
4. **Verifique:** `docker exec aitown-hermes env | grep -E '_API_KEY|_TOKEN'` mostra só placeholders; `docker logs aitown-credential-gateway` mostra uma linha JSON por requisição, com `status` e sem credencial. No Firecrawl, uma busca registra `recorded N result urls` e uma página recusada registra `provenance denied: <host>`. `recorded 0 result urls` depois de buscas bem-sucedidas, ou `request field ... not allowed`, significa que o SDK ou a API do Firecrawl mudou de formato: ajuste `result_arrays` ou `request_fields` em `hub/credential-gateway/routes.yaml` (nunca acrescente `actions`, `headers`, `webhook` nem `scrapeOptions`).
5. **Rotação:** troque o valor no arquivo SOPS, aplique de novo e reinicie só o `credential-gateway`; o Hermes não é afetado. Depois revogue a chave antiga no provedor.

Assinaturas OAuth (`openai-codex`, `claude-subscription-directsdk`, `google-ai-ultra` e `nous`) são logadas dentro do Hermes (`claude auth login` ou `hermes auth add <provedor>`) e renovadas pelo próprio Hermes, então não são credenciais do gateway; os tokens delas ficam no volume `hermes-home` (`/var/lib/aitown/hermes-home/claude` para o Claude) e só alcançam os próprios hosts na allowlist (`hub/hermes/egress-allowlist.yaml`).

### Ativação automática de repositório no Woodpecker (opcional)

Duas chaves do perfil `hub-credential-gateway` (`secrets/hub-credential-gateway.sops.yaml`) habilitam a rota `woodpecker-activate` ([ADR-0010](../adr/ADR-0010-credential-gateway-hermes-egress.md)). O par é tudo ou nada: defina as duas ou nenhuma.

| Variável | Rota do gateway | O Hermes recebe |
|---|---|---|
| `AITOWN_WOODPECKER_ADMIN_TOKEN` | `woodpecker-activate` (`POST /woodpecker-activate/activate`) | `AITOWN_WOODPECKER_ACTIVATE_GATEWAY_URL=…/woodpecker-activate` (sem token) |
| `AITOWN_WOODPECKER_ACTIVATE_ORG` | A única organização cujos repositórios a rota pode ativar | Nada |

Depois de configurar o par, aplique de novo os segredos do Hub (`aitown configure secrets apply --target hub`) e recrie os dois containers: `docker compose -f hub/compose.yaml up -d --force-recreate credential-gateway hermes`. Sem o par, as migrações continuam funcionando e o repositório é ativado manualmente no Woodpecker.

### Credenciais de observação da Factory

Após sincronizar o RBAC do Spoke e criar os perfis `hub-credential-gateway` e `spoke-vmauth`, execute `./bin/aitown configure secrets bootstrap-observer --json`. O comando solicita um token de ServiceAccount de um ano por SSH verificado, lê a CA K3s e reutiliza ou adiciona um token distinto do usuário `hub-reader`, limitado a consultas. Somente arquivos SOPS criptografados são gravados; outras chaves e o escritor de métricas são preservados. O relatório mostra a expiração real, que pode ser encurtada pela API. Reexecute antes dela ou após reprovisionar o Spoke.

Publique uma imagem assinada do credential-gateway com suporte a `ca_env` e `query_params` junto das rotas atualizadas. O binário antigo rejeita esses campos. Aplique o perfil do Spoke e reinicie `monitoring/vmauth-ingest`; publique a HTTPRoute interna de consulta por GitOps. Depois sincronize o Hub, aplique seu perfil e recrie `credential-gateway` e Hermes com a imagem assinada correspondente. As abas Monitor e Entrega não exigem kubeconfig ou `kubectl` no Hermes.

### Importação de repositório privado do GitHub

Conecte um GitHub App uma vez e gerencie o acesso aos repositórios na instalação do App no GitHub. Os agentes da Factory, a aba Integrações e o seletor de migração compartilham o catálogo da instalação. Não existe uma segunda lista de autorização no aitown nem a opção de configuração `--github-repo`.

1. Crie um GitHub App dedicado com `Contents: read` e o implícito `Metadata: read`, sem permissões de escrita, workflows, administração ou organização. Desative webhooks; não é necessário callback público. Instale na conta da origem usando **Only select repositories**. Guarde a chave RSA PEM fora do repositório.
2. Na workstation, execute a conexão guiada:

   ```bash
   ./bin/aitown configure integrations github
   ```

   O assistente pede o App ID e o caminho local do PEM, valida o App, descobre as instalações e permite escolher a conta. Você não digita installation ID nem lista de repositórios. Ele criptografa a identidade/chave em SOPS e informa que a aplicação no Hub está pendente; não aplica segredos nem migra repositórios. Consulte `--help` para o caminho não interativo com `--json`.
   Para automação, use o equivalente não interativo (quando somente uma instalação for elegível):

   ```bash
   ./bin/aitown configure integrations github \
     --app-id APP_ID --private-key-file /secure/path/app.pem --json
   ```

   Se várias contas forem elegíveis, acrescente `--installation-account ACCOUNT`. Nenhum nome de repositório é necessário.

3. Entregue juntos a imagem assinada correspondente do gateway e o `routes.yaml`, aplique o perfil do Hub com `aitown configure secrets apply --target hub` e recrie o gateway e o Hermes. O binário anterior rejeita o novo esquema de rotas. O Hermes recebe somente `AITOWN_FORGEJO_IMPORT_GATEWAY_URL` para essa conexão.

A aba **Integrações** mostra o App, a conta conectada, o estado, os repositórios disponíveis e a última atualização. **Atualizar** recarrega o catálogo; **Gerenciar acesso no GitHub** abre as configurações da instalação. Adicionar ou remover repositórios selecionados no GitHub não exige alterar o aitown nem reiniciar containers. Esta primeira versão conecta uma instalação do App.

Em **Fluxo & Sandboxes**, escolha **GitHub privado**, busque o repositório e execute a migração explicitamente. O Lead pode usar `factory_github_integration(refresh=true)` para descobrir as mesmas origens e `factory_migrate_repository(source_url, source_auth='github')` para importar. A migração pública por HTTPS continua igual. A migração não cria card no Kanban nem inicia onboarding.

O gateway usa um token de descoberta somente de metadados para paginar o catálogo da instalação e verifica a autorização atual antes de cada migração, inclusive quando existe token de clone em cache. Indisponibilidade do GitHub, acesso removido, instalação suspensa ou permissões insuficientes bloqueiam a operação antes do Forgejo. Ele emite um token limitado ao repositório escolhido com `contents: read`, nunca devolve credenciais ao chamador e fixa um destino privado, sem espelhamento, na organização de importação. Repositórios de infraestrutura/governança continuam bloqueados pela política da plataforma mesmo quando selecionados no GitHub.

SOPS guarda `AITOWN_IMPORT_GITHUB_APP_ID`, `AITOWN_IMPORT_GITHUB_INSTALLATION_ID` e `AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY` (PEM em base64); a organização/token importador existentes do Forgejo vêm de `hub-hermes-env`. Os nomes dos repositórios são descobertos em execução. Reconectar remove os campos antigos de PAT e lista de repositórios de `data` e `stringData`. Reprovisionar restaura a conexão e reconstrói o catálogo sem recriar o App.

A chave do App continua sendo segredo de longa duração; rotacione pelo assistente na workstation, aplique e recrie o gateway, depois revogue a chave antiga no GitHub. Suspenda ou desinstale a instalação do App para bloquear o acesso no GitHub. Nem o navegador nem os containers Hermes/workers recebem a chave do App ou tokens de origem. O Hermes mantém seu token importador existente do Forgejo para metadados e proteção.

**Importação por snapshot (sem histórico).** A mesma rota do gateway expõe `POST /api/v1/repos/snapshot`, que o Hermes chama sem nenhum cabeçalho de credencial e apenas com `clone_addr`, `repo_name`, `ref`, `private` e `mirror`. O gateway resolve `ref` para um SHA de commit fixo com o GitHub App, captura essa revisão e cria um repositório novo na organização de importação com um único commit inicial sem pais em `main`; registra a URL de origem, o commit de origem e a ref na mensagem do commit e na descrição do repositório, e nunca apaga nada. O Hermes não guarda nenhum segredo novo nem adiciona variável de ambiente nova: `AITOWN_FORGEJO_IMPORT_GATEWAY_URL` continua precisando ser exatamente a rota de importação do Hub, e o token importador existente é usado apenas para inspeção somente leitura, proteção de branch e verificação de acesso por papel. Ponteiros Git LFS ou submódulos na revisão interrompem a importação com um diagnóstico; nunca se escreve em um destino existente — um que já contém exatamente este snapshot é retomado e reportado como está, qualquer outro é recusado com o seu estado — e apagá-lo ou substituí-lo exige uma autorização explícita e separada do operador.

Um destino existente vazio permanece bloqueado para recuperação separada; reconectar o App nunca o exclui, recria ou preenche implicitamente. O onboarding é uma ação separada após verificação, e os merges continuam sendo decisões humanas.

## Perfil Opcional do Housekeeper no Hub (`hub-housekeeper`)

O Housekeeper endurecido no Hub ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) usa o perfil opcional `hub-housekeeper` (`secrets/hub-housekeeper.sops.yaml`, modelo: `secrets/examples/hub-housekeeper.example.yaml`), transmitido para `/opt/aitown/hub/housekeeper/.env` (`0600 root:root`) e lido estritamente via systemd `LoadCredential` dentro de `aitown-housekeeper-bot.service`. Configure e implante com `./bin/aitown housekeeper setup --apply`. O token do bot do Telegram nunca é repassado para subprocessos `omp` ou `git`.

## Credencial Opcional do Spoke para as Ações Fixas do Housekeeper (`hub-housekeeper-spoke-ops`)

Depois que o Spoke sincronizar `spoke/policies/rbac-housekeeper-ops.yaml`, execute `./bin/aitown configure secrets bootstrap-housekeeper-ops --json` e em seguida `./bin/aitown configure secrets apply --target hub`. O bootstrap emite um token de um ano de `monitoring/housekeeper-ops` por SSH verificado, lê a CA K3s e criptografa `SPOKE_OPS_TOKEN` e `SPOKE_OPS_CA` em `secrets/hub-housekeeper-spoke-ops.sops.yaml` (modelo: `secrets/examples/hub-housekeeper-spoke-ops.example.yaml`). O arquivo é transmitido para `/opt/aitown/hub/housekeeper/spoke-ops.env` (`0600 root:root`) e lido apenas pelo `aitown-hk-ops`: a unit do bot não o carrega, e `aitown-hk`, `omp`, Hermes e o credential gateway não conseguem lê-lo. Reexecute antes da expiração informada (a API pode encurtá-la) ou após reprovisionar o Spoke.

## Documentação Relacionada

- [Modelo de Segurança](../security-model.md)
- [Referência da CLI](../cli-reference.md)
- [Runbook de Recuperação](recovery.md)
