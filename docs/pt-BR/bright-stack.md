# Stack da Bright

`nodes/bright/compose.yaml` define a fase 1 com Headscale, Caddy, VictoriaMetrics e o perfil de backup com restic. A fase 2 acrescenta Hermes, o gateway de credenciais, sandboxes gVisor, proxies de saída e o despachante da fábrica com `nodes/bright/compose.factory.yaml`. O Caddy serve os sites privados no endereço da Bright na tailnet.

O GitHub Actions assina as imagens do projeto e publica atestados com a chave Cosign da Bright. O Ansible verifica ambos antes de instalar a fábrica. Consulte o [guia de instalação da Bright](../v2/bright-install.md) para preparar o inventário, as credenciais e os testes em laboratório. Use `aitown status --target bright` para conferir o nó. Ao atualizar a versão do Hermes, execute `make hermes-lock` para atualizar a revisão imutável e os hashes das dependências.
