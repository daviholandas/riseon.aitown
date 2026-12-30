# Feature: <Title>

- **Issue:** `#<number>`
- **Status:** Draft | Approved
- **Sensitive:** No | Yes (`database` / `auth` / `payments` — explain)

## Problem
One short paragraph describing the current pain and target outcome.

## Scope & Non-Goals
- **In scope:** ...
- **Out of scope:** ...

## Behavior & Contracts
Describe interfaces, data shapes, error cases, and invariants. Keep under 200 lines total.

## Acceptance Criteria
- [ ] Given ..., when ..., then ...
- [ ] Given invalid/unauthorized input, when ..., then ...

## Security & Sensitive Impact
Note authn/authz, data validation, secrets, migrations, or payment idempotency. If `Sensitive: Yes`, link or include a short threat model.

## Verification
- `mise run verify` passes with new/updated tests covering every criterion above.
- Integration check (if applicable): `mise run verify:integration`.
