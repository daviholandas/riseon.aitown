[English](../../en/adr/ADR-0012-guided-setup-tui.md) | [Português](ADR-0012-guided-setup-tui.md)

# ADR-0012: TUI de Setup Guiado (`aitown configure`) e Configuração Derivada Gerada

> **Nota (V2):** os nós agora se chamam `bright` (VPS 1, antes "Hub") e `handover` (VPS 2, antes "Spoke" ou "nó de produtos"). Este registro mantém os nomes da época.

- **Status:** Aceito
- **Escopo:** Experiência do operador no primeiro uso, política de dependências Go, arquivos de configuração gerados
- **Substitui:** a decisão 2 da [ADR-0005](ADR-0005-absorbed-factory-governance.md) (apenas a restrição de dependências, e só para `aitown configure`)

## Contexto

Subir a workstation, o Hub e o Spoke exigia editar à mão `config.yaml`, `terraform.tfvars` e `.sops.yaml`, copiar fingerprints SSH e IPs da tailnet entre comandos e rodar o provisionamento do Hub duas vezes. Os mesmos valores (domínio, IPs, chave pública SSH, recipient age) eram digitados em vários lugares. A TUI removida pela ADR-0005 era um visualizador de status que duplicava lógica do CLI; tem propósito diferente de um assistente de configuração de primeiro uso.

## Decisão

1. **`aitown configure` é um assistente de terminal guiado e retomável**, construído sobre a stack Charm (`bubbletea`, `bubbles`, `lipgloss`, `huh`). As versões ficam fixadas em `go.mod`/`go.sum` e são verificadas contra o OSV (`govulncheck`, `osv-scanner`) no `make validate`; atualizações exigem varredura limpa.
2. **Separação estrita.** O motor (`internal/setup`) não depende de terminal e é o único código que lê ou escreve arquivos. A TUI (`internal/setup/tui`) é o único pacote que pode importar a stack Charm. `aitown status`, `preflight` e os demais comandos continuam só com stdlib e `--json`.
3. **Paridade não interativa.** Sem TTY, ou com `--non-interactive`, `aitown configure` se comporta como `setup status` e `setup render`, de modo que CI e agentes nunca são forçados a passar pela TUI.
4. **`config.yaml` é a fonte única da verdade.** `terraform/terraform.tfvars` e `.sops.yaml` são 100% gerados, começam com o cabeçalho `DO NOT EDIT: managed by aitown` e a divergência é reportada. Um arquivo existente não gerenciado é um conflito e nunca é sobrescrito sem force explícito.
5. **Segredos são efêmeros no assistente.** Os tokens do Hostinger e do Cloudflare são digitados em campos mascarados, mantidos só em memória, nunca gravados em disco, logs, estado ou argv, e nunca reexibidos. A chave privada age nunca é lida; só o recipient público é extraído. O arquivo de estado retomável não contém segredos.
6. **A confiança continua humana.** Fingerprints de host SSH são confirmados digitando o valor mostrado no console do provedor; o assistente nunca confirma sozinho. Um fingerprint confirmado é reutilizado para o endereço da tailnet do mesmo nó.
7. **A aprovação do plano é preservada.** `--dry-run` mais `--approve-plan <hash>` continuam obrigatórios em execuções não interativas; a TUI mostra o diff e exige confirmação explícita.

## Consequências

- Menos edições manuais e um único lugar para mudar um valor; arquivos derivados não divergem em silêncio.
- Mais pacotes Go de terceiros para auditar (stack Charm e módulos transitivos), contidos em um pacote e cobertos pelos scanners de vulnerabilidade existentes.
- Documentação, `AGENTS.md` e a referência do CLI são atualizados; `docs/en` e `docs/pt-BR` permanecem 1:1.

## Emenda: superfície de comandos

A CLI é plana e descobrível: todo comando aparece em `aitown --help`, em grupos por tarefa, e **nenhum é oculto** (um teste falha se algum for).

- **Configurar:** `configure` (TUI) e, para scripts e CI, seus subcomandos `configure config|provider|host-key|tailnet|secrets`.
- **Implantar:** `provision` (com `provision init` e `provision sync` para o primeiro acesso e o envio do repositório) e `setup --role`.
- **Verificar:** `status` (`--strict` substitui o `doctor`; `--watch`), `preflight`, `smoke`, `security`.
- **Acessar:** `ssh`, `tunnel`, `kubeconfig`.
- **Factory e GitOps:** `factory sync|verify`, `gitops`, `repo`.
- **Ferramentas:** `skills` (`skills capabilities`, `skills install`).

Removidos por redundância: `init` (`configure`, ou `configure config set --derive` sem terminal), `doctor` (`status --strict`), `kctl` (`ssh --target spoke -- sudo k3s kubectl ...`), `credentials`, `factory status`, `factory mode` (só existe um modo) e `provider login`. Os dois últimos seguem a decisão 5: o aitown nunca guarda um token de provedor, o `credentials.env` deixou de existir e o token vem do ambiente do único comando que precisa dele ou do prompt só-memória da TUI.
