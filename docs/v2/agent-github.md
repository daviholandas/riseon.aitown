# Agents and GitHub

The Lead, the Engineer and the Reviewer can read the GitHub repository of their task with one tool, `github_read`. It is the same tool for the agents of the runtime (Claude Code, Codex, pi, agy) and for Hermes, from one definition: `factory/schemas/github-read.tool.json`.

| Action | What it returns |
|---|---|
| `issues`, `issue` | The issues by state; one issue with its comments |
| `pulls`, `pull`, `pull_diff` | The pull requests by state; one with its files, reviews, comments and checks; its changes, whole or of one file |
| `commits` | The commits of a branch, or only those that changed a path |
| `checks` | The checks of a branch or commit |
| `workflow_runs`, `workflow_run`, `job_log` | The workflow runs; one run with its jobs and failed steps; the log of a job, from the failed step |

Long answers come in parts: lists and comments with `page`, diffs and logs with `from_line`.

## How a call travels

```text
agent → its runner (agent-runtime or Hermes) → /run/aitown-github/github.sock → dispatcher → api.github.com
```

1. The runner adds the id of the run. The agent cannot set or see it.
2. The dispatcher looks up the run. It answers only for a run it follows now, and it takes the repository from the task. No field of the tool names a repository.
3. It reads with an installation token of the GitHub App limited to that repository and to read permissions: contents, issues, pull requests and checks, and a second one for Actions.
4. It removes credentials it recognizes from the text, cuts it to size and returns it.

The agent never holds a GitHub token and its sandbox has no route to GitHub. The socket is a tmpfs volume of uid 1000 with mode 0700, mounted only in the dispatcher, the agent runtime and the Hermes that runs the roles.

## Limits

- Only reading. Comments, labels, pushes, pull requests and merges stay with the dispatcher and the owner.
- 400 calls for each run, 4 at the same time, 25 seconds each.
- A run that the dispatcher stopped following loses access at once when its checkout is removed, and after 15 minutes in any other case.
- Everything the tool returns is untrusted data: the tool and the prompts say so, and no decision of the dispatcher uses it.
- The Reviewer does not see what the factory itself wrote on GitHub, so an earlier review does not influence a later one.

## Permissions of the GitHub App

The tool needs no permission that the App did not have. Without **Actions: read** the workflow actions answer that they are not available, and the rest works.
