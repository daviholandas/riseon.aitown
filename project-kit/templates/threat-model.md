# Threat Model: <Change or Component>

- **Issue / Spec:** `#<number>` / `specs/<slug>.md`
- **Owner:** `@<owner>`

## Assets & Sensitive Data
What must be protected (credentials, PII, financial records, database state, signing keys).

## Actors & Trust Boundaries
- **Untrusted:** external callers, issue/user text, third-party webhooks.
- **Trusted:** authenticated owners, CI/deployer with scoped credentials.
- **Boundaries:** where untrusted input crosses into auth, database, or payment logic.

## Plausible Abuse & Controls
| Threat | Entry / Precondition | Impact | Control | Verification |
| --- | --- | --- | --- | --- |
| Example: Unauthorized write | Crafted request without valid session | Data tampering | Enforce server-side authz check | Negative unit/integration test |

## Residual Risk
List any unmitigated risk and who accepts it.
