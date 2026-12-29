# Atualizações do Bright

Sincronize a revisão aprovada e use `aitown setup bright-images-sync --rev <sha>` no Bright para verificar os digests publicados. Revise o plano de provisionamento, aprove seu hash e confira `aitown status --target bright --strict` após a execução.

A transição da V1 exige uma janela de manutenção para desativar contêineres e unidades antigas. Preserve volumes e backups até conferir os dados. A limpeza do repositório não executa migração remota.
