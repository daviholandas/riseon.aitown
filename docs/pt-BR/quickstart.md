[English](../en/quickstart.md) | [Português](quickstart.md)

# Início rápido com duas VPS existentes

Comece na workstation com um checkout Git limpo e revisado. A workstation controla SSH, DNS e SOPS. Cada VPS executa o Ansible localmente sob supervisão da CLI. A configuração guiada mantém desativadas a criação, substituição e exclusão de VPS.

## Prepare a workstation

- Use duas VPS limpas com Ubuntu 26.04 LTS. Reserve 2 vCPU, 8 GB de RAM e 100 GB de disco para o Hub e 4 vCPU, 16 GB de RAM e 200 GB de disco para o Spoke.
- Instale Git, mise, OpenSSH, Tailscale e Docker com Compose. Use um login SSH inicial com root ou sudo sem senha e tenha acesso aos consoles do provedor.
- Prepare um repositório GitOps privado acessível com o overlay renderizado e acesso HTTPS de leitura para o Argo CD.
- Instale a chave pública da workstation (`~/.ssh/aitown_ed25519.pub`) na conta inicial das duas VPS antes do host init ou da primeira implantação. O SSH roda em `BatchMode` e nunca pede senha.
- No firewall do provedor, libere somente `22/tcp` no Spoke até o fechamento do SSH e nunca exponha `443/tcp` publicamente nele. O Hub também precisa de `443/tcp` e `3478/udp`. Veja [o runbook de bootstrap](runbooks/bootstrap.md#prepare-o-acesso-e-o-firewall-do-provedor).

```bash
mise install
make cli-build
./bin/aitown security audit --static --json
./bin/aitown release next --json
./bin/aitown configure
```

Qualquer agente de IA ou operador pode executar `./bin/aitown release next --json` a cada passo para obter a ação determinística exata (`agent`, `operator_terminal` ou `human_approval`).

Na interface guiada, confirme o papel de cada VPS e confira a impressão digital SSH no console do provedor. Mantenha a chave privada age na workstation. Para DNS gerenciado, exporte `CLOUDFLARE_API_TOKEN` no shell da workstation antes de iniciar a TUI ou executar `configure plan`, `apply` ou `resume`. Com DNS manual, aponte o registro `headscale.<domínio>` sem proxy para o Hub.

Publique o overlay GitOps privado fora do repositório (`./bin/aitown gitops publish --create-private --repo-url "$GITOPS_URL" --json`) e então criptografe `hub-core` e os perfis da 1ª onda diretamente pela TUI guiada (`./bin/aitown configure` -> Hub -> **Configure Wave-1 secrets (guided wizard)**, com instruções por campo e suporte nativo a bucket **Cloudflare R2**) ou pelo equivalente TTY na CLI sem montar JSON/YAML à mão:

```bash
./bin/aitown configure secrets init --bootstrap --gitops-repo "$GITOPS_URL"
```

Consulte o [runbook de bootstrap](runbooks/bootstrap.md) para uso manual de `configure secrets prepare --stdin`, digests das imagens, credenciais e recuperação.

Somente Tailnet é o padrão e não exige flag (no assistente Wave-1 da TUI, mantenha `Enable Cloudflare Tunnel` em No; na CLI, omita `--cloudflared`). Com Cloudflare Tunnel, passe `--cloudflared` para `release next`, `gitops publish` e `configure secrets init` (ou selecione Yes dentro do assistente Wave-1 na TUI). `--bootstrap` existe apenas em `configure secrets init` e `prepare`, não em `configure plan`, `apply` ou `resume`.

**Primeira instalação sem credenciais do Forgejo.** `--bootstrap` adia `hub-hermes-env`, `spoke-woodpecker` e `spoke-renovate`, então a primeira execução aprovada para em `awaiting-forge-credentials`. Com o Forgejo ativo, abra `./bin/aitown configure` -> Spoke -> **Provision Forgejo bots & Wave-2 secrets** (ou execute `./bin/aitown configure secrets bootstrap-forgejo` no seu TTY — ambos criam os 4 bots segregados e o app OAuth2 do Woodpecker via API e criptografam a 2ª onda), gere novo plano e aprove a retomada. Conclua a verificação antes de fechar o SSH público ou liberar a release.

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
./bin/aitown release drill --target all --json
./bin/aitown release check --json
```

Cada nó tem um temporizador de reversão de 120 segundos enquanto a CLI confirma novo acesso administrativo pela Tailnet. `release drill` dispara os backups iniciais e verifica a integridade SQLite de restauração em área temporária, enquanto a verificação de release cobre a operação dos serviços e o fechamento do SSH público. Exija também CI aprovada e testes ponta a ponta no Hub e no Spoke antes da release.
Um `release check` aprovado também registra o fechamento, para o `release next` avançar.

Após a implantação, faça o login das assinaturas da factory (`openai-codex`, `claude auth login`, `google-ai-ultra` e `nous`) e autorize sua conta no Telegram: veja [Logins de modelos e Telegram](runbooks/bootstrap.md#logins-de-modelos-e-telegram-após-a-implantação).
