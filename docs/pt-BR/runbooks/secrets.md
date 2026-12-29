# Segredos do Hub

Crie uma configuração SOPS local a partir de `.sops.yaml.example` e guarde a chave privada age na estação de trabalho. Use `aitown secrets list` para consultar perfis. Importe com `aitown secrets import-file <perfil> --source <arquivo>` e envie com `aitown secrets apply --target hub`.

Use os modelos de `secrets/examples/`. Coloque credenciais de APIs de LLM, Telegram e Firecrawl em `hub-credential-gateway`; o ambiente derivado para o Hermes contém placeholders e endpoints. Use `hub-hermes-env` para o painel e `hub-backup` para as credenciais restic. Refaça os perfis da V1 com os modelos atuais e atualize os arquivos de ambiente do Hub antes de iniciar a V2.
