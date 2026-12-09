[English](secrets.md) | [Português](../../pt-BR/runbooks/secrets.md)

# Runbook: SOPS & age Secrets Lifecycle

**AI Town** follows a strict **workstation-only decryption model**. No `age` private key, Vault master key, or plaintext secret file is ever stored in Git or provisioned onto either VPS.

## 1. Core Security Rules

- Only `.sops.yaml` files encrypted with `age` recipients (`$SOPS_AGE_RECIPIENTS`) may live in source control.
- `.sops.yaml` rules enforce encryption of `data`, `stringData`, and secret payload fields while keeping Kubernetes metadata keys readable for GitOps structure checks.
- Decryption occurs strictly on the operator workstation (`~/.config/sops/age/keys.txt`), and plaintext payloads are streamed over `StrictHostKeyChecking=yes` SSH into temporary memory-backed targets or `kubectl apply -f -` (`aitown secrets apply`).
- CI and local validation enforce `sec-sops-rules` and `sec-no-plaintext-keys` via `aitown security audit --static`.

## 2. Workstation Setup & Key Hygiene

Back up `~/.config/sops/age/keys.txt` to an offline password manager or hardware-backed storage. Extract the public recipient into your environment before encrypting files:

```bash
export SOPS_AGE_RECIPIENTS="$(grep '# public key:' ~/.config/sops/age/keys.txt | awk '{print $NF}')"
```

Never commit `keys.txt` or `AGE-SECRET-KEY-*` anywhere inside the repository or container images.

## 3. Importing and Rotating Secrets

Use the `aitown secrets` command group to manage secret profiles without leaving plaintext artifacts behind:

1. Prepare the temporary secret value outside the repository (or pipe directly from a password manager). Templates live in `secrets/examples/` (including `hub-core.example.yaml` and `hermes-runtime.example.yaml`; Hub profiles authored in Kubernetes `stringData` YAML are converted automatically to Docker Compose `KEY=VALUE` `.env` format during `aitown secrets apply`).
2. Import and encrypt it into the SOPS store:

```bash
./bin/aitown secrets import-file <profile> --source /path/to/plaintext.yaml
```

3. Verify the encrypted file only exposes metadata and `ENC[AES256_GCM,...]` payloads.
4. Stream updated secrets to the live Hub and Spoke hosts:

```bash
make secrets-apply
```

## 4. Rotating the `age` Recipient Key

If an operator workstation is decommissioned or compromised:

1. Generate a new `age` keypair on the clean workstation (`age-keygen`).
2. Update `.sops.yaml` with the new public recipient and remove the old recipient.
3. Re-encrypt every `*.sops.yaml` file using `sops updatekeys`.
4. Rotate all underlying credentials (Cloudflare API token, Forgejo/Woodpecker OAuth/agent secrets, Grafana admin password, Hermes model/forge tokens) and re-run `make secrets-apply`.
5. Run `./bin/aitown smoke` and `./bin/aitown security audit --static`.

## 5. Emergency Secret Audit

If you suspect accidental plaintext exposure in the working tree:

```bash
./bin/aitown security audit --static --repo . --json
make validate
```

Fix or revoke any flagged material immediately before staging or committing changes.

## Related Documentation

- [Security Model](../security-model.md)
- [CLI Reference](../cli-reference.md)
- [Recovery Runbook](recovery.md)
