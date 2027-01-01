# Referência do CLI

| Comando | Finalidade |
| --- | --- |
| `aitown ssh --target bright\|handover` | Abra uma sessão SSH com chaves verificadas ou execute um comando remoto. |
| `aitown secrets list\|import-file` | Liste ou criptografe perfis legados da Bright na estação. |
| `aitown status --target all\|bright\|handover` | Consulte serviços via SSH. `--watch` atualiza a tabela e `--strict` retorna erro se uma verificação crítica falhar. |
| `aitown provision config\|host-key\|tailnet` | Edite configurações da estação, confie em chaves de host e alterne entre endereços públicos e da Tailnet. |
| `aitown setup bright-images-sync` | Resolva e verifique os digests das imagens da Bright com a chave pública Cosign fixada. |
| `aitown agent status\|login\|logout` | Mostre os logins do Claude Code, Codex, omp e agy na Bright, entre pela tela do próprio programa ou remova um login. Nenhuma credencial é exibida. |

O CLI aceita `--config` e `--repo`. Status e operações de segredos oferecem saída `--json`. Ele não instala nada: os nós são instalados pelos seus playbooks Ansible.
