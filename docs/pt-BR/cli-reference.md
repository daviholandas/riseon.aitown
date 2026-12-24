[English](../en/cli-reference.md) | [Português](cli-reference.md)

# Referência da CLI

Execute `aitown configure` na workstation para abrir a TUI guiada ([ADR-0012](adr/ADR-0012-guided-setup-tui.md)). As opções globais incluem `--config <caminho>` para o `config.yaml` local, `--repo <diretório>` para o checkout e `--json` para resultados estruturados. Consulte o [bootstrap](runbooks/bootstrap.md) para a sequência operacional.

## Implantação em VPS existentes

Use um checkout limpo, identidades SSH verificadas e uma URL HTTPS privada do GitOps sem credenciais. Forneça `CLOUDFLARE_API_TOKEN` pelo ambiente da workstation para DNS gerenciado. Os agentes devem aguardar a aprovação do operador para cada plano. Use o SHA-256 completo com 64 caracteres hexadecimais em minúsculas.

| Comando | Objetivo |
|---|---|
| `aitown release next [--gitops-repo URL] [--cloudflared] --json` | Máquina de estados universal multi-agente: inspeciona pré-requisitos locais, segredos, estado do deploy e evidências de restore drill, retornando o próximo passo único e o `actor` (`agent`, `operator_terminal` ou `human_approval`). `--cloudflared` exige o perfil do túnel e inclui a flag nos comandos emitidos `gitops publish` e `secrets init`. |
| `aitown gitops publish --repo-url URL [--create-private] [--domain D] [--internal-domain ID] [--branch main] [--cloudflared[=false]] [--dry-run] --json` | Renderiza os manifestos do Spoke em diretório temporário fora do repositório, cria o repositório privado no GitHub se solicitado, envia o overlay e salva a URL sem credenciais em `setup-state.yaml`. `--cloudflared` liga o Cloudflare Tunnel; sem a flag, mantém a configuração do overlay publicado (desligado em um overlay novo). O relatório JSON traz `cloudflared` (uma simulação sem a flag informa `false`). |
| `aitown configure secrets init [--bootstrap] [--cloudflared] [--digests-run ID] [--gitops-repo URL] [--age RECIP]` | Assistente local mascarado restrito a TTY real: busca os digests assinados de `Hub Images`, deriva os prefixos S3 Restic a partir de um único bucket, criptografa `hub-core` e a 1ª onda em memória e valida com `--dry-run`. |
| `aitown configure secrets prepare --json` | Mostra os dados pendentes para os perfis criptografados além de `hub-core`. |
| `aitown configure secrets prepare --stdin [--bootstrap] --json` | Lê pela entrada padrão um objeto JSON privado com os pares de chave e valor de cada perfil. O bootstrap pode adiar os três perfis dependentes do Forgejo descritos abaixo. |
| `aitown configure secrets bootstrap-forgejo [--wait 10m] [--forge-url URL] [--via-ssh-port-forward] [--age RECIP]` | Autentica no Forgejo usando `spoke-forgejo` em memória, cria os 4 bots segregados + tokens e o app OAuth2 do Woodpecker via API, pede uma vez em TTY `RENOVATE_GITHUB_COM_TOKEN` e criptografa a 2ª onda em SOPS. |
| `aitown configure secrets bootstrap-observer --json` | Emite um token limitado de observador do Spoke, copia a CA K3s e reconcilia o leitor de métricas nos perfis criptografados existentes. Reexecute após reconstruir o Spoke ou antes da expiração informada. Preserva as outras credenciais; não aplica alterações. |
| `aitown configure secrets bootstrap-housekeeper-ops [--age] --json` | Emite o token de privilégio mínimo `housekeeper-ops` do Spoke, copia a CA K3s e criptografa ambos no perfil opcional `hub-housekeeper-spoke-ops`. Reexecute para rotacionar; não aplica alterações. |
| `aitown configure integrations github [--json]` | Guia App ID / PEM local, valida o GitHub e descobre/seleciona uma instalação, depois persiste a conexão em SOPS. A autorização dos repositórios vem somente do GitHub. Não migra, publica nem aplica segredos automaticamente. |
| `aitown configure plan [--gitops-repo URL] --json` | Revisa alvos, revisão, DNS e ações de configuração antes da aplicação (usa `gitops_repo` salvo em `setup-state.yaml` como padrão). |
| `aitown configure apply [--gitops-repo URL] --approve-plan HASH --json` | Aplica o plano aprovado nos dois servidores. O SSH público exige aprovação independente para ser fechado. |
| `aitown configure resume [--gitops-repo URL] --approve-plan HASH --json` | Reconcilia após uma interrupção usando um plano recém-revisado. |
| `aitown configure verify --json` | Verifica invariantes do repositório, segurança em execução e integridade dos serviços nos dois nós. |
| `aitown security audit --static --json` | Verifica invariantes do repositório localmente. |
| `aitown security audit --full [--prove-worker] --json` | Inclui verificações por SSH em tempo real no Hub e no Spoke (reconhece prova recente gravada de worker quando ocioso; passe `--prove-worker` para iniciar e verificar um sandbox gVisor descartável). |
| `aitown security lockdown-ssh --target all --dry-run --json` | Inspeciona cada `/etc/aitown-nftables-tailnet.conf` preparado pela Tailnet e devolve um hash de aprovação separado. |
| `aitown security lockdown-ssh --target all --approve-plan HASH --json` | Aplica o segundo plano um nó por vez e verifica nova sessão SSH privada com sudo sob temporizador de reversão de 120 segundos. |
| `aitown release drill [--target hub\|spoke\|all] [--skip-backup] --json` | Dispara backups iniciais em Hub/Spoke e executa restore drills não destrutivos de SQLite por SSH fixado, registrando os timestamps em `setup-state.yaml`. |
| `aitown release check --json` | Exige verificação aprovada, zero avisos na auditoria e bloqueio de SSH ativo e persistente. Uma verificação aprovada registra o fechamento do SSH como concluído em `setup-state.yaml`. CI, testes ponta a ponta e restauração de backups permanecem requisitos separados. |

A implantação completa exige todos os perfis criptografados de `configure secrets list` exceto `spoke-cloudflared` quando não há túnel. Na primeira inicialização, `--bootstrap` permite adiar `hub-hermes-env`, `spoke-woodpecker` e `spoke-renovate`. Credenciais pendentes bloqueiam a release. Forneça-as após a disponibilidade do Forgejo, gere novo plano e obtenha aprovação para o novo hash.

## Comandos individuais de preparação e recuperação

| Comando | Descrição |
|---|---|
| `aitown configure config show` / `get <chave>` / `set [--derive] chave=valor [chave=valor ...]` | Imprime a configuração, lê um valor ou altera valores por chave pontilhada (`hub.host`, `spoke.ssh_user`, `provider.hub_vps_id`, `dns.zone_id`, ...). O `set` altera exatamente as chaves informadas e só grava quando o resultado inteiro valida (`--derive` faz `domain=<d>` derivar também `internal_domain` e as URLs do Headscale/Forgejo; cria `config.yaml` quando ausente); uma chave desconhecida lista todas as válidas. |
| `aitown configure [--non-interactive]` / `configure status` / `configure render [--write] [--force]` | Assistente guiado e retomável de primeiro uso (ADR-0012). Em um terminal abre uma TUI em tela cheia (barra lateral de fases, revisão dos arquivos gerados com diff, entrada mascarada de tokens de API **somente em memória**, confirmação do fingerprint SSH digitado). Sem TTY, ou com `--non-interactive`, imprime a tabela de progresso offline (`--json` suportado). `configure render` mostra `terraform/terraform.tfvars` e `.sops.yaml`, que são 100% gerados a partir do `config.yaml` (cabeçalho `DO NOT EDIT: managed by aitown`); `--write` aplica de forma atômica e um arquivo editado à mão é um conflito que só `--force` sobrescreve. O progresso fica em `setup-state.yaml` (`0600`, sem segredos). |
| `aitown configure provider vps [--json]` | Lista as VPS da conta do provedor (id, nome, estado, plano, IPv4) usando `HOSTINGER_API_TOKEN` do ambiente do comando. |
| `aitown configure provider sync [--hub-vps-id <id>] [--spoke-vps-id <id>] [--dry-run]` | Grava `provider.hub_vps_id`, `provider.spoke_vps_id` e o IPv4 público dos dois nós no `config.yaml` a partir da conta. Ids já presentes na configuração fixam cada papel; ambiguidade é erro; um nó com `tailscale_ip` registrado mantém o `host`. `--dry-run` imprime as mudanças sem gravar. |
| `aitown skills capabilities --json` | Imprime o catálogo JSON de comandos e skills embutidas. |
| `aitown preflight` | Valida ferramentas locais (`ssh`, `git`, `sops`, `age`, `tailscale`), chave SSH `0600` e esquema da configuração antes do provisionamento. |
| `aitown configure host-key trust --host <h> --fingerprint SHA256:...` | Verifica a chave SSH remota fora de banda e a adiciona a `known_hosts` (`0600`). |
| `aitown provision init --target hub\|spoke` | Prepara o usuário sudo não-root `ops` e diretório SSH endurecido em VPS Ubuntu 26.04 LTS limpa, e define `<target>.ssh_user` para esse usuário em `config.yaml`. `/opt/aitown` fica `root:<grupo primário do admin>` `0750`. A conta inicial precisa já ter a chave pública da workstation. |
| `aitown provision sync --target hub\|spoke\|all [--ref HEAD] [--remote-dir /opt/aitown] [--dry-run]` | Envia a árvore commitada (`git archive`: nunca arquivos não rastreados ou ignorados, como `hub/.env`) por SSH para `/opt/aitown`, mantém modos de diretórios existentes e arquivos gerados e grava o commit em `/opt/aitown/.aitown-revision`. Arquivos apagados upstream não são removidos. Com um usuário SSH não-root, `/opt/aitown` recebe o grupo primário dele (`root:<grupo>` `0750`); um login root mantém o grupo existente. `/var/lib/aitown` não é alterado. |
| `aitown configure tailnet join --target hub\|spoke\|workstation [--expiration 15m] [--dry-run]` | Cria o usuário `aitown` no Headscale quando ausente e uma chave de pré-autorização de uso único com a tag `tag:<target>` no Hub, executa `tailscale up --auth-key=file:/dev/stdin` no nó (a chave trafega por stdin, nunca em linha de comando nem na saída) e imprime seu IPv4 na tailnet. Para Hub e Spoke também grava esse endereço como `hub.tailscale_ip` / `spoke.tailscale_ip` em `config.yaml`. |
| `aitown configure tailnet switch [--skip-dns-check]` | Depois que o Hub, o Spoke e esta workstation ingressaram, define `hub.host` / `spoke.host` como `hub.<internal_domain>` / `spoke.<internal_domain>`. Recusa a menos que ambos os nós tenham um IPv4 da tailnet registrado e cada nome resolva a partir da workstation exatamente para esse endereço. Não fixa nenhuma chave de host SSH: fixe os novos nomes com `host-key trust` antes, pois todo comando SSH passa a usá-los em seguida. |
| `aitown setup --role hub\|spoke [--admin-user <usuário>] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Converge o nó Hub ou Spoke localmente por verificação de plano SHA-256 (renderiza configuração do Headscale no Hub; aplica políticas do Spoke + aplicação raiz do Argo CD). |
| `aitown provision --target hub\|spoke\|all [--remote-repo /opt/aitown] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Orquestra a convergência de Hub e Spoke a partir da workstation por SSH e imprime as últimas linhas de cada configuração remota. O `--remote-repo` padrão coloca a pilha do Hub em `/opt/aitown/hub`, onde `secrets apply` grava. Uma primeira execução no Hub termina com status `awaiting-tailnet` (somente Headscale iniciado) até que `HUB_TAILNET_IP` exista no Hub. |
| `aitown gitops render --domain <d> --out <dir> [--internal-domain <id>] [--repo-url <url>] [--branch main]` | Renderiza `spoke/policies` e `spoke/clusters/main` com domínios/URLs reais em um diretório isolado fora deste repositório. O `cloudflared` sempre é renderizado com zero réplicas; use `gitops publish --cloudflared` para executá-lo. |
| `aitown gitops render-headscale [--repo <dir>]` | Materializa `hub/headscale/config.yaml` a partir de `config.yaml.tmpl` e `hub/.env`. |

## Segredos, Segurança e Verificação

| Comando | Descrição |
|---|---|
| `aitown configure secrets list` | Lista os perfis SOPS+age de segredos do Hub e do Spoke. |
| `aitown configure secrets import-file <perfil> --source <arquivo> [--age <destinatário>]` | Criptografa um segredo local em `secrets/<perfil>.sops.yaml`. |
| `aitown configure secrets apply --target hub\|spoke\|all [--dry-run]` | Descriptografa localmente com a chave `age` da workstation e transmite via streaming por SSH. |
| `aitown smoke [--target hub\|spoke\|all]` | Portão de verificação ponta a ponta em execução (código de saída diferente de zero em falhas críticas). |
| `aitown status [--strict] [--watch] [--interval 5s] [--target hub\|spoke\|all]` | Tabela de saúde do Hub (Docker/gVisor/Compose), do Spoke (K3s/Argo CD) e da Factory; `--strict` sai com código diferente de zero quando uma verificação crítica está degradada; `--watch` atualiza continuamente. |

## Acesso, Governança e Factory

| Comando | Descrição |
|---|---|
| `aitown ssh --target hub\|spoke [cmd...]` | Abre shell interativo ou executa um comando usando `StrictHostKeyChecking=yes`. |
| `aitown kubeconfig` | Obtém o kubeconfig do Spoke reescrito para seu IP na Tailnet (`0600`). |
| `aitown tunnel [--target hub\|spoke\|all]` | Abre encaminhamentos SSH autenticados (`127.0.0.1` portas `9119`, `9120`, `8080`, `3000`, `8000`, `3001`). |
| `aitown repo harden <owner/repo> --provider forgejo\|github` | Impõe proteção de branch, aprovações e status checks obrigatórios (veja [`repo harden`](#aitown-repo-harden)). |
| `aitown factory sync` / `verify` | Aplica os perfis gerenciados da fábrica Hermes e plugins de governança, ou verifica se há drift entre eles. |
| `aitown housekeeper setup [--token-stdin] [--gh-token-stdin\|--no-gh-token] [--repo-url URL] [--chat-id <id>] [--allowed-users <ids>] [--apply] [--dry-run]` | Valida um token dedicado do `@BotFather` (recusando reutilizar o bot do Hermes) e PAT opcional não-admin do GitHub, criptografa `secrets/hub-housekeeper.sops.yaml`, registra comandos `/` e com `--apply` envia ao Hub e habilita `aitown-housekeeper-bot.service`. |
| `aitown housekeeper shell [--direct\|--tui]` | Conecta ao `omp` no terminal `hc` persistente do Hub como `aitown-hk`; `--direct` roda o `omp` sem multiplexador, `--tui` abre a TUI do Herdr. |
| `aitown housekeeper omp [-- args...]` | Roda o `omp` do Hub direto no PTY do SSH (sem multiplexador); flags do omp depois de `--`. |
| `aitown housekeeper login [provider]` / `models [args...]` | Autentica providers exclusivos da Factory ou lista modelos via SSH. |
| `aitown housekeeper inspect <cmd> [args...] [--local]` | Inspetor somente leitura do Hub/Spoke: `ps`, `health`, `spoke-health`, `defects`, `defect`, `logs`, `boards`, `cards`, `card`, `hermes-status`, `spoke-k8s`, `spoke-forge`, `spoke-ci`. |
| `aitown housekeeper ops <cmd> [args...] [--local]` | Ações fixas: `restart-hermes`, `restart-service`, `kanban-action`, `kanban-switch`, `sandbox-prune`, `toolchains-sync`, `reprobe-capabilities`, `spoke-prune-failed-pods <ns>`, `spoke-rollout-restart <ns> <kind> <name>`, `spoke-argocd-refresh <app>`, `spoke-trigger-renovate`, `apply-plan`, `apply`. |
| `aitown housekeeper status [--target hub\|spoke\|all] [--strict] [--local]` | Checa probes de saúde do Hub/Spoke e estado dos containers via SSH ou socket local somente leitura no Hub (`--local`). |
| `aitown housekeeper defects [--all] [--local]` | Lê cards de defeito da fábrica direto do SQLite do Kanban no Hub (read-only) e lista containers parados no Hub. |
| `aitown housekeeper logs <aitown-container> [--tail 80] [--local]` | Lê tail redigido (1–200 linhas) de um container `aitown-*` gerenciado no Hub. |
| `aitown housekeeper work [defect-id] [--problem "..."] [--auto] [--model <m>] [--local] [--no-telegram]` | Delega via SSH ao `omp` do `aitown-hk` no Hub (ou executa localmente em worktree efêmera no Hub com `--local`); somente PR (`housekeeper/*`), nunca aprova/mergeia. |
| `aitown housekeeper notify --event start\|problem\|solution\|pr --title "<t>" --body "<b>" [--pr <url>] [--dry-run]` | Envia (ou pré-visualiza) notificação HTML redigida no Telegram. |
| `aitown housekeeper bot [--local] [--model <m>] [--poll-timeout 30s] [--work-timeout 30m] [--dry-run]` | Executa o bot 24/7 no Telegram sob `aitown-hk` + `LoadCredential` no Hub (recusa polling fora do modo `--local`/Hub, exceto `--dry-run`). |
| `aitown skills install [dest]` | Exporta skills operacionais embarcadas (`skills/aitown-*`). |

## `aitown repo harden`

`aitown repo harden <owner/repo>` aplica proteção de branch (sem push direto, aprovações obrigatórias, bloqueio em revisões rejeitadas, aprovações obsoletas descartadas, branch atualizado) e status checks obrigatórios. Execute na workstation com um token administrativo (`--token`, `$AITOWN_FORGEJO_TOKEN` ou `$GITHUB_TOKEN`), nunca com um token de papel da fábrica. Reexecutar atualiza a regra; controles opt-in são omitidos da requisição quando desligados, portanto uma reexecução nunca os desativa silenciosamente.

| Flag | Padrão | Descrição |
|---|---|---|
| `--provider forgejo\|github` | `forgejo` | Forja a endurecer. |
| `--url <url>` | | URL base da forja (obrigatória para Forgejo; GitHub usa `https://api.github.com`). |
| `--token <token>` | env | Token de API. |
| `--branch <nome>` | `main` | Nome do branch protegido. |
| `--checks <ctx,...>` | `ci/woodpecker/pr/security` (Forgejo), `security` (GitHub) | Contextos de status check de CI obrigatórios. O padrão é o workflow de segurança obrigatório dos templates de pipeline; uma lista vazia nunca o desativa. O Woodpecker nomeia contextos `ci/woodpecker/<evento>/<workflow>`, então adicione por exemplo `ci/woodpecker/pr/ci,ci/woodpecker/pr/container-delivery` para exigir mais, e ajuste caso tenha alterado `WOODPECKER_STATUS_CONTEXT(_FORMAT)`. |
| `--approvals-whitelist-users`, `--approvals-whitelist-teams` | nenhum | Forgejo: apenas aprovações destes usuários/times contam (`enable_approvals_whitelist`). Nunca liste bots de agentes. |
| `--merge-whitelist-users`, `--merge-whitelist-teams` | nenhum | Forgejo: apenas estes usuários/times podem fazer merge (`enable_merge_whitelist`). Nunca liste bots de agentes. |
| `--agent-bots <nomes>` | nenhum | As contas de bot da fábrica (lead/engineer/reviewer); `harden` recusa colocá-las em whitelists de aprovação ou merge. Sem whitelists, alerta que aprovações e merges não estão restritos a humanos. |
| `--require-signed-commits` | desligado | `require_signed_commits` no Forgejo; endpoint `required_signatures` no GitHub. |
| `--require-code-owner-reviews` | desligado | Somente GitHub: exige revisão de `CODEOWNERS`. Coloque `.woodpecker/**` e `.github/workflows/**` sob code owners. |
| `--require-linear-history` | desligado | Somente GitHub: exige histórico linear. |
