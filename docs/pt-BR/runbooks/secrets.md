# Segredos do Bright

Crie uma configuração SOPS local a partir de `.sops.yaml.example` e guarde a chave privada age na estação de trabalho. Use `aitown secrets list` para consultar perfis. Importe com `aitown secrets import-file <perfil> --source <arquivo>` e envie com `aitown secrets apply --target bright`.

Use os modelos de `secrets/examples/`. Coloque credenciais de APIs de LLM, Telegram e Firecrawl em `bright-credential-gateway`; o ambiente derivado para o Hermes contém placeholders e endpoints. Use `bright-hermes-env` para o painel e `bright-backup` para as credenciais restic. Refaça os perfis da V1 com os modelos atuais e atualize os arquivos de ambiente do Bright antes de iniciar a V2.
