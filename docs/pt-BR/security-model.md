# Modelo de segurança

- As tags do Headscale limitam o acesso pela Tailnet. O SSH de bootstrap usa chaves de host verificadas. O firewall do host descarta por padrão tráfego não solicitado.
- O Hermes participa de redes Docker internas. Um proxy dedicado com lista de permissões atende os hosts de OAuth direto. O gateway injeta credenciais de API em rotas fixas e remove as credenciais do solicitante. As leituras do Firecrawl respeitam a proveniência das URLs.
- O broker cria workers gVisor com áreas de trabalho por tarefa, limites de recursos, ferramentas somente para leitura e um proxy de saída dedicado. Hermes e workers ficam sem o socket do Docker.
- A descriptografia SOPS acontece na estação. Só os dados dos perfis seguem para o Bright. A CI analisa dependências e verifica o isolamento do Compose. O Bright verifica as imagens assinadas do projeto antes do download.
