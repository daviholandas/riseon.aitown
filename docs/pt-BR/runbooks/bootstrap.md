[English](../../en/runbooks/bootstrap.md) | [Português](bootstrap.md)

# Runbook: Bootstrap Dual-VPS (Hub & Spoke)

Este runbook descreve a implantação completa ponta a ponta da topologia de dois nós do **AI Town** — um nó **Hub** (Docker Engine + gVisor + Headscale + Caddy + Komodo + Hermes com memória local Holographic SQLite) e um nó **Spoke** (K3s + Argo CD + Forgejo + Woodpecker CI + Envoy Gateway + cert-manager + VictoriaMetrics/Grafana) — sem armazenar credenciais em texto plano no Git nem expor painéis administrativos na internet pública.

## 1. Pré-requisitos na Workstation

1. Instale as toolchains pinadas via `mise` e compile os dois binários Go:

```bash
mise install
make cli-build broker-build
```

2. Gere um par de chaves `age` na sua workstation (`~/.config/sops/age/keys.txt`). A chave privada **nunca** deve ser copiada para nenhuma VPS:

```bash
mkdir -p ~/.config/sops/age
chmod 0700 ~/.config/sops/age
age-keygen -o ~/.config/sops/age/keys.txt
chmod 0600 ~/.config/sops/age/keys.txt
```

3. Valide estaticamente o repositório antes de tocar na infraestrutura:

```bash
make validate
./bin/aitown security audit --static --repo .
```

## 2. Configurar Workspace do Operador (`aitown init` / `preflight`)

Inicialize sua configuração local de operador (`aitown.yaml`), apontando `hub` para o domínio da VPS de 2 vCPU / 8 GB e `spoke` para o domínio da VPS de 4 vCPU / 16 GB:

```bash
./bin/aitown init
./bin/aitown preflight
```

Garanta que `headscale.<dominio>` (`A`/`AAAA`, `proxied=false`) esteja ativo no DNS da Cloudflare (os registros `hub.*` e `spoke.*` permanecem privados no Split-DNS do Headscale a menos que `expose_node_dns_records = true` seja ativado explicitamente para bootstrap).

## 3. Fixação de Identidade de Host & Endurecimento Inicial

Nunca confie em Trust On First Use (TOFU). Obtenha a impressão digital da host key SSH de cada servidor fora de banda pelo console do seu provedor VPS e fixe-a no `known_hosts` local:

```bash
./bin/aitown host-key trust --host <hub-host> --fingerprint SHA256:<hub-fp>
./bin/aitown host-key trust --host <spoke-host> --fingerprint SHA256:<spoke-fp>
```

Provisione a infraestrutura base (estado Terraform sem backend conforme aplicável), execute a inicialização do host (`aitown host init`, criando o usuário sudo unificado `ops`) e valide a fronteira SSH antes de rodar a convergência Ansible. Caso o repositório base seja público, renderize um overlay GitOps privado mantendo seu domínio real fora do Git público:

```bash
./bin/aitown gitops render --domain <seu-dominio> --repo-url <repo-gitops-privado> --out <diretorio-overlay>
```

## 4. Provisionamento do Hub & Spoke

1. Envie a árvore commitada para `/opt/aitown` nos dois nós e instale lá, como `root`, as ferramentas fixadas (`mise`, Go, `ansible-core` e a CLI `aitown` em `/usr/local/bin`). O `host sync` transmite um `git archive` por SSH, então arquivos não rastreados e ignorados pelo Git (`hub/.env`, `terraform.tfvars`) nunca saem da workstation. Uma VPS nova ainda não tem `make`, por isso chame o script diretamente:

```bash
./bin/aitown host sync --target all
./bin/aitown ssh --target hub 'sudo bash /opt/aitown/bootstrap/install-vps-tools.sh'
./bin/aitown ssh --target spoke 'sudo bash /opt/aitown/bootstrap/install-vps-tools.sh'
```

   `/opt/aitown` é o `--remote-repo` padrão do `provision` e do `security lockdown-ssh`: o `hub/` dele é `/opt/aitown/hub`, onde o `aitown secrets apply` grava os `.env` do Hub. Rode o `host sync` de novo depois de cada merge que for implantar; arquivos apagados no repositório não são removidos na VPS.

2. Coloque os pins das imagens do Hub no perfil `hub-core` (`secrets/examples/hub-core.example.yaml`): `AITOWN_IMAGE_PREFIX`, `AITOWN_REPOSITORY` e os cinco valores `AITOWN_*_DIGEST` do resumo de uma execução do `hub-images.yml` em `main` ou numa tag `v*`. O `secrets apply` substitui o `.env` do Hub inteiro, então variáveis guardadas em outro lugar se perdem. Depois envie os segredos do Hub:

```bash
./bin/aitown secrets apply --target hub
```

   O Hub nunca constrói suas próprias imagens (veja [Pilha do Hub](../hub-stack.md#cadeia-de-suprimentos-das-imagens-do-hub-build-no-ci-deploy-por-digest)): o `aitown setup --role hub` roda `make hub-images-pull`, que verifica a assinatura cosign e a proveniência SLSA de cada digest com o `cosign` (instalado no Hub pelo role `hub_ops`) antes de baixar.

3. Provisione o Hub a partir do plano que você inspecionou:

```bash
./bin/aitown provision --target hub --dry-run
./bin/aitown provision --target hub --approve-plan <hash>
```

   A primeira execução termina com status `awaiting-tailnet`: o Caddy liga em `HUB_TAILNET_IP:443`, e esse endereço só existe depois que os nós entram na Tailnet servida pelo Headscale, então o setup sobe o Headscale sozinho.

4. Inscreva os nós. Cada `join` cria uma chave de pré-autorização de uso único com a tag `tag:hub`, `tag:spoke` ou `tag:workstation` (as tags que o `hub/headscale/acl.hujson` libera; um nó sem tag não recebe tráfego) e a entrega ao `tailscale up` pelo stdin:

```bash
./bin/aitown tailnet join --target hub
./bin/aitown tailnet join --target spoke
./bin/aitown tailnet join --target workstation
```

   Coloque os endereços informados em `HUB_TAILNET_IP` e `SPOKE_TAILNET_IP` do `hub-core`, reimporte o perfil, rode `./bin/aitown secrets apply --target hub` e repita o mesmo `provision --target hub --approve-plan <hash>`: agora a stack sobe inteira.

5. Provisione o Spoke. Com um overlay GitOps privado (seção 3), passe a URL dele e dê ao Argo CD uma credencial HTTPS somente leitura no perfil `spoke-argocd-repo` (`secrets/examples/spoke-argocd-repo.example.yaml`; a NetworkPolicy do `argocd` só libera Git na porta 443, então deploy keys SSH não funcionam). Os perfis do Spoke são aplicados depois do provisionamento, quando os namespaces já existem:

```bash
./bin/aitown provision --target spoke --dry-run
./bin/aitown provision --target spoke --approve-plan <hash> --gitops-repo <repo-gitops-privado> --gitops-branch main
./bin/aitown secrets apply --target spoke
```

Durante a convergência:
- O arquivo `hub/headscale/config.yaml` é renderizado automaticamente a partir de `config.yaml.tmpl` e `hub/.env` (`HUB_PUBLIC_IP` vincula o Headscale à NIC pública deixando `HUB_TAILNET_IP:443` livre para o Caddy), e o Hermes inicia via `aitown-hermes-entrypoint` aplicando perfis e plugins da Factory.
- Ambos os hosts aplicam `nftables` dual-stack fail-closed (política padrão `drop`; Hub expõe `22/tcp` inicial, `443/tcp`, `3478/udp`; Spoke mantém zero portas HTTP/HTTPS públicas no modo padrão `tunnel`, expondo apenas `22/tcp` durante o bootstrap).
- O Hub inicia o Docker Engine com `runsc` (gVisor) configurado para até 3 sandboxes paralelos de agentes, `sandbox-broker` + `sandbox-egress-proxy` sem expor `docker.sock` ao Hermes, coordenação Headscale, Caddy para TLS interno na Tailnet, Komodo Core/Periphery (v2, com `komodo-mongo`), `credential-gateway` + `hermes-egress-proxy` (o Hermes guarda placeholders e não tem rota direta para fora, ADR-0010) e Hermes + o motor absorvido `factory/` usando memória offline Holographic SQLite.
- O Spoke sobe o cluster K3s single-node + Argo CD verificado por checksum (modo `insecure` atrás da terminação TLS do Envoy Gateway), Pod Security Admission por namespace (`restricted` para `ci`, `renovate`, `products`; `baseline` para `argocd`, `forge`, `monitoring`), NetworkPolicies `default-deny` e Argo CD App-of-Apps sincronizando Forgejo, Woodpecker CI (GitSecOps Buildah rootless + `gitleaks`/`trivy`), Envoy Gateway, `cloudflared`, cert-manager, VictoriaMetrics e Grafana.

## 5. Streaming de Segredos (SOPS Somente na Workstation)

Descriptografe os segredos SOPS/age localmente na workstation e transmita-os via streaming SSH para os hosts de destino sem persistir segredos descriptografados no disco em Git (incluindo `spoke-cloudflared` para publicar `app-<nome>.<dominio>` via Cloudflare Tunnel). A seção 4 já aplicou os perfis do Hub antes do provisionamento do Hub e os do Spoke depois do provisionamento do Spoke; com os dois nós no ar, reenvie todos os perfis depois de qualquer mudança:

```bash
make secrets-apply
```

## 6. Lockdown SSH Pós-Bootstrap & Verificação Final

Assim que ambos os nós apresentarem IPv4 `100.x` ativo na Tailnet, atualize `hub.host` / `spoke.host` no `config.yaml` para `hub.internal.<dominio>` / `spoke.internal.<dominio>`, fixe as host keys na Tailnet e desative a porta `22/tcp` pública:

```bash
./bin/aitown security lockdown-ssh --target all --dry-run
make lockdown-ssh
make smoke
./bin/aitown doctor
./bin/aitown status
```

Para inspecionar painéis privados (`9119`, `9120`, `8080`, `3000`, `8000`, `3001`) sem abrir portas públicas de firewall, utilize DNS da Tailnet ou túneis SSH via `aitown tunnel`.

Opcionalmente pareie o aplicativo mobile Hermes (`hermes-mobile-app-connector` no `architect-lead`) exclusivamente pela URL privada na Tailscale `https://hermes.internal.<dominio>`.

Antes de confiar em uma nova revisão do Hub ou do Spoke (e todas as noites no CI), comprove os caminhos de sandbox e de CI de ponta a ponta em uma workstation ou runner que **não** seja o Hub de produção. Eles executam o broker, o egress proxy e o gVisor reais (Hub) e um cluster kind descartável (Spoke), não fakes:

```bash
make e2e-hub     # exige Docker com o runtime gVisor `runsc` registrado; termina com código 3 caso contrário
make e2e-spoke   # exige docker, kind e kubectl
```

`make e2e-hub` usa seus próprios contêineres, rede e volumes `aitown-e2e` e nunca toca em uma stack `aitown-hub` em execução nem na configuração do daemon Docker. Veja `CONTRIBUTING.md` ("End-to-end tests") e `.github/workflows/e2e.yml`.

## 7. Endurecimento Opcional da Cloudflare e Ingress Público Pós-Bootstrap

Estas etapas opcionais da Cloudflare podem ser adiadas com segurança até que o primeiro produto público esteja pronto para publicação; todo o plano de controle Hub/Spoke opera de forma privada pela Tailnet do Headscale enquanto isso:

1. **DNSSEC e Proteção de Borda:** Ative o DNSSEC na Cloudflare (registro `DS` no registrador do domínio), *Browser Integrity Check*, regras de WAF/Rate Limiting e Cloudflare Access opcional para ambientes de staging.
2. **Cloudflare Tunnel (`cloudflared`):** Crie o túnel no Zero Trust apontando hostnames de 1º nível `app-<nome>.<dominio>` (cobertos pelo Universal SSL gratuito da Cloudflare) para o Envoy `public-gateway`, cifre o token no perfil SOPS `spoke-cloudflared`, envie via `aitown secrets apply --target spoke` e declare os rótulos em `public_app_subdomains` (`terraform.tfvars`).

## Verificar uma Release

Todo asset de release é coberto pelo `SHA256SUMS.txt`, que é assinado (cosign keyless, GitHub OIDC) e atestado (proveniência de build SLSA e SBOM). Substitua `<owner>/<repo>` pelo repositório que publicou a release e `<tag>` pela tag da release.

```bash
# 1. Baixe o binário desejado, os checksums, o bundle de assinatura e o SBOM
gh release download <tag> -R <owner>/<repo> -p 'aitown-linux-amd64' -p 'SHA256SUMS.txt' \
  -p 'SHA256SUMS.txt.sigstore.json' -p 'sbom.cdx.json' -p 'sbom.cdx.json.sigstore.json'

# 2. Verifique a assinatura do manifesto de checksums (identidade = workflow de release nessa tag)
cosign verify-blob SHA256SUMS.txt --bundle SHA256SUMS.txt.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity "https://github.com/<owner>/<repo>/.github/workflows/release.yml@refs/tags/<tag>"

# 3. Verifique o binário contra o manifesto assinado
sha256sum --ignore-missing -c SHA256SUMS.txt

# 4. Verifique a proveniência SLSA (e o atestado de SBOM) no repositório de atestados do GitHub
gh attestation verify aitown-linux-amd64 -R <owner>/<repo> \
  --signer-workflow <owner>/<repo>/.github/workflows/release.yml
gh attestation verify aitown-linux-amd64 -R <owner>/<repo> \
  --signer-workflow <owner>/<repo>/.github/workflows/release.yml \
  --predicate-type https://cyclonedx.org/bom
```

O mesmo vale para `sandbox-broker-linux-*` e `sandbox-egress-proxy-linux-*`. As imagens de container do Hub são verificadas com `make hub-images-verify` (veja [Pilha do Hub](../hub-stack.md#cadeia-de-suprimentos-das-imagens-do-hub-build-no-ci-deploy-por-digest)).

## Documentação Relacionada

- [Guia Rápido](../quickstart.md)
- [Runbook de DNS e TLS](dns-and-tls.md)
- [Runbook de Segredos](secrets.md)
- [Runbook de Recuperação](recovery.md)
