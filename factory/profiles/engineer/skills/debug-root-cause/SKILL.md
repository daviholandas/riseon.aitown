---
name: debug-root-cause
description: Reproduce failures, isolate root cause before editing, and lock the fix with a regression test.
version: 2.0.0
---

# Debug Root Cause

1. **Reproduce first.** Run the narrowest failing command or write a failing test that triggers the exact defect. Do not guess-edit before reproducing.
2. **Isolate the cause.** Read the failing assertion, stack trace, and immediate callers. Form one hypothesis at a time and test it with targeted inspection rather than shotgun edits.
3. **Fix the cause, not the symptom.** Avoid swallowing errors, adding arbitrary sleeps, or bypassing validation to make a test pass.
4. **Lock it in.** Keep the minimal regression test that fails without your fix and passes with it, then run `mise run verify`.
5. **Know when to block.** Only set `blocked: true` if a missing product decision or missing sandbox toolchain prevents a valid fix; never block on ordinary compile, lint, or test errors.
