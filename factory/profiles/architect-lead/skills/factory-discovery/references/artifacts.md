# Discovery artifacts

Use these templates selectively in natural language; do not ask the operator to fill them out.

## Lean specification

- **Problem and outcome:** users, evidence and desired change.
- **Agreed scope and exclusions:** flows, business rules, actors and data.
- **Requirements:** behavior, constraints, dependencies and existing interfaces.
- **Acceptance:** for each requirement, initial conditions, action, observable result and verification; include relevant positive, negative and boundary cases.
- **NFRs:** property, metric, agreed threshold, measurement conditions and evidence. Unknown values are proposals or pending decisions, never facts.
- **Risks and decisions:** assumptions, sources, impact, ownership and material open questions.

## Product-oriented constitution

When needed and consistent with existing conventions, record durable principles that resolve conflicts: purpose and users, domain and data-protection invariants, proportionate quality and security, architectural boundaries, compatibility and operations, change governance, decision ownership and objective exception criteria. Give each a verifiable consequence; do not invent stack, coverage, availability or ceremony. A drafted constitution is not automatically approved.

## Illustrative cross-cutting example — not registered

A team wants to check export status without asking support. Identity and volume remain unconfirmed. Proposed acceptance: an authorized user receives the current state and update time; an unauthorized user is denied without learning whether the export exists; source failure produces an explicit error rather than invented success. Verify authorization and failure behavior with integration tests. A proposed NFR for decision is 95% of queries within 500 ms under an agreed measured load, not an achieved result.

Compare direct queries (fewer components, dependent on source latency and availability) with an asynchronous projection (read isolation, operational cost and potentially stale state). Recommend direct queries if the source meets acceptance; choose a projection only with evidence of need and an agreed staleness policy. Proposed slices: A, query contract and authorization with positive and negative tests; B, source integration and failure handling after A. Review security, regression and NFR evidence. These are planning labels, not task IDs or dispatched work; final verification and gates depend on applicable policy.
