# Playbook: policy_conflict

A product card needs something the factory's own policy forbids, or two policies contradict each other.

1. Quote the policy that refuses (profile, plugin guard, egress allowlist, Spoke policy) and the request it refused.
2. Decide which side is wrong. A security invariant (no `docker.sock` in workers, no credential in Hermes, no
   merge or deploy rights, restricted pod security, default-deny network policy) is never relaxed: yield
   `needs_operator` with a checklist stating the decision the operator must make.
3. If the policy is merely stale or inconsistent with its own documentation or tests, prepare the minimal
   consistent change and a focused test, and yield `fix_prepared`.
4. Policy paths are operator-owned. Say in the summary which owned paths the change touches; the runner opens a draft
   and hands the card off in that case.

Evidence the API will require: a merged PR plus a reverification for a repository change, or the operator's
`applied` for a decision. Never argue a policy away: if in doubt, hand off.
