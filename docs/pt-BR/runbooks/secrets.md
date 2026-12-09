[English](../../en/runbooks/secrets.md) | [Português](secrets.md)

# Runbook: Ciclo de Vida de Segredos SOPS & age

O **AI Town** segue um modelo estrito de **descriptografia somente na workstation**. Nenhuma chave privada `age`, chave mestra Vault ou arquivo de segredo em texto plano é armazenado no Git ou provisionado em qualquer VPS.

## 1. Regras Fundamentais de Segurança

- Apenas arquivos `.sops.yaml` criptografados com destinatários `age` (`$SOPS_AGE_RECIPIENTS`) podem existir no controle de versão.
- As regras em `.sops.yaml` exigem criptografia dos campos `data`, `stringData` e payloads secretos, mantendo chaves de metadados Kubernetes legíveis para verificações estruturais de GitOps.
- A descriptografia ocorre estritamente na workstation do operador (`~/.config/sops/age/keys.txt`), e os payloads em texto plano são transmitidos via SSH (`StrictHostKeyChecking=yes`) para alvos temporários em memória ou `kubectl apply -f -` (`aitown secrets apply`).
- A CI e a validação local impõem `sec-sops-rules` e `sec-no-plaintext-keys` via `aitown security audit --static`.

## 2. Configuração na Workstation & Higiene de Chaves

Faça backup de `~/.config/sops/age/keys.txt` em um gerenciador de senhas offline ou mídia física segura. Extraia o destinatário público para o seu ambiente antes de criptografar arquivos:

```bash
export SOPS_AGE_RECIPIENTS="$(grep '# public key:' ~/.config/sops/age/keys.txt | awk '{print $NF}')"
```

Nunca faça commit de `keys.txt` ou de qualquer chave `AGE-SECRET-KEY-*` dentro do repositório ou em imagens de container.

## 3. Importando e Rotacionando Segredos

Use o grupo de comandos `aitown secrets` para gerenciar perfis de segredos sem deixar artefatos em texto plano para trás:

1. Prepare o valor secreto temporário fora do repositório (ou encaminhe diretamente de um gerenciador de senhas). Os templates ficam em `secrets/examples/` (incluindo `hub-core.example.yaml` e `hermes-runtime.example.yaml`; perfis do Hub escritos em YAML `stringData` são convertidos automaticamente para formato `.env` `KEY=VALUE` no streaming do `aitown secrets apply`).
2. Importe e criptografe no repositório SOPS:

```bash
./bin/aitown secrets import-file <perfil> --source /caminho/para/plaintext.yaml
```

3. Verifique se o arquivo criptografado expõe apenas metadados e payloads `ENC[AES256_GCM,...]`.
4. Transmita os segredos atualizados para os hosts Hub e Spoke ativos:

```bash
make secrets-apply
```

## 4. Rotacionando a Chave Destinatária `age`

Caso uma workstation de operador seja desativada ou comprometida:

1. Gere um novo par de chaves `age` na workstation limpa (`age-keygen`).
2. Atualize `.sops.yaml` com o novo destinatário público e remova o destinatário antigo.
3. Re-criptografe cada arquivo `*.sops.yaml` usando `sops updatekeys`.
4. Rotacione todas as credenciais subjacentes (token de API Cloudflare, segredos OAuth/agent do Forgejo/Woodpecker, senha admin do Grafana, tokens de modelo/forja do Hermes) e execute novamente `make secrets-apply`.
5. Execute `./bin/aitown smoke` e `./bin/aitown security audit --static`.

## 5. Auditoria de Emergência de Segredos

Caso suspeite de exposição acidental em texto plano na árvore de trabalho:

```bash
./bin/aitown security audit --static --repo . --json
make validate
```

Corrija ou revogue imediatamente qualquer material sinalizado antes de fazer stage ou commit das alterações.

## Documentação Relacionada

- [Modelo de Segurança](../security-model.md)
- [Referência da CLI](../cli-reference.md)
- [Runbook de Recuperação](recovery.md)
