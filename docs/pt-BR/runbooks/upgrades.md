# Atualizações do Hub

Sincronize a revisão aprovada e use `aitown setup hub-images-sync --rev <sha>` no Hub para verificar os digests publicados. Revise o plano de provisionamento, aprove seu hash e confira `aitown status --target hub --strict` após a execução.

A transição da V1 exige uma janela de manutenção para desativar contêineres e unidades antigas. Preserve volumes e backups até conferir os dados. A limpeza do repositório não executa migração remota.
