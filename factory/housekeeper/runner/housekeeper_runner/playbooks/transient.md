# Playbook: transient

A failure that recurred often enough to be filed as a defect although each occurrence looked transient.

1. Establish the pattern from the defect cause and comments: what failed, how often, and what the common
   dependency is (network, a registry, a rate limit, a timeout, disk).
2. Decide whether it is still happening. If the cause is gone (a probe or focused check now passes) and no
   repository change is warranted, yield `no_change_needed` with a `reverification` that states the exact probe and
   its result, and propose that probe in `focused_checks` so the runner can re-run it.
3. If a repository change would remove the recurrence (retry with backoff, a longer timeout, a missing cache or
   mirror), prepare it and yield `fix_prepared`.
4. If you cannot tell, yield `cannot_fix` with what you observed. Do not claim the cause is gone without a check.

Evidence the API will require: a reverification the runner could repeat. Without a passing runner-run check the
fix is reported unverified and the card is handed off.
