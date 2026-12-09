[English](../../en/cli-reference.md) | [Português](cli-reference.md)

# Referência da CLI (`aitown`)

A CLI `aitown` (`cmd/aitown/main.go`) substitui scripts dispersos e uma TUI antiga em Bubble Tea por uma ferramenta enxuta em Go (`cobra`, `yaml.v3`, `x/crypto`, `x/term`), oferecendo saída tabular via `text/tabwriter` e saída estruturada `--json` para operadores humanos, scripts de CI e agentes.

## Flags Globais

| Flag | Descrição |
|---|---|
| `--config <caminho>` | Caminho personalizado para o arquivo de configuração `aitown.yaml` |
| `--repo <caminho>` | Caminho para o clone local do repositório `riseon.aitown` |
| `--json` | Emite saída estruturada em JSON determinístico para automação |

## Principais Subcomandos

| Comando | Descrição |
|---|---|
| `aitown init` | Inicializa o workspace local e o arquivo de configuração Hub/Spoke |
| `aitown preflight` | Valida ferramentas locais, tokens, configuração SSH e pré-requisitos antes do provisionamento |
| `aitown host-key trust --host <host> --fingerprint SHA256:<fp>` | Fixa explicitamente a chave pública SSH verificada fora de banda (proíbe TOFU) |
| `aitown host init` | Prepara o host VPS Ubuntu 26.04 LTS recém-criado (usuário administrativo não-root, SSH endurecido, chaves) |
| `aitown provision [--remote-repo <path>] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Orquestra a convergência declarativa externa de Hub e Spoke via SSH |
| `aitown setup --role hub\|spoke [--admin-user <user>] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Executa ou planeja a convergência local no nó alvo (renderiza Headscale no Hub; aplica policies + root app Argo CD no Spoke) |
| `aitown gitops render --domain <d> --out <dir> [--internal-domain <id>] [--repo-url <url>] [--branch main]` | Renderiza `spoke/policies` e `spoke/clusters/main` com domínios/URLs reais em diretório isolado fora do repositório público |
| `aitown gitops render-headscale` | Gera `hub/headscale/config.yaml` a partir de `config.yaml.tmpl` e `hub/.env` |
| `aitown secrets import-file <perfil> --source <arquivo>` | Criptografa um segredo externo em `.sops.yaml` usando `$SOPS_AGE_RECIPIENTS` |
| `aitown secrets apply` | Descriptografa localmente via `age` e aplica segredos via streaming SSH (sem chave privada na VPS) |
| `aitown security audit --static --repo .` | Executa offline as 29 verificações estáticas GitSecOps, lockfiles, Hub, Spoke, SOPS e vazamentos |
| `aitown security lockdown-ssh [--target hub\|spoke\|all] [--dry-run]` | Verifica IP `100.x` ativo em `tailscale0` e fecha a porta pública `22/tcp` via `nftables` |
| `aitown doctor` | Diagnostica saúde local e conectividade/serviços remotos |
| `aitown smoke` | Executa provas ponta a ponta de prontidão do Hub, Spoke e malha privada |
| `aitown status [--watch]` | Exibe o estado do Hub, Spoke e serviços em tabela enxuta ou modo `--watch` / `--json` |
| `aitown tunnel` | Abre túneis SSH autenticados para os painéis privados sem expor portas públicas |
| `aitown factory status\|mode\|sync\|verify` | Interage com a Factory, valida `aitown factory mode docker-gvisor` e sincroniza/verifica perfis |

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
make security-static    # Roda auditoria estática GitSecOps (29 checagens)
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
