# Playbook: needs_capability

A product card stopped because the factory lacks a capability: a sandbox toolchain, an egress host, a profile or
plugin permission, or a Spoke policy.

1. Read the defect cause and the blocked reasons of the affected cards. Name the exact missing capability.
2. Find where the repository declares it (sandbox toolchains under `hub/sandbox/`, egress allowlists, `factory/config/`,
   plugin code, Spoke policies). Prefer the smallest declarative change; never widen an allowlist to a wildcard,
   a private range or a blanket "all public addresses" rule.
3. Make the change in the working tree. Do not commit, push or open a pull request: the runner does.
4. Propose at most a few focused checks (a single test file or package) that exercise the change. Heavyweight
   suites and builds run in CI; do not run them.
5. Yield `fix_prepared` with a short PR title, a PR body that states the capability, why it is needed and the risk,
   and the focused checks. If the change belongs to an operator-owned path (compose, gateway routes, allowlists,
   CI, housekeeper code) say so in the summary: the runner will open a draft and hand the card off.
6. If no repository change can grant it, yield `needs_operator` with a numbered operator checklist.

Evidence the API will require: a repository change is closed by the merged PR plus a reverification; you cannot
merge. Never claim a check passed unless you ran it and saw it pass.
