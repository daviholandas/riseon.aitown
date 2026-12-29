# Atualizações do Bright

Coloque a revisão aprovada no Bright e use `aitown setup bright-images-sync --rev <sha>` no Bright para verificar os digests publicados. Na fase 1, rode de novo `nodes/bright/ansible/playbook.yml` a partir da revisão aprovada e confira `aitown status --target bright`.

A transição da V1 exige uma janela de manutenção para desativar contêineres e unidades antigas. Preserve volumes e backups até conferir os dados. A limpeza do repositório não executa migração remota.
