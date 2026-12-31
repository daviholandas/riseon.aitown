# Recuperação do Bright

O timer restic do Bright salva o estado do Headscale, Caddy, Hermes home e dispatcher. Os bancos SQLite são copiados pela
API de backup online e têm a integridade verificada. Os segredos criptografados e o inventário ficam na estação.

Execute `make backup-restore-drill` no Bright para restaurar em um diretório temporário e verificar as cópias. Use
`KEEP=1` para guardar o resultado do teste.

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

Medido no laboratório de VMs (`nodes/bright/tests/vm-new-test.sh`): `140 s` para retomar uma restauração interrompida
(`322 s` no total incluindo boot da VM, interrupção durante a cópia e recusa sem `--restore`), com todos os quatro
volumes restaurados, todos os nós mantendo nomes e endereços e o `handover` reconectando automaticamente.
