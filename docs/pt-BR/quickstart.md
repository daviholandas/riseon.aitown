[English](../en/quickstart.md) | [Português](quickstart.md)

# Início rápido com duas VPS existentes

Comece na workstation com um checkout Git limpo e revisado. A workstation controla SSH, DNS e SOPS. Cada VPS executa o Ansible localmente sob supervisão da CLI. A configuração guiada mantém desativadas a criação, substituição e exclusão de VPS.

## Prepare a workstation

- Use duas VPS limpas com Ubuntu 26.04 LTS. Reserve 2 vCPU, 8 GB de RAM e 100 GB de disco para o Hub e 4 vCPU, 16 GB de RAM e 200 GB de disco para o Spoke.
- Instale Git, mise, OpenSSH, Tailscale e Docker com Compose. Use um login SSH inicial com root ou sudo sem senha e tenha acesso aos consoles do provedor.
- Prepare um repositório GitOps privado acessível com o overlay renderizado e acesso HTTPS de leitura para o Argo CD.

```bash
mise install
make cli-build
./bin/aitown security audit --static --json
./bin/aitown configure
```

Na interface guiada, confirme o papel de cada VPS e confira a impressão digital SSH no console do provedor. Mantenha a chave privada age na workstation. Para DNS gerenciado, forneça `CLOUDFLARE_API_TOKEN` no ambiente da workstation antes de iniciar a TUI ou executar os comandos abaixo. Com DNS manual, aponte o registro `headscale.<domínio>` sem proxy para o Hub.

Consulte `./bin/aitown configure secrets list` e prepare todos os perfis criptografados exceto `spoke-cloudflared`, necessário apenas para Cloudflare Tunnel. Consulte o [runbook de bootstrap](runbooks/bootstrap.md) para digests das imagens, credenciais e recuperação.

Após preparar `hub-core`, consulte os dados pendentes com `./bin/aitown configure secrets prepare --json`. Encaminhe por pipe um objeto JSON privado que associe cada perfil aos respectivos pares de chave e valor para `./bin/aitown configure secrets prepare --stdin --json`. Mantenha os valores fora dos argumentos dos comandos, logs e conversas.

**Primeira instalação sem credenciais do Forgejo.** Acrescente `--bootstrap` ao comando que lê a entrada padrão para adiar `hub-hermes-env`, `spoke-woodpecker` e `spoke-renovate`. Quando esses perfis faltam, a primeira execução aprovada da infraestrutura para com credenciais pendentes. Após a disponibilidade do Forgejo, forneça os valores restantes sem `--bootstrap`, gere novo plano e obtenha aprovação antes de retomar. Conclua a verificação antes de fechar o SSH público ou liberar a release.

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

Cada nó tem um temporizador de reversão de 120 segundos enquanto a CLI confirma novo acesso administrativo pela Tailnet. A verificação de release cobre a operação dos serviços e o fechamento do SSH público. Exija também CI aprovada, testes ponta a ponta no Hub e no Spoke e restauração de backups comprovada antes da release.
