[English](../../en/runbooks/bootstrap.md) | [Português](bootstrap.md)

# Bootstrap de duas VPS existentes

A workstation controla o plano de implantação, Terraform, SSH e SOPS. As duas VPS limpas com Ubuntu 26.04 LTS executam o Ansible localmente por SSH verificado. O operador deve revisar cada plano antes de o agente executá-lo. Mantenha o login inicial e o console independente do provedor disponíveis até confirmar o acesso administrativo.

## Prepare identidades e DNS

Comece a partir de um checkout limpo do commit revisado com Git, mise, OpenSSH, Docker Compose e um cliente Tailscale funcional na workstation.

```bash
mise install
make cli-build broker-build egress-proxy-build credential-gateway-build
make validate
./bin/aitown configure
```

Use a TUI para criar ou reutilizar as chaves SSH e age, informar o domínio, selecionar Hub e Spoke e revisar os arquivos gerados `.sops.yaml` e `terraform/terraform.tfvars`. Mantenha a chave privada age na workstation. Para automação, use `configure config set --derive`, `configure render` e, após revisar os arquivos, `configure render --write`.

Para descoberta opcional da Hostinger em modo de leitura, forneça `HOSTINGER_API_TOKEN` pelo ambiente a `configure provider vps` ou `configure provider sync --dry-run`. Confira a atribuição dos papéis antes de salvar. A conta inicial precisa ser root ou ter sudo sem senha. Confira a impressão digital SSH de cada servidor no console do provedor. Em scripts, use os endereços exatos da configuração nas variáveis de host e os respectivos valores `SHA256:...` nas variáveis de impressão digital.

```bash
./bin/aitown configure host-key trust --host "$HUB_HOST" --fingerprint "$HUB_FINGERPRINT"
./bin/aitown configure host-key trust --host "$SPOKE_HOST" --fingerprint "$SPOKE_FINGERPRINT"
./bin/aitown preflight
```

- **DNS gerenciado.** Exporte `CLOUDFLARE_API_TOKEN` no shell que executa plan, apply e resume (ou antes de iniciar a TUI); ele é lido do ambiente e nunca armazenado. `HOSTINGER_API_TOKEN` não é necessário enquanto `enable_hostinger=false`. O plano salvo do Terraform só pode criar, atualizar ou preservar o registro A sem proxy do Headscale apontando para o Hub. O provisionamento da Hostinger permanece desativado. Proteja o plano e o estado local como dados sensíveis.
- **DNS manual.** Defina `dns.provider=manual` e confirme que `headscale.<domínio>` resolve para o IPv4 público do Hub com proxy desativado.

## Prepare o acesso e o firewall do provedor

Faça isso antes do host init ou do primeiro `configure apply`.

- **Chave pública SSH.** Instale `~/.ssh/aitown_ed25519.pub` (ou a parte pública do `ssh.key_path` configurado) na conta inicial (`hub.ssh_user` / `spoke.ssh_user`, `root` por padrão) das **duas** VPS, pelo painel ou console do provedor, ou com `ssh-copy-id`. Todo comando conecta com `BatchMode=yes` e somente essa chave, então o SSH nunca pede senha. Se a chave tiver passphrase, carregue-a antes no `ssh-agent`. Depois o host init instala a mesma chave para `ops`.
- **Firewall do provedor no Spoke.** Libere somente `22/tcp` na entrada até o fechamento do SSH e depois feche também. **Nunca exponha `443/tcp` publicamente no Spoke.** O ServiceLB do K3s publica o `internal-gateway` privado na porta 443 do nó por DNAT. Esse tráfego passa pela chain `forward` do nftables, que aceita tráfego para a rede do cluster, então as regras de `input` do host não o bloqueiam. Isso decorre do template de firewall e dos manifestos distribuídos; não foi reproduzido em um nó real.
- **Firewall do provedor no Hub.** Libere `22/tcp` até o fechamento, além de `443/tcp` e `3478/udp`.

## Prepare o GitOps e os perfis criptografados

O repositório privado do GitOps precisa estar acessível antes da reconciliação do Spoke. Para renderizar e enviar o overlay privado sem tocar nesta árvore Git, execute `./bin/aitown gitops publish --create-private --repo-url "$GITOPS_URL" --json` (ou renderize manualmente com `gitops render --out "$OVERLAY_DIR"`). Ele gera `spoke/policies`, `spoke/admission` e `spoke/clusters/main` com domínios reais, verifica ausência de `example.com`/segredos, faz push para `main` e grava a URL limpa em `setup-state.yaml`. Use HTTPS na porta 443 com uma credencial de leitura em `spoke-argocd-repo`. Nunca inclua tokens na URL.

**Somente Tailnet ou Cloudflare Tunnel.** Implantações somente Tailnet não usam nenhuma flag extra: o `cloudflared` fica com zero réplicas. Para usar o túnel, publique com `gitops publish --cloudflared` e passe `--cloudflared` para `release next` e `configure secrets init` (perfil `spoke-cloudflared`). Uma publicação posterior sem a flag mantém a escolha publicada; `--cloudflared=false` desliga o túnel. O `gitops render` não tem essa flag e sempre renderiza zero réplicas.

Na TUI (`./bin/aitown configure` -> Hub -> **Configure Wave-1 secrets (guided wizard)**), ou em um terminal interativo local (TTY) com `./bin/aitown configure secrets init --bootstrap --gitops-repo "$GITOPS_URL"`, o AI Town coleta automaticamente os cinco digests assinados de `Hub Images`, gera `hub-core` em memória, explica onde obter cada credencial, permite escolher **Cloudflare R2** (derivando os caminhos Restic `s3:https://<account-id>.r2.cloudflarestorage.com/<bucket>/{hub,spoke-forgejo,spoke-k3s,spoke-woodpecker}` e `AWS_DEFAULT_REGION=auto`) ou S3 genérico, e criptografa os perfis da 1ª onda em SOPS+age. Qualquer agente ou script pode rodar `./bin/aitown release next --json` a cada passo para obter a próxima ação obrigatória (`agent`, `operator_terminal` ou `human_approval`).

Para uso manual/em lote, siga o [runbook de segredos](secrets.md) e os modelos de `secrets/examples/` (`secrets list`, `import-file`, `prepare --stdin [--bootstrap]`), sempre validando depois com simulação:

```bash
./bin/aitown configure secrets list
./bin/aitown configure secrets init --bootstrap --gitops-repo "$GITOPS_URL"
./bin/aitown configure secrets apply --target all --dry-run --json
```

- Inclua em `hub-core` os valores de `AITOWN_IMAGE_PREFIX`, `AITOWN_REPOSITORY` e os cinco digests de imagens assinadas obtidos no workflow Hub Images revisado. O Hub verifica as assinaturas e a proveniência antes do download.
- Mantenha os tokens de forge por papel e a senha do dashboard em `hub-hermes-env`. Coloque as chaves de API dos LLMs e credenciais de Telegram, Woodpecker e Firecrawl exclusivamente em `hub-credential-gateway`. Consulte o [ADR-0010](../adr/ADR-0010-credential-gateway-hermes-egress.md).
- Use credenciais de backup separadas e confirme o acesso aos destinos. Nunca envie arquivos descriptografados aos agentes.

**Primeira instalação sem credenciais do Forgejo.** `--bootstrap` adia `hub-hermes-env`, `spoke-woodpecker` e `spoke-renovate`, portanto a primeira execução aprovada da infraestrutura para em `awaiting-forge-credentials`. Após o Forgejo ficar acessível, abra `./bin/aitown configure` -> Spoke -> **Provision Forgejo bots & Wave-2 secrets** (ou execute `./bin/aitown configure secrets bootstrap-forgejo` no seu TTY, com `--via-ssh-port-forward` se necessário — ambos criam os 4 bots segregados e o app OAuth2 do Woodpecker via API e criptografam a 2ª onda), gere novo plano e obtenha aprovação antes de retomar. Conclua a verificação antes de fechar o SSH público ou liberar a release.

`--bootstrap` pertence somente a `configure secrets init` e `configure secrets prepare`. `configure plan`, `apply` e `resume` não têm essa flag: eles detectam sozinhos os perfis adiados.

## O que a aprovação da implantação cobre

1. Verificar as duas VPS e aplicar o plano aprovado de DNS gerenciado quando aplicável. Estabelecer o login administrativo e sincronizar o commit aprovado em `/opt/aitown`.
2. Instalar as ferramentas, a proteção inicial, o nftables e o Tailscale nos **dois** nós antes da adesão.
3. Transmitir os perfis do Hub e iniciar o Headscale. O estado inicial `awaiting-tailnet` é esperado. Ingressar Hub, Spoke e workstation na Tailnet, fixar cada identidade SSH privada e atualizar os endereços criptografados do Hub.
4. Concluir o Hub e preparar as ferramentas do sandbox. Se o Hub ainda aguardar a Tailnet, a instalação da stack do Spoke ficará bloqueada.
5. Instalar K3s, namespaces e Argo CD, transmitir os perfis do Spoke e aguardar a reconciliação do GitOps e a saúde dos serviços. Manter o SSH público disponível até a segunda aprovação.

## Aprove a implantação

Execute os comandos na workstation, na raiz do repositório. Na TUI, escolha **Deploy both existing servers** para revisar o mesmo plano. Para automação, defina `GITOPS_URL` com a URL HTTPS privada sem credenciais. O operador deve revisar o commit, os nós, as impressões digitais, a mudança de DNS, o repositório privado e as ações. Preencha `DEPLOY_HASH` com os 64 caracteres do SHA-256 de `Approval.Hash` somente após a aprovação.

```bash
./bin/aitown configure plan --gitops-repo "$GITOPS_URL" --json
```

```bash
./bin/aitown configure apply --gitops-repo "$GITOPS_URL" --approve-plan "$DEPLOY_HASH" --json
./bin/aitown configure verify --json
./bin/aitown security audit --full --json
```

Se houver interrupção, consulte `./bin/aitown configure status --json`, corrija a causa e execute novamente `configure plan`. Revise o novo plano antes de usar o hash completo dele. Mantenha a mesma URL do repositório privado.

```bash
./bin/aitown configure resume --gitops-repo "$GITOPS_URL" --approve-plan "$DEPLOY_HASH" --json
```

## Aprove o fechamento do SSH público separadamente

Mantenha o console do provedor disponível. A prévia se conecta pela Tailnet e inspeciona as duas políticas preparadas. Revise os usuários administrativos, as impressões digitais fixadas, os IPs da Tailnet e os hashes das políticas antes de autorizar a segunda operação.

```bash
./bin/aitown security lockdown-ssh --target all --dry-run --json
```

Defina `SSH_HASH` com o valor completo do campo `hash` na raiz da prévia. Use esta aprovação separada somente após os dois nós passarem nas verificações.

```bash
./bin/aitown security lockdown-ssh --target all --approve-plan "$SSH_HASH" --json
./bin/aitown release check --json
```

A prévia lê `/etc/aitown-nftables-tailnet.conf` por SSH pela Tailnet e confere o sudo sem senha. O executor aplica a política de firewall provisoriamente em um nó por vez, arma a **reversão em 120 segundos** e exige nova sessão administrativa privada antes de persistir a alteração. A CLI registra a rota da Tailnet em cada nó confirmado.

Execute `release check` depois de fechar os dois nós. Quando passa, ele registra o fechamento em `setup-state.yaml`, e o `release next` avança para os testes de restauração. O comando de lockdown sozinho não registra isso. A verificação exige uma prova de worker gVisor com menos de 24 horas; se for mais antiga, o `release next` pede antes um `configure resume`.

Se a conexão falhar, pare e confira cada nó de forma independente. Aguarde 120 segundos para recuperação do host afetado se a recuperação automática não tiver sido confirmada. Consulte o console do provedor antes de tentar novamente. Um nó confirmado anteriormente pode permanecer com o SSH público fechado. Resolva a causa, gere nova prévia e obtenha nova aprovação.

## Logins de modelos e Telegram após a implantação

A configuração ativa da factory no Hub usa 4 provedores: `openai-codex` (OAuth do ChatGPT) mais `MINIMAX_API_KEY`, `ZAI_API_KEY` (Z.AI Coding Plan `/api/coding/paas/v4`) e `KILOCODE_API_KEY` injetadas pelo `hub-credential-gateway`. O `architect-lead` usa `openai-codex` → `minimax` → `zai` → `kilocode`; o `engineer` usa `openai-codex` → `minimax`; e o `reviewer` usa `zai` → `kilocode` (`xiaomi/mimo-v2.6-pro` / `qwen/qwen3.8-flash`), mantendo as famílias de modelos estritamente disjuntas. Os conectores `google` e `claude-subscription-directsdk-experimental` continuam instalados para uso opcional futuro. Abra um shell no Hub com `./bin/aitown ssh --target hub`, faça login no `openai-codex` (e opcionalmente Claude/Google/Nous se reativá-los depois) e reexecute o instalador da factory para os perfis de papel receberem as sessões:

```bash
sudo docker exec -it aitown-hermes hermes auth add openai-codex
# Conectores opcionais (mantidos instalados, fora das cadeias de fallback ativas):
# sudo docker exec -it aitown-hermes claude auth login
# sudo docker exec -it aitown-hermes hermes auth add google-ai-ultra
# sudo docker exec -it aitown-hermes hermes auth add nous
cd /opt/aitown && sudo docker compose -f hub/compose.yaml run --rm hermes-bootstrap
sudo docker restart aitown-hermes
```

Configure `MINIMAX_API_KEY`, `ZAI_API_KEY` e `KILOCODE_API_KEY` em `hub-credential-gateway` (`./bin/aitown configure secrets apply --target hub`); deixe `ANTHROPIC_API_KEY` e `GOOGLE_API_KEY` vazias caso use assinaturas diretas Claude Pro/Max ou Google AI Ultra depois. Observe que, se `secrets/hub-core.sops.yaml` foi gerado antes de `aitown-hermes` incluir `/usr/local/bin/claude`, faça commit e push para o workflow `Hub Images` construir e assinar a nova imagem e atualize `AITOWN_HERMES_DIGEST` em `hub-core` antes da implantação. Esses passos interativos de OAuth não foram exercitados em um Hub real: confirme que cada papel responde a uma tarefa.

**Telegram.** Autorize sua conta antes de esperar respostas. Adicione `TELEGRAM_ALLOWED_USERS` (ids numéricos de usuário separados por vírgula) em `stringData` com `sops secrets/hub-hermes.sops.yaml` (criado pelo `bootstrap-forgejo`) e execute `./bin/aitown configure secrets apply --target hub`. Depois, no Hub, restaure as variáveis geradas e recrie o Hermes:

```bash
cd /opt/aitown && sudo make hub-env-sync && sudo docker compose -f hub/compose.yaml up -d --no-build --pull never hermes
```

A alternativa é o pareamento: envie uma mensagem ao bot e aprove o código com `sudo docker exec -it aitown-hermes hermes pairing approve telegram <código>`. Os dois comportamentos são do Hermes Agent upstream e não foram verificados aqui. As notificações de Kanban do plugin da factory leem `TELEGRAM_ALLOWED_USERS` e `TELEGRAM_HOME_CHANNEL` dos arquivos `.env` dentro de `hermes-home`, então podem precisar dos valores também lá.

## Reúna evidências para a release

Exija `verified: true` de `release check`. A verificação cobre a auditoria estática, a operação dos serviços, os testes de prontidão e o fechamento ativo e persistente do SSH público. Guarde os resultados da CI e execute os testes abaixo em ambientes isolados com as ferramentas necessárias. O teste do Hub exige Docker com gVisor registrado. O do Spoke exige Docker, kind e kubectl.

```bash
make security-scan
make factory-test factory-eval
make e2e-hub
make e2e-spoke
```

Conclua os [testes de restauração dos backups](recovery.md) para os dois papéis em diretórios isolados via `./bin/aitown release drill --target all --json` (que registra os timestamps verificados em `setup-state.yaml`). Confira o SSH privado e a persistência do firewall após uma reinicialização controlada e nova convergência. Use `./bin/aitown tunnel` para acessar os painéis privados. A exposição pública de produtos é uma mudança separada descrita em [Exposição de Produtos](../exposing-products.md).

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
