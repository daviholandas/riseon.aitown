# Architecture decisions

## Proportionate ADR

- **Title and status:** proposed, approved, superseded or another evidenced state; date and owners when known.
- **Context:** problem, forces, requirements and NFRs, constraints and sources.
- **Alternatives:** relevant real options, including the existing approach where viable, with costs and consequences.
- **Decision and rationale:** recommended or decided option, authority and approval evidence if any.
- **Consequences:** benefits, trade-offs, residual risks, migration and reversibility.
- **Follow-up:** required evidence, revisit trigger and links to specification and related decisions.

## Comparison checklist

For each alternative, assess acceptance and invariants; applicable latency, availability, consistency and recovery trade-offs; security, privacy, compatibility and migration; dependencies, operational effort and costs; reversibility and unverified assumptions. Separate facts from estimates and do not choose solely by technology preference.

## Threat checklist

Identify assets and impact, actors and privileges, flows and trust boundaries. For plausible abuse identify entry, preconditions and consequence, then existing or proposed controls and verifiable evidence, such as an authorization test across users. Consider secrets leakage, prompt injection, identity, supply chain and execution isolation when relevant. Mark unverified controls, residual risk and decision ownership; a proposed control is not proof of mitigation.
