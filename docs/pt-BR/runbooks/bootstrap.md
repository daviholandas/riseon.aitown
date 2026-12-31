# Bootstrap do Bright

Instale, atualize ou restaure o Bright a partir da estação de trabalho com um único comando:

```sh
export SOPS_AGE_KEY_FILE=/path/to/operator/keys.txt
aitown node secrets bright
aitown node install bright           # NOVO em host vazio, atualização em host existente
aitown node install bright --restore # Restaura o último backup diário restic (somente host vazio)
```

O [roteiro de instalação](../../v2/bright-install.md) (em inglês) traz o fluxo completo, segredos, tempos medidos no
laboratório de VMs e volta.

1. **Pré-verificação antes de tocar no host:** valida `inventory.yml` (`projects: []` e `handover_tailnet_ip` vazio são
   válidos em uma instalação nova), descriptografa `secrets.enc.yml` em memória (listando apenas nomes de chaves
   ausentes), confere o DNS do Headscale, SSH, confirmação da chave do host contra o console, sistema, arquitetura e
   tamanho do servidor.
2. **Digests das imagens:** reaproveita `provision.SyncBrightImages` (o verificador por trás de
   `aitown setup bright-images-sync`) em modo somente verificação. Com `bright_image_revision` vazio, resolve o último
   build bem-sucedido de **Bright Images** em `main` e grava apenas as linhas de revisão e digests no `inventory.yml`
   (modo `0600`, backup salvo). Execuções seguintes sem `--rev` mantêm a revisão fixada para permanecerem em `changed=0`.
3. **Fase 1a, entrada da estação e lockdown:** em um Headscale novo e vazio (`headscale_allow_empty=true`), o Bright
   assume `100.64.0.1` primeiro mantendo o SSH público aberto. A CLI inscreve (ou reinscreve a partir de uma rede antiga
   com o mesmo nome de servidor) a estação com uma chave `tag:workstation` de uso único e curta duração, fixa
   `100.64.0.1` e só então executa `ssh_lockdown` (que prova o SSH pela tailnet duas vezes com reversão automática em
   3 minutos).
4. **Fase 2 e verificação:** executa Hermes, gateway de credenciais, broker, proxies de saída, dispatcher, dashboard e
   watchdog pela tailnet, depois executa as verificações automaticamente e lista o que só uma pessoa pode fazer (logins
   das CLIs de agentes e adição de celulares/dispositivos).
5. **Handover:** `aitown node install handover` cria uma chave `tag:handover` de uso único no Bright, entra com o
   endereço que o Headscale atribuir (a ordem com celulares/estações não importa), atualiza `handover_tailnet_ip` no
   inventário do Bright e converge os registros do Headscale.
