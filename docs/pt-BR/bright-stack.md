# Stack do Bright

`nodes/bright/compose.yaml` define Headscale, Caddy, Hermes, o broker e os proxies de sandbox, o gateway de credenciais, VictoriaMetrics e o perfil de backup restic. O Caddy serve a aplicação web do Hermes pela Tailnet. `aitown status --target bright` verifica os contêineres e os endpoints do broker e do gateway.

O GitHub Actions assina as imagens do projeto e publica atestados. `make bright-images-verify` verifica ambos antes do bootstrap. O override de build do Compose serve para testes locais. Ao atualizar a versão do Hermes, execute `make hermes-lock` para atualizar sua revisão imutável e os hashes das dependências.

O ponto de entrada do Hermes configura as URLs da API do bot do Telegram para o gateway de credenciais e habilita a aplicação web interna. Os perfis e políticas em `factory/` são referências da V1 para a reescrita.
