# Segredos da Bright e da Handover

Mantenha a chave privada age do operador na estação de trabalho e exporte `SOPS_AGE_KEY_FILE`. Por servidor, apenas dois
arquivos privados ficam em `~/.config/aitown/<servidor>/`: `inventory.yml` e `secrets.enc.yml`.

Prepare ou atualize os segredos criptografados sem gravar texto claro em disco:

```sh
export SOPS_AGE_KEY_FILE=/path/to/operator/keys.txt
aitown node secrets bright
aitown node secrets handover
```

O comando solicita sem eco os valores que só uma pessoa possui, gera chaves aleatórias (`metrics_token`,
`RESTIC_PASSWORD`, `DISPATCHER_METRICS_TOKEN`, `bright_watchdog_send_key`, `handover_watchdog_send_key`,
`handover_sops_age_key` exibindo apenas a chave pública), reaproveita o token de métricas compartilhado do outro
servidor quando existente, mantém valores já preenchidos e criptografa direto pela entrada padrão para `secrets.enc.yml`
(modo `0600`). Durante `aitown node install`, os segredos descriptografados entram no `ansible-playbook` por um FIFO
(pipe nomeado) e nunca tocam o disco ou argumentos de processo.

Os escopos e procedimentos de rotação estão nos roteiros de instalação da
[Bright](../../v2/bright-install.md) e da [Handover](../../v2/handover-install.md) (em inglês).
