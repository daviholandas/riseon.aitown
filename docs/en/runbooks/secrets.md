# Bright secrets

Keep the operator age private key on the workstation. Copy [the Bright secrets example](../../../nodes/bright/ansible/secrets.example.yml) outside the repository, fill the values and encrypt it with SOPS for the operator. Use `sops exec-file` to pass the decrypted extra-vars to the Bright playbook. Secret scopes and the activation and rotation procedure are in the [Bright installation runbook](../../v2/bright-install.md).
