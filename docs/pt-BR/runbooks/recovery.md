# Recuperação do Bright

O timer restic do Bright salva o estado do Headscale, Caddy, Hermes home e dispatcher (`factory.db`, `dispatcher.json`,
`before-database/` e `factory-before-update.db`). Os bancos SQLite são copiados pela API de backup online
(`sqlite3 .backup`, excluindo `-wal`, `-shm` e `-journal`) e têm a integridade verificada. Os segredos criptografados e
o inventário ficam na estação.

Execute `make backup-restore-drill` no Bright para restaurar em um diretório temporário e verificar as cópias. Use
`KEEP=1` para guardar o resultado do teste. Tanto o teste quanto a restauração do nó falham com mensagem clara quando
`dispatcher-state/dispatcher.json` traz o aviso de mudança (`{"moved_to":"factory.db"}`) e `factory.db` está ausente,
falha em `PRAGMA integrity_check;` ou não tem a linha `meta.imported`. Snapshots JSON anteriores ao banco continuam
aceitos. Arquivos antigos `-wal`, `-shm` e `-journal` são removidos ao lado dos bancos restaurados.

Para reconstruir uma VPS Bright perdida a partir do zero usando o último backup diário:

```sh
export SOPS_AGE_KEY_FILE=/path/to/operator/keys.txt
aitown node install bright --restore
```

O comando recusa executar em um servidor que já possua estado do Headscale. Ele exibe o ID, a data e o host do snapshot
e exige confirmação de que o servidor antigo está desligado (duas cópias do mesmo estado do Headscale nunca devem rodar
juntas). Ele restaura `headscale-data`, `caddy-data`, `hermes-home` e `dispatcher-state` diretamente no host usando o
contêiner restic fixado por digest e o arquivo `backup/.env` somente root (nunca em argumentos de processo), verifica as
chaves obrigatórias e todos os bancos SQLite antes de iniciar os serviços, renomeia `headscale-data/db.sqlite` por
último para que uma restauração interrompida possa ser repetida com segurança e remove a entrada antiga do `bright`
para que o novo servidor assuma `100.64.0.1`.

## Recuperação e reversão do banco da fábrica

- **`factory.db` danificado ou ausente:** Pare o despachante, guarde uma cópia do arquivo corrompido, remova
  `factory.db-wal`/`factory.db-shm` antigos e restaure `factory.db` do último backup verificado (ou de
  `factory-before-update.db` se a falha aconteceu durante uma migração de esquema).
- **`factory.db` mais novo:** Suba a imagem mais nova do despachante que gravou o banco, ou restaure um backup anterior
  à atualização.
- **Volta para uma versão anterior ao banco:** O Bright não tem reversão automática de imagem nem de estado. Um
  despachante antigo recusa `dispatcher.json` com `{"moved_to":"factory.db"}` (`invalid dispatcher state`). Se a
  atualização falhou logo após a primeira importação e nenhuma mudança ocorreu depois, pare o despachante, guarde
  `factory.db` à parte, copie os arquivos de `before-database/` de volta para
  `/var/lib/docker/volumes/aitown-bright_dispatcher-state/_data/`, remova `factory.db*`, ajuste dono `1000:1000` e modo
  `0600`, e execute `aitown node install bright --rev <sha-antigo> --allow-downgrade`. Qualquer mudança feita após a
  importação existe apenas em `factory.db`.

Medido no laboratório de VMs (`nodes/bright/tests/vm-new-test.sh`): `140 s` para retomar uma restauração interrompida
(`322 s` no total incluindo boot da VM, interrupção durante a cópia e recusa sem `--restore`), com todos os quatro
volumes restaurados, todos os nós mantendo nomes e endereços e o `handover` reconectando automaticamente.
