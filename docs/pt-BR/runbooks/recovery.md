# Recuperação do Hub

O timer restic do Hub salva o estado do Headscale e do Hermes. Os bancos SQLite são copiados pela API de backup online e têm a integridade verificada. Os perfis criptografados de configuração ficam na estação.

Execute `make backup-restore-drill` no Hub para restaurar em um diretório temporário e verificar as cópias. Use `KEEP=1` para guardar o resultado do teste. Para migrar da V1, recupere dos backups o estado necessário e use um diretório Hermes limpo antes de iniciar a stack V2.
