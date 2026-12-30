# Segredos da Bright

Mantenha a chave privada age do operador na estação de trabalho. Copie [o exemplo de segredos da Bright](../../../nodes/bright/ansible/secrets.example.yml) para fora do repositório, preencha os valores e criptografe o arquivo com SOPS para o operador. Use `sops exec-file` para passar as variáveis descriptografadas ao playbook da Bright. Os escopos e o procedimento de ativação e rotação estão no [guia de instalação da Bright](../../v2/bright-install.md).
