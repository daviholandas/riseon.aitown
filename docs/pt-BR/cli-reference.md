[English](../../en/cli-reference.md) | [Português](cli-reference.md)

# Referência da CLI (`aitown`)

A CLI `aitown` (`cmd/aitown/main.go`) substitui scripts dispersos e uma TUI antiga em Bubble Tea por uma ferramenta enxuta em Go (`cobra`, `yaml.v3`, `x/crypto`, `x/term`), oferecendo saída tabular via `text/tabwriter` e saída estruturada `--json` para operadores humanos, scripts de CI e agentes.

> **A configuração vive em `aitown configure`.** Os comandos `init`, `config`, `provider`, `host`, `host-key`, `tailnet` e `secrets` são os blocos que o assistente guiado executa. Eles ficam ocultos em `aitown --help`, continuam funcionando sem mudanças para automação, CI e recuperação, e estão documentados abaixo para esse fim. Para a configuração do dia a dia use `aitown configure`.

## Flags Globais

| Flag | Descrição |
|---|---|
| `--config <caminho>` | Caminho personalizado para o arquivo de configuração `aitown.yaml` |
| `--repo <caminho>` | Caminho para o clone local do repositório `riseon.aitown` |
| `--json` | Emite saída estruturada em JSON determinístico para automação |

## Principais Subcomandos

| Comando | Descrição |
|---|---|
| `aitown init [--domain <d>] [--hub-host <h>] [--spoke-host <h>] [--ssh-user <u>] [--ssh-key <caminho>] [--provider hostinger\|generic] [--hub-vps-id <id>] [--spoke-vps-id <id>] [--dns-provider <p>] [--zone-id <id>] [--forge-provider <p>] [--forge-org <o>] [--discover\|--no-discover] [--force]` | Grava a configuração Schema v3 em `~/.config/aitown/config.yaml` (`0600`). `--domain` deriva `internal_domain`, as URLs do Headscale e do Forgejo e os nomes dos nós. Num terminal, pergunta o que falta do essencial (domínio, os dois endereços, usuário SSH, caminho da chave). Com `--discover` (ou, num terminal, quando os endereços não são informados) as duas VPS são lidas da conta Hostinger com o token registrado: ids e IPv4 públicos são preenchidos, valores dados como flags vencem e uma conta ambígua é um erro, nunca um palpite. Nunca sobrescreve um arquivo existente sem `--force`. |
| `aitown config show` / `get <chave>` / `set chave=valor [chave=valor ...]` | Imprime a configuração, lê um valor ou altera valores por chave com pontos (`hub.host`, `spoke.ssh_user`, `provider.hub_vps_id`, `dns.zone_id`, ...). O `set` altera exatamente as chaves informadas e só grava quando o resultado inteiro é válido; uma chave desconhecida lista todas as válidas. |
| `aitown configure [--non-interactive]` / `configure status` / `configure render [--write] [--force]` | Assistente guiado e retomável de primeiro uso (ADR-0012). Em um terminal abre uma TUI em tela cheia (barra lateral de fases, revisão dos arquivos gerados com diff, entrada mascarada de tokens de API **somente em memória**, confirmação do fingerprint SSH digitado). Sem TTY, ou com `--non-interactive`, imprime a tabela de progresso offline (`--json` suportado). `configure render` mostra `terraform/terraform.tfvars` e `.sops.yaml`, que são 100% gerados a partir do `config.yaml` (cabeçalho `DO NOT EDIT: managed by aitown`); `--write` aplica de forma atômica e um arquivo editado à mão é um conflito que só `--force` sobrescreve. O progresso fica em `setup-state.yaml` (`0600`, sem segredos). |
| `aitown provider login [hostinger] [--token-stdin]` | Rode você mesmo, no seu terminal: lê o token da API da Hostinger num prompt oculto (ou da entrada padrão com `--token-stdin`), verifica com uma listagem de VPS somente leitura e só então o guarda em `credentials.env` (`0600`, ao lado do `config.yaml`). O token nunca é argumento, nunca é impresso e nunca vai para o `config.yaml`. |
| `aitown provider vps [--json]` | Lista as VPS da conta do provedor (id, nome, estado, plano, IPv4) com o token registrado (`HOSTINGER_API_TOKEN` no ambiente vence o arquivo). |
| `aitown provider sync [--hub-vps-id <id>] [--spoke-vps-id <id>] [--dry-run]` | Grava `provider.hub_vps_id`, `provider.spoke_vps_id` e o IPv4 público dos dois nós no `config.yaml` a partir da conta. Ids já presentes na configuração fixam cada papel; ambiguidade é erro; um nó com `tailscale_ip` registrado mantém o `host`. `--dry-run` imprime as mudanças sem gravar. |
| `aitown preflight` | Valida ferramentas locais, tokens, configuração SSH e pré-requisitos antes do provisionamento |
| `aitown host-key trust --host <host> --fingerprint SHA256:<fp>` | Fixa explicitamente a chave pública SSH verificada fora de banda (proíbe TOFU) |
| `aitown host init` | Prepara o host VPS Ubuntu 26.04 LTS recém-criado (usuário administrativo não-root, SSH endurecido, chaves) e troca o `<alvo>.ssh_user` do `config.yaml` para esse usuário |
| `aitown host sync --target hub\|spoke\|all [--ref HEAD] [--remote-dir /opt/aitown] [--dry-run]` | Envia a árvore commitada (`git archive`: nunca arquivos não rastreados ou ignorados, como `hub/.env`) por SSH para `/opt/aitown`, preserva os modos dos diretórios existentes e os arquivos gerados e registra o commit em `/opt/aitown/.aitown-revision`. Arquivos apagados no repositório não são removidos. |
| `aitown tailnet join --target hub\|spoke\|workstation [--expiration 15m] [--dry-run]` | Cria o usuário `aitown` no Headscale quando falta e uma chave de pré-autorização de uso único com a tag `tag:<alvo>` no Hub, roda `tailscale up --auth-key=file:/dev/stdin` no nó (a chave vai pelo stdin, nunca numa linha de comando nem na saída) e imprime o IPv4 dele na Tailnet. Para o Hub e o Spoke, também grava esse endereço como `hub.tailscale_ip` / `spoke.tailscale_ip` no `config.yaml`. |
| `aitown tailnet switch [--skip-dns-check]` | Depois que o Hub, o Spoke e esta workstation ingressaram, define `hub.host` / `spoke.host` como `hub.<internal_domain>` / `spoke.<internal_domain>`. Recusa a menos que os dois nós tenham IPv4 da tailnet registrado e cada nome resolva, a partir da workstation, exatamente para esse endereço. Não fixa nenhuma host key SSH: fixe os novos nomes com `host-key trust` antes, porque todo comando SSH passa a usá-los. |
| `aitown provision [--remote-repo /opt/aitown] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Orquestra a convergência declarativa externa de Hub e Spoke via SSH e mostra as últimas linhas de cada setup remoto. O `--remote-repo` padrão põe a stack do Hub em `/opt/aitown/hub`, onde o `secrets apply` grava. A primeira execução no Hub termina com status `awaiting-tailnet` (só o Headscale sobe) até o `HUB_TAILNET_IP` existir no Hub |
| `aitown setup --role hub\|spoke [--admin-user <user>] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Executa ou planeja a convergência local no nó alvo (renderiza Headscale no Hub; aplica policies + root app Argo CD no Spoke) |
| `aitown gitops render --domain <d> --out <dir> [--internal-domain <id>] [--repo-url <url>] [--branch main]` | Renderiza `spoke/policies` e `spoke/clusters/main` com domínios/URLs reais em diretório isolado fora do repositório público |
| `aitown gitops render-headscale` | Gera `hub/headscale/config.yaml` a partir de `config.yaml.tmpl` e `hub/.env` |
| `aitown secrets import-file <perfil> --source <arquivo>` | Criptografa um segredo externo em `.sops.yaml` usando `$SOPS_AGE_RECIPIENTS` |
| `aitown secrets apply` | Descriptografa localmente via `age` e aplica segredos via streaming SSH (sem chave privada na VPS) |
| `aitown security audit --static --repo .` | Executa offline as 31 verificações estáticas GitSecOps, lockfiles, Hub, Spoke, SOPS e vazamentos |
| `aitown security lockdown-ssh [--target hub\|spoke\|all] [--dry-run]` | Verifica IP `100.x` ativo em `tailscale0` e fecha a porta pública `22/tcp` via `nftables` |
| `aitown doctor` | Diagnostica saúde local e conectividade/serviços remotos |
| `aitown smoke` | Executa provas ponta a ponta de prontidão do Hub, Spoke e malha privada |
| `aitown status [--watch]` | Exibe o estado do Hub, Spoke e serviços em tabela enxuta ou modo `--watch` / `--json` |
| `aitown tunnel` | Abre túneis SSH autenticados para os painéis privados sem expor portas públicas |
| `aitown repo harden <owner/repo> --provider forgejo\|github` | Aplica proteção de branch, aprovações e status checks obrigatórios (veja [`repo harden`](#aitown-repo-harden)) |
| `aitown factory status\|mode\|sync\|verify` | Interage com a Factory, valida `aitown factory mode docker-gvisor` e sincroniza/verifica perfis |

## `aitown repo harden`

`aitown repo harden <owner/repo>` aplica a proteção de branch (sem push direto, aprovações obrigatórias, bloqueio em revisões rejeitadas, aprovações obsoletas descartadas, branch atualizado) e status checks obrigatórios. Execute-o na workstation com um token admin (`--token`, `$AITOWN_FORGEJO_TOKEN` ou `$GITHUB_TOKEN`), nunca com um token de papel da fábrica. Reexecutar atualiza a regra; controles opcionais são omitidos da requisição quando desligados, então uma reexecução nunca os desativa silenciosamente.

| Flag | Padrão | Descrição |
|---|---|---|
| `--provider forgejo\|github` | `forgejo` | Forge a endurecer. |
| `--url <url>` | | URL base do forge (obrigatória no Forgejo; o GitHub usa `https://api.github.com`). |
| `--token <token>` | env | Token de API. |
| `--branch <nome>` | `main` | Branch protegido. |
| `--checks <ctx,...>` | `ci/woodpecker/pr/security` (Forgejo), `security` (GitHub) | Contextos de status obrigatórios. O padrão é o workflow de segurança obrigatório dos templates de pipeline; uma lista vazia nunca o desativa. O Woodpecker nomeia contextos `ci/woodpecker/<evento>/<workflow>`, então acrescente, por exemplo, `ci/woodpecker/pr/ci,ci/woodpecker/pr/container-delivery` para exigir mais, e ajuste se mudou `WOODPECKER_STATUS_CONTEXT(_FORMAT)`. |
| `--approvals-whitelist-users`, `--approvals-whitelist-teams` | nenhum | Forgejo: só aprovações desses usuários/times contam (`enable_approvals_whitelist`). Nunca liste bots de agentes. |
| `--merge-whitelist-users`, `--merge-whitelist-teams` | nenhum | Forgejo: só esses usuários/times podem mesclar (`enable_merge_whitelist`). Nunca liste bots de agentes. |
| `--agent-bots <nomes>` | nenhum | As contas bot da fábrica (lead/engineer/reviewer); o `harden` recusa colocar qualquer uma em uma whitelist de aprovação ou merge. Sem whitelists, avisa que aprovações e merges não estão restritos a humanos. |
| `--require-signed-commits` | desligado | `require_signed_commits` no Forgejo; endpoint `required_signatures` no GitHub. |
| `--require-code-owner-reviews` | desligado | Somente GitHub: exige revisão dos `CODEOWNERS`. Coloque `.woodpecker/**` e `.github/workflows/**` sob code owners. |
| `--require-linear-history` | desligado | Somente GitHub: exige histórico linear. |

## Mapa de Portas dos Túneis Privados (`aitown tunnel`)

| Porta Local | Serviço de Destino | Nó |
|---|---|---|
| `9119` | Hermes Dashboard / Control Panel | Hub |
| `9120` | Komodo Core UI | Hub |
| `8080` | Argo CD UI | Spoke |
| `3000` | Forgejo Web & Git/OCI | Spoke |
| `8000` | Woodpecker CI UI | Spoke |
| `3001` | Grafana | Spoke |

## Atalhos do `Makefile`

```bash
make cli-build          # Compila bin/aitown
make broker-build       # Compila bin/sandbox-broker
make egress-proxy-build # Compila bin/sandbox-egress-proxy
make test               # Executa testes Go (-race) + pytest da factory
make validate           # Executa bash scripts/validate.sh
make security-static    # Roda auditoria estática GitSecOps (30 checagens)
make lockdown-ssh       # Fecha porta 22/tcp pública pós-bootstrap (SSH apenas na Tailnet)
make preflight          # Roda aitown preflight
make bootstrap-vps-tools# Instala ferramentas pinadas na VPS alvo
make setup-hub-plan     # Gera plano determinístico para o Hub
make setup-hub          # Aplica convergência do Hub
make setup-spoke-plan   # Gera plano determinístico para o Spoke
make setup-spoke        # Aplica convergência do Spoke
make provision          # Orquestra provisionamento Hub + Spoke
make secrets-apply      # Streaming SOPS/age de segredos
make smoke              # Validação ponta a ponta pós-deploy
```

## Próximos Passos

- [Guia Rápido](quickstart.md)
- [Runbook de Bootstrap](runbooks/bootstrap.md)
- [ADR-0005: Absorção da Governance Factory & Remoção da TUI](adr/ADR-0005-absorbed-factory-governance.md)
