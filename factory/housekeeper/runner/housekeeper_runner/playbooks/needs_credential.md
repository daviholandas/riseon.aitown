# Playbook: needs_credential

A product card stopped because a credential is missing, expired or insufficient.

You hold no credential and must never request, print or guess one. This category always ends in an operator
handoff; there is no repository change that grants a credential.

1. Identify which credential is missing: the provider or service, the SOPS profile and key name the repository
   documents for it (`secrets/examples/`, `docs/en/runbooks/secrets.md`), and the component that consumes it.
2. Check whether the cause is instead a wrong name, a stale placeholder or a missing route in the repository
   (for example a route in `hub/credential-gateway/routes.yaml`). If so, say exactly what to change.
3. Yield `needs_operator` with `operator_checklist`: ordered, concrete steps for the operator (which profile, which
   key, which command to apply it, and how to confirm it works). Never include a secret value.

Evidence the API will require: none from you. The operator applies the credential and records `applied`.
