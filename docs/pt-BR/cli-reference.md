# Referência do CLI

| Comando | Finalidade |
| --- | --- |
| `aitown ssh --target hub\|products` | Abra uma sessão SSH com chaves verificadas ou execute um comando remoto. |
| `aitown secrets list\|import-file\|apply` | Gerencie os perfis do Hub criptografados na estação. |
| `aitown status --target all\|hub\|products` | Consulte serviços via SSH. `--watch` atualiza a tabela e `--strict` retorna erro se uma verificação crítica falhar. |
| `aitown provision` | Visualize e aplique um plano do Hub aprovado por hash. |
| `aitown provision init\|sync\|preflight\|config\|host-key\|tailnet` | Prepare SSH, envie arquivos versionados, confira ferramentas, edite configurações locais e cadastre hosts. |
| `aitown setup` | Configure o Hub local ou verifique e sincronize digests assinados com `hub-images-sync`. |

O CLI aceita `--config` e `--repo`. Provisionamento, status e operações de segredos oferecem saída `--json`.
