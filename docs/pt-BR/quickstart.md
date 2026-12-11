[English](../../en/quickstart.md) | [Português](quickstart.md)

# Guia Rápido (Quickstart)

Este guia conduz a preparação da estação de trabalho (workstation), validação estática do repositório e bootstrap das duas VPS do **AI Town** (Hub + Spoke).

## 1. Pré-requisitos na Workstation

- `mise` (para gerenciar as toolchains pinadas em `.mise.toml`, incluindo Go `1.27.1+`, Terraform e `ansible-core`)
- `docker` (para inspeção/validação local de Compose), `sops`, `age` e `uv` (para os testes Python em `factory/`)
- Duas VPS **Ubuntu 26.04 LTS** limpas:
  - **Hub**: `2 vCPU / 8 GB RAM / 100 GB`
  - **Spoke**: `4 vCPU / 16 GB RAM / 200 GB`
- Zona DNS na Cloudflare (por padrão publica apenas `headscale.<dominio>` com `proxied=false`; apps públicos opcionais usam subdomínios de 1º nível `app-<nome>.<dominio>` como CNAME `proxied=true` de Cloudflare Tunnel compatíveis com Universal SSL gratuito) e par de chaves `age` gerado estritamente na workstation:

## Configuração Guiada (recomendada)

Rode um comando e siga a tela; ele retoma de onde você parou e nunca pede o que consegue derivar:

```bash
make cli-build
./bin/aitown configure
```

O assistente mostra um passo por vez (Workstation → Provider → DNS → Hub → Tailnet → Spoke → Security), as ações possíveis nele e por que uma ação bloqueada está bloqueada. Ele cria suas chaves SSH e age, grava o `config.yaml`, detecta as duas VPS no provedor, gera `terraform/terraform.tfvars` e `.sops.yaml` (nunca os edite à mão), cria os segredos do Hub com senhas geradas, confirma os fingerprints SSH, sobe o Hub em uma única passada (incluindo a passagem da tailnet) e trava o SSH no final.

- **Segredos ficam só em memória.** Tokens de API são digitados em campos mascarados, entregues ao único subcomando que precisa deles pelo ambiente (nunca pelos argumentos) e descartados. A chave privada age nunca é lida.
- **Você mantém o controle.** Fingerprints SSH são confirmados digitando o valor do console do provedor; o provisionamento e o travamento do SSH mostram o plano e o hash e esperam sua aprovação.
- **Sem terminal?** `aitown configure --non-interactive` (ou `configure status --json`) imprime o progresso, e `configure render [--write]` mostra ou grava os arquivos gerados, então CI e agentes nunca são forçados a passar pela TUI.

Os comandos passo a passo abaixo são o que o assistente executa por você. Eles aparecem em `aitown configure --help` e são mantidos para automação e recuperação.

## 2. Compilar a CLI e Validar Localmente

```bash
# Instalar toolchains pinadas e compilar aitown + sandbox-broker
mise install
make cli-build broker-build

# Executar suíte completa de validação e auditoria estática
make validate
./bin/aitown security audit --static --repo .
```

## 3. Gerar a Chave `age` da Workstation

Mantenha sua chave privada apenas na estação de trabalho (nunca envie para o Git ou para as VPS):

```bash
mkdir -p ~/.config/sops/age
chmod 0700 ~/.config/sops/age
age-keygen -o ~/.config/sops/age/keys.txt
chmod 0600 ~/.config/sops/age/keys.txt
export SOPS_AGE_RECIPIENTS="$(grep '# public key:' ~/.config/sops/age/keys.txt | awk '{print $NF}')"
```

## 4. Configurar Ambiente e Verificar Pré-voo

Grave o arquivo de configuração local informando o domínio uma única vez (o domínio interno, as URLs do Headscale e do Forgejo são derivados dele) e os IPs/hosts iniciais de bootstrap. O jeito guiado é `aitown configure`. Sem terminal (CI), `aitown configure config set --derive domain=<dominio> ...` cria o arquivo quando ele não existe, sem editor; depois, `aitown configure config set chave=valor` muda valores avulsos. Com um token da API da Hostinger exportado só neste shell (`export HOSTINGER_API_TOKEN=...`), o assistente lê as duas VPS da conta e preenche ids e IPs públicos. O aitown nunca guarda esse token: ele fica só na memória e nunca é argumento.

```bash
export HOSTINGER_API_TOKEN=...   # opcional, só neste shell
./bin/aitown configure           # guiado e retomável
# Sem terminal: ./bin/aitown configure config set --derive domain=<dominio> hub.host=<ip-do-hub> spoke.host=<ip-do-spoke> hub.ssh_user=root spoke.ssh_user=root
./bin/aitown preflight
```

## 5. Confiar nas Impressões Digitais SSH (Sem TOFU)

Obtenha o fingerprint SHA-256 das chaves SSH diretamente pelo console do provedor VPS antes de conectar:

```bash
./bin/aitown configure host-key trust --host <ip-ou-host-hub> --fingerprint SHA256:<hub-fp>
./bin/aitown configure host-key trust --host <ip-ou-host-spoke> --fingerprint SHA256:<spoke-fp>
```

## 6. Inicializar, Provisionar e Aplicar Segredos

1. Prepare os usuários administrativos e endurecimento inicial em cada host:

```bash
./bin/aitown provision init --target hub
./bin/aitown provision init --target spoke          # também troca o ssh_user do hub/spoke para ops no config.yaml
```

2. Envie o código, instale as ferramentas fixadas e provisione o Hub (com aprovação do plano SHA-256):

```bash
./bin/aitown provision sync --target all            # git archive do HEAD em /opt/aitown, nada fora do Git
./bin/aitown ssh --target hub 'sudo bash /opt/aitown/bootstrap/install-vps-tools.sh'
./bin/aitown ssh --target spoke 'sudo bash /opt/aitown/bootstrap/install-vps-tools.sh'
cp .sops.yaml.example .sops.yaml               # adicione sua chave pública age
./bin/aitown configure secrets apply --target hub        # o hub-core traz os cinco digests das imagens do Hub
./bin/aitown provision --target hub --dry-run
./bin/aitown provision --target hub --approve-plan <hash>   # primeira vez: awaiting-tailnet
```

3. Entre na Tailnet, conclua o Hub e provisione o Spoke (incluindo `spoke-cloudflared` quando publicar apps no túnel e `spoke-argocd-repo` para o overlay privado):

```bash
./bin/aitown configure tailnet join --target hub         # depois --target spoke e --target workstation; cada join grava o IP da tailnet do nó no config.yaml
# Coloque os IPs informados em HUB_TAILNET_IP / SPOKE_TAILNET_IP do hub-core, reimporte e então:
./bin/aitown configure secrets apply --target hub
./bin/aitown provision --target hub --approve-plan <mesmo-hash>
./bin/aitown ssh --target hub 'cd /opt/aitown && sudo make hub-toolchains-sync'
./bin/aitown provision --target spoke --dry-run
./bin/aitown provision --target spoke --approve-plan <hash> --gitops-repo <url-do-overlay-privado>
./bin/aitown configure secrets apply --target spoke
```

## 7. Travar SSH Somente na Tailnet, Verificar Prontidão e Abrir Túneis

Após confirmar que `hub`, `spoke` e a workstation ingressaram na Tailnet (`100.x`), rode `aitown configure tailnet switch` (depois de fixar as host keys dos nomes da Tailnet): ele troca `hub.host` e `spoke.host` por `hub.internal.<dominio>` e `spoke.internal.<dominio>` (só se os dois nomes resolverem para os IPs da tailnet registrados). Fixe antes as host keys na Tailnet e depois feche a porta `22/tcp` pública:

```bash
./bin/aitown configure host-key trust --host hub.internal.<dominio> --fingerprint SHA256:...    # e o mesmo para spoke.internal.<dominio>
./bin/aitown configure tailnet switch
./bin/aitown security lockdown-ssh --target all --dry-run
./bin/aitown security lockdown-ssh --target all
make smoke
./bin/aitown status --strict
./bin/aitown status
./bin/aitown tunnel
```

Com os túneis ou Tailnet ativos, os painéis internos privados respondem localmente pelas portas encaminhadas (`9119`, `9120`, `8888`, `8080`, `3000`, `8000`, `3001`) sem expor nenhuma interface administrativa na internet pública.

## Próximos Passos

- [Runbook Completo de Bootstrap](runbooks/bootstrap.md)
- [Pilha do Hub](hub-stack.md)
- [Cluster do Spoke](spoke-cluster.md)
