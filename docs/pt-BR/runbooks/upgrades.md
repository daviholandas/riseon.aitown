# Atualizações da Bright

Rode o playbook da Bright a partir da revisão aprovada. Para a fase 2, use os seis digests assinados publicados para essa revisão e a chave pública Cosign do operador. Confira a plataforma com `aitown status --target bright`. O [guia de instalação da Bright](../../v2/bright-install.md) explica inventário, ativação e reversão.

Não há reversão automática de imagem nem de estado na Bright. Antes de migrar o esquema de um `factory.db` existente, o despachante grava `factory-before-update.db`; um despachante anterior ao banco recusa `dispatcher.json` com `{"moved_to":"factory.db"}`. Veja [Recuperação do Bright](recovery.md) para os passos manuais de reversão.
