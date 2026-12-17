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
| `AITOWN_FORGEJO_LEAD_TOKEN` | bot do lead | `read:repository`, `read:issue`, `write:issue` (issues/labels/comentários), `read:user` | Leitura | Ler repositórios, gerir issues e labels, ler commit statuses e status de CI. Nunca fazer push nem merge. |
| `AITOWN_FORGEJO_ENGINEER_TOKEN` | bot do engineer | `read:repository`, `write:repository`, `write:issue` | Escrita, mas **fora** de qualquer whitelist de aprovação/merge e sem ser admin/owner | Fazer push de branches `feat/*` e `fix/*`, abrir PRs, comentar. Não pode fazer merge, aprovar, alterar proteção de branch nem escrever commit statuses. |
| `AITOWN_FORGEJO_REVIEWER_TOKEN` | bot do reviewer | `read:repository`, `write:issue` (somente comentários) | Leitura (adicione como colaborador com Leitura) | Ler código e PRs e postar comentários de revisão. Não pode fazer push. |
| `AITOWN_WOODPECKER_TOKEN` | usuário de leitura da CI | Token pessoal do Woodpecker de um usuário somente leitura | Leitura | Fica só no gateway de credenciais (perfil `hub-credential-gateway`); o plugin no Hermes lê o status de CI pela rota `woodpecker` do gateway (só `GET`/`HEAD`). Nunca repassado a um sandbox. |
| `AITOWN_OBSERVER_TOKEN` | `kube` → API K3s pela Tailnet (bearer, caminhos exatos de listagem somente leitura) | `AITOWN_OBSERVER_URL=…/kube`; sem token ou kubeconfig |
| `AITOWN_OBSERVER_CA` | CA PEM em base64 exclusiva do upstream `kube`; verificação TLS permanece habilitada | Nada |
| `AITOWN_VM_READ_TOKEN` | `victoriametrics` → vmauth interno (somente `GET /api/v1/query`) | `AITOWN_VICTORIAMETRICS_URL=…/victoriametrics`; sem token |

Adaptador GitHub (opcional): `AITOWN_GITHUB_LEAD_TOKEN`, `AITOWN_GITHUB_ENGINEER_TOKEN`, `AITOWN_GITHUB_REVIEWER_TOKEN`, tokens fine-grained ou de App restritos aos repositórios-alvo com `Contents: read` (engineer: `read and write`), `Pull requests: write` (engineer) / `read` (lead, reviewer), `Issues: read and write`, `Checks`/`Commit statuses: read`; nunca `Administration`.

Regras:

1. **Provisionamento automatizado da 2ª onda (recomendado):** com o Forgejo ativo, abra `./bin/aitown configure` -> Spoke -> **Provision Forgejo bots & Wave-2 secrets** (ou execute `./bin/aitown configure secrets bootstrap-forgejo` no seu TTY local, com `--via-ssh-port-forward` se necessário antes do DNS da Tailnet). Ele usa as credenciais admin de `spoke-forgejo` em memória para criar os quatro usuários/tokens bot segregados (`lead-bot`, `engineer-bot`, `reviewer-bot`, `renovate-bot`) mais a organização privada `riseon` de importação e seu bot dedicado, cria o app OAuth2 do Woodpecker, coleta `RENOVATE_GITHUB_COM_TOKEN` (somente leitura de release notes públicas) e criptografa `hub-hermes-env`, `spoke-woodpecker` e `spoke-renovate`. Para configuração manual, coloque os tokens de forge em `secrets/hub-hermes.sops.yaml` (perfil `hub-hermes-env`, modelo: `secrets/examples/hermes-runtime.example.yaml`) e o token do Woodpecker em `secrets/hub-credential-gateway.sops.yaml` (seção 7), e aplique com `aitown configure secrets apply --target hub`. O `AITOWN_FORGEJO_TOKEN` compartilhado legado é um fallback obsoleto, só do plugin (emite aviso e nunca é repassado aos sandboxes); apague-o após a migração.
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

### Credenciais de observação da Factory

Após sincronizar o RBAC do Spoke e criar os perfis `hub-credential-gateway` e `spoke-vmauth`, execute `./bin/aitown configure secrets bootstrap-observer --json`. O comando solicita um token de ServiceAccount de um ano por SSH verificado, lê a CA K3s e reutiliza ou adiciona um token distinto do usuário `hub-reader`, limitado a consultas. Somente arquivos SOPS criptografados são gravados; outras chaves e o escritor de métricas são preservados. O relatório mostra a expiração real, que pode ser encurtada pela API. Reexecute antes dela ou após reprovisionar o Spoke.

Publique uma imagem assinada do credential-gateway com suporte a `ca_env` e `query_params` junto das rotas atualizadas. O binário antigo rejeita esses campos. Aplique o perfil do Spoke e reinicie `monitoring/vmauth-ingest`; publique a HTTPRoute interna de consulta por GitOps. Depois sincronize o Hub, aplique seu perfil e recrie `credential-gateway` e Hermes com a imagem assinada correspondente. As abas Monitor e Entrega não exigem kubeconfig ou `kubectl` no Hermes.

### Importação de repositório privado do GitHub

Origens privadas do GitHub são opcionais e aprovadas por repositório. Elas se autenticam por um **GitHub App** dedicado, não por um PAT. O Hermes e os workers nunca guardam a credencial de origem; a rota `forgejo-import` do gateway guarda a chave do App e emite tokens de instalação de curta duração ([ADR-0010](../adr/ADR-0010-credential-gateway-hermes-egress.md)). O operador não migra repositórios manualmente.

1. **Crie e instale o App manualmente no GitHub** (nenhuma interface ou CLI registra ou lista Apps): permissões de repositório `Contents: read` mais o obrigatório `Metadata: read`, nada além disso (sem escrita, `Workflows` ou `Administration`), webhook desativado (não é preciso endpoint público), instalado em **Only select repositories** apenas com os aprovados. Gere uma chave privada e anote o App ID e o installation ID. Guarde o `.pem` em local privado, nunca no chat do agente, na interface, em linha de comando ou no Git.
2. Execute, com o PEM na stdin:

   ```bash
   ./bin/aitown configure secrets bootstrap-import \
     --github-app-id APP_ID --github-installation-id INSTALLATION_ID \
     --github-repo example-owner/example-private-repo \
     --private-key-stdin --json < /secure/path/app.pem
   ```

   `--github-repo` é repetível (somente `owner/repo` exato). O comando grava `AITOWN_IMPORT_GITHUB_APP_ID`, `AITOWN_IMPORT_GITHUB_INSTALLATION_ID`, `AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY` (PEM em base64) e `AITOWN_IMPORT_GITHUB_REPOSITORIES` (nomes exatos) em `hub-credential-gateway` e copia `AITOWN_FORGEJO_IMPORT_ORG` e o token importador `AITOWN_FORGEJO_IMPORT_TOKEN` de `hub-hermes-env`. Exige a organização de importação criada por `bootstrap-forgejo`, não contata nada e informa `migration_performed: false`. Não preencha essas chaves manualmente nem as deixe parcialmente configuradas.
3. `aitown configure secrets apply --target hub`, publique a nova imagem assinada correspondente do `credential-gateway` junto com seu `routes.yaml` e recrie o `credential-gateway` e o Hermes. Um binário antigo rejeita os novos campos da rota. O Hermes recebe somente `AITOWN_FORGEJO_IMPORT_GATEWAY_URL=…/forgejo-import`.
4. **Verifique:** `docker exec aitown-hermes env | grep -i github` não mostra chave do App nem token de origem. Um agente da Factory importa com `/factory migrate https://github.com/example-owner/example-private-repo --github-private`; qualquer outra origem é recusada. O `bootstrap-import` recusa nomes de repositórios de infraestrutura e governança.
5. **Rotação ou mudança da lista aprovada:** os tokens de instalação são por repositório, pedem apenas `contents: read` e `metadata: read` e são renovados pelo gateway antes da expiração de uma hora; não há nada a rotacionar neles. A **chave privada do App continua sendo um segredo de longa duração**: gere uma nova chave nas configurações do App, repita o passo 2 com o novo PEM e a lista completa de repositórios aprovados (cada execução substitui a configuração armazenada), aplique, recrie o gateway e só então exclua a chave antiga no GitHub. Para bloquear o acesso, suspenda ou desinstale a instalação do App no GitHub. Não dependa apenas da exclusão da chave de assinatura para revogar tokens já emitidos.

Reprovisionar o Hub restaura o mesmo perfil criptografado e a mesma chave, então a identidade do App não muda e permanece fora da VPS.

Um destino existente vazio ou parcial nunca é excluído nem recriado por esse fluxo. A recuperação é uma decisão separada do operador ([recuperação de migração parcial](../software-factory.md#recuperar-uma-migração-parcial)).

## Documentação Relacionada

- [Modelo de Segurança](../security-model.md)
- [Referência da CLI](../cli-reference.md)
- [Runbook de Recuperação](recovery.md)
