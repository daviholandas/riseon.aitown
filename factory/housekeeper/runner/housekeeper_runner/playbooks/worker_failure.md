# Playbook: worker_failure

A worker (engineer or reviewer sandbox) crashed or failed in a way that is not the product's fault.

1. Read the failure text in the defect. Classify it: sandbox image or toolchain gap, broker or runtime policy
   refusing a legitimate action, plugin bug, or a product-specific failure.
2. A product-specific failure is not a factory defect: yield `cannot_fix` with the reason.
3. For a factory cause, locate the code that raised or enforced it (`factory/plugin/`, `factory/sandbox/`,
   `internal/sandboxbroker/`, sandbox images) and reproduce the failure with the smallest focused test. Fix the root
   cause, not the symptom; never suppress the error or loosen a security check to make the card move.
4. Add or adjust a focused test that fails before the change and passes after. Propose it in `focused_checks`.
5. Yield `fix_prepared` (working tree changed) with the PR title and body. The runner commits, opens the PR and
   re-runs your focused checks itself.

Evidence the API will require: the merged PR plus a reverification. The runner reports the checks it ran itself;
your own claims are labelled as agent-reported.
