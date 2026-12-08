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

Inicialize o arquivo de configuração local (informe IPs/hosts iniciais de bootstrap e depois alterne para `hub.internal.*` / `spoke.internal.*`) e execute as checagens estruturadas:

```bash
./bin/aitown init
./bin/aitown preflight
```

## 5. Confiar nas Impressões Digitais SSH (Sem TOFU)

Obtenha o fingerprint SHA-256 das chaves SSH diretamente pelo console do provedor VPS antes de conectar:

```bash
./bin/aitown host-key trust --host <ip-ou-host-hub> --fingerprint SHA256:<hub-fp>
./bin/aitown host-key trust --host <ip-ou-host-spoke> --fingerprint SHA256:<spoke-fp>
```

## 6. Inicializar, Provisionar e Aplicar Segredos

1. Prepare os usuários administrativos e endurecimento inicial em cada host:

```bash
./bin/aitown host init --target hub
./bin/aitown host init --target spoke
```

2. Instale ferramentas pinadas e gere/aplique os planos de convergência para Hub e Spoke:

```bash
make bootstrap-vps-tools
make setup-hub-plan
make setup-spoke-plan
make provision
```

3. Popule o volume `/toolchains` das sandboxes no Hub (`hub/sandbox/mise.toml`) e envie os segredos SOPS via streaming SSH seguro (incluindo `spoke-cloudflared` quando publicar apps no túnel):

```bash
make hub-toolchains-sync
make secrets-apply
```

## 7. Travar SSH Somente na Tailnet, Verificar Prontidão e Abrir Túneis

Após confirmar que `hub` e `spoke` ingressaram na Tailnet (`100.x`), altere `hub.host` e `spoke.host` em `config.yaml` para `hub.internal.<dominio>` e `spoke.internal.<dominio>`, fixe as host keys na Tailnet e feche a porta `22/tcp` pública:

```bash
./bin/aitown security lockdown-ssh --target all --dry-run
./bin/aitown security lockdown-ssh --target all
make smoke
./bin/aitown doctor
./bin/aitown status
./bin/aitown tunnel
```

Com os túneis ou Tailnet ativos, os painéis internos privados respondem localmente pelas portas encaminhadas (`9119`, `9120`, `8888`, `8080`, `3000`, `8000`, `3001`) sem expor nenhuma interface administrativa na internet pública.

## Próximos Passos

- [Runbook Completo de Bootstrap](runbooks/bootstrap.md)
- [Pilha do Hub](hub-stack.md)
- [Cluster do Spoke](spoke-cluster.md)
