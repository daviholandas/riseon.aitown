---
name: investigate-failure
description: Steps to go from a factory failure to a cause with evidence and a small fix.
---
# Investigate a failure

1. State the symptom in one sentence, from the facts and not from the log text.
2. Find the code that produces it: search for the code of the problem, the fixed message and the component.
3. Follow the path backwards to the first point where the behaviour is wrong.
4. Prove it: a failing test or a command. Without proof the confidence is at most `medium`.
5. Change as little as possible and run the tests of the package.
6. Check the change with `git status` and `git diff`: only what fixes the cause stays.

Evidence is a `file:line` of the repository or a line of the log, with one sentence on what it shows.
