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

Grave sua configuração local de operador (`~/.config/aitown/config.yaml`) a partir de flags. Informe o domínio uma única vez: o domínio interno, as URLs do Headscale e do Forgejo e os nomes dos nós são derivados dele. `--hub-host` e `--spoke-host` são os endereços da primeira conexão SSH (os IPs públicos do Hub de 2 vCPU / 8 GB e do Spoke de 4 vCPU / 16 GB; a seção 6 os troca pelos nomes da tailnet) e `--ssh-user` é o usuário que o provedor criou na VPS nova (em geral `root`; o `host init` cria o `ops` e troca a configuração para ele). Num terminal, o `aitown init` sem flags pergunta esses valores.

Com uma conta Hostinger você não precisa digitar os endereços nem os ids das VPS. Registre o token da API uma vez, no seu próprio terminal, e deixe o `init` ler as duas VPS da conta:

```bash
./bin/aitown provider login hostinger          # prompt oculto; verificado na API e só então guardado (0600) em credentials.env
./bin/aitown init --domain <dominio> --discover --ssh-user root
./bin/aitown config set dns.zone_id=<zona> forge.org=<org>   # os que você usa
./bin/aitown preflight
```

Sem token da Hostinger (ou com outro provedor de VPS), informe os endereços você mesmo:

```bash
./bin/aitown init --domain <dominio> --hub-host <ip-do-hub> --spoke-host <ip-do-spoke> --ssh-user root
./bin/aitown config set provider.hub_vps_id=<id> provider.spoke_vps_id=<id> dns.zone_id=<zona> forge.org=<org>   # os que você usa
```

Como a descoberta decide qual VPS é o Hub e qual é o Spoke: os ids já informados (`--hub-vps-id`, `--spoke-vps-id` ou a configuração) vencem; senão, um nome de host com `hub` ou `spoke`; senão, a única VPS que sobra quando um dos papéis já é conhecido. Quando ainda não dá para saber (duas VPS parecidas), ela pergunta num terminal e falha sem um: nunca adivinha, porque Hub e Spoke trocados são caros de desfazer. VPS destruídas são ignoradas e uma VPS sem IPv4 é recusada. O `aitown provider vps` mostra o que a conta tem e o `aitown provider sync [--dry-run]` atualiza ids e IPs públicos depois; um nó que já tem IP da tailnet registrado mantém o host, porque o `tailnet switch` já o moveu.

O token nunca é argumento de linha de comando, nunca é impresso e nunca vai para o `config.yaml`. Ele fica em `credentials.env`, ao lado da configuração (modo `0600`, texto puro em repouso: proteja a conta da estação e a criptografia do disco de acordo, e revogue o token no painel da Hostinger se a estação for perdida). Um `HOSTINGER_API_TOKEN` já presente no ambiente vence o arquivo. O `aitown preflight` informa onde o token foi encontrado (nunca o valor). Rode o `provider login` você mesmo, não por um assistente: assim um agente de IA pode chamar `aitown init --discover` ou `aitown provider sync` e usar o token guardado sem nunca vê-lo. O Terraform lê `HOSTINGER_API_TOKEN` do próprio ambiente; exporte-o você mesmo nessa etapa (o `credentials.env` não foi feito para ser usado com `source`).

O `aitown init` nunca sobrescreve um arquivo existente sem `--force`. O `aitown config show` imprime o arquivo e o `aitown config set chave=valor ...` altera valores avulsos por chave com pontos (`hub.host`, `ssh.key_path`, ...), gravando só quando o resultado é válido. Nenhum passo deste runbook exige um editor de texto no `config.yaml`.

Garanta que `headscale.<dominio>` (`A`/`AAAA`, `proxied=false`) esteja ativo no DNS da Cloudflare (os registros `hub.*` e `spoke.*` permanecem privados no Split-DNS do Headscale a menos que `expose_node_dns_records = true` seja ativado explicitamente para bootstrap).

## 3. Fixação de Identidade de Host & Endurecimento Inicial

Nunca confie em Trust On First Use (TOFU). Obtenha a impressão digital da host key SSH de cada servidor fora de banda pelo console do seu provedor VPS e fixe-a no `known_hosts` local:

```bash
./bin/aitown host-key trust --host <hub-host> --fingerprint SHA256:<hub-fp>
./bin/aitown host-key trust --host <spoke-host> --fingerprint SHA256:<spoke-fp>
```

Provisione a infraestrutura base (estado Terraform sem backend conforme aplicável), execute a inicialização do host (`aitown host init`, criando o usuário sudo unificado `ops` e depois trocando `hub.ssh_user` / `spoke.ssh_user` para ele no `config.yaml`) e valide a fronteira SSH antes de rodar a convergência Ansible. Caso o repositório base seja público, renderize um overlay GitOps privado mantendo seu domínio real fora do Git público:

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

Assim que ambos os nós apresentarem IPv4 `100.x` ativo na Tailnet (o `aitown tailnet join` grava cada um em `hub.tailscale_ip` / `spoke.tailscale_ip`), rode `aitown tailnet switch`. Ele troca `hub.host` / `spoke.host` por `hub.internal.<dominio>` / `spoke.internal.<dominio>` só quando os dois nós têm endereço registrado e cada nome resolve, a partir da workstation, exatamente para esse endereço (`--skip-dns-check` dispensa a consulta). Ele não confia em nenhuma chave: fixe você mesmo antes as host keys da Tailnet (os nós mantêm as host keys que você já verificou, então os fingerprints são os do console do provedor), depois troque e desative a porta `22/tcp` pública:

```bash
./bin/aitown host-key trust --host hub.internal.<dominio> --fingerprint SHA256:<hub-fp>
./bin/aitown host-key trust --host spoke.internal.<dominio> --fingerprint SHA256:<spoke-fp>
./bin/aitown tailnet switch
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
