# Início rápido

1. Instale as ferramentas da estação com `mise install` e compile o CLI com `make cli-build`.
2. Execute `aitown provision config set --derive domain=<domínio> bright.host=<bright> handover.host=<produtos>` e ajuste os caminhos de SSH conforme necessário.
3. Confira cada chave do host contra a impressão digital do console com `aitown provision host-key trust`. Siga o [procedimento de bootstrap](runbooks/bootstrap.md) para inicializar o Bright.
4. Aplique os [perfis de segredos do Bright](runbooks/secrets.md) e execute `aitown provision --dry-run --json` para obter o hash de aprovação. Aplique com `--approve-plan <hash>` e confira `aitown status --target bright --strict`.
