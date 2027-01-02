# Delivery metrics

The dashboard, the item page and the Telegram panel show the same numbers, computed by the dispatcher from what it
already has: the recorded runs and the label history of each issue. Reading them never calls GitHub. Only label
changes made by the Owner or by the App count, as in the audit of the board: a label set by someone else changes no
number.

A number with no sample is `null` and the screens say "sem dados"; it is never 0. Counts and sums are 0 when
nothing happened.

## One task

| Field | Definition |
|---|---|
| `started_at` | First entry into **Pronto**; without one, the start of the first run. |
| `merged_at` | Merge time GitHub reports. Records from before it was stored use the first entry into **Homologação** or **Concluído** after **Pull request**. |
| `lead_time_hours` | `merged_at` minus `started_at`. |
| `stages` | Time in each stage, all entries summed, with the number of entries. **Concluído** has no duration. The stage in force counts until now, or until the item reached Concluído or was closed. |
| `agent_hours` | Sum of the duration of every run, including parts, Lead turns and runs of replaced plans. Parallel runs add up, so this can be longer than the elapsed time. A queued run did no work. |
| `owner_wait_hours` | Elapsed time from the start to the merge (or to now) in **Pull request**, or blocked waiting for the Owner. Overlaps count once. |
| `breakdown` | The elapsed time from the start to the merge (or to now), split in four parts that add up to it: agents at work (overlapping runs count once), then waiting for the Owner, then CI, then the rest. CI is time in **Code review** with no agent at work: required checks and any short queue. |
| `tokens` | `input` (all input), `fresh_input`, `cached_input`, `output`, `total` (input plus output). `cached_pct` is cached over input, only of the runs that report the split. |
| `runs`, `failed_runs` | Runs that started, and those that failed. |
| `corrections` | Returns from **Code review**, **Pull request** or **Homologação** to **Em desenvolvimento** or **Refinamento**. `review`: the Reviewer asked for changes. `owner`: the Owner moved the item back, asked for an adjustment, or wrote to the Lead before a return to Refinamento. `ci`: neither, so the checks failed. `unknown`: the Owner requested changes on the pull request at some point, and the record does not say when. |
| `first_pass_checks` | `false` with a `ci` correction; `true` when the task reached Pull request or was merged without one and without an `unknown` return; otherwise `null`. A Reviewer return does not change it. |
| `without_owner_fix` | Of a merged task: no block that waited for the Owner, no change requested on the pull request, no message of the Owner (guidance, pause, adjustment) and no move back by the Owner directly on GitHub. |
| `agent_changes` | Runs that took over from another agent. |
| `blocked` | Times the item was blocked. |
| `findings` | Review findings by severity. |

Limits of what the data shows:

- The timeline does not say who asked the App to lift a block. The dispatcher counts the infrastructure blocks it
  lifted by itself, and that many of the shortest blocks are not counted as waiting for the Owner.
- A move made on the dashboard is done by the App, so it is not seen as a move of the Owner. The dashboard only moves
  an item with a pull request back when it is blocked, which the block already counts.
- The issue keeps its last messages only; a long conversation can drop old guidance.

## API

`GET /api/v1/metrics?days=7|30|90&repo=owner/repo` (session required). `days` defaults to 30 and any other value
is a 400. Without `repo` the numbers are of the whole factory; a malformed `repo` is a 400 and an unknown one a 404.

The answer has `window_days`, `repo`, `nodes` (the two servers), and:

**`operations`**

| Field | Definition |
|---|---|
| `done` | Tasks with at least one run that reached Concluído in the window. |
| `without_owner_fix_pct`, `without_owner_fix_sample` | Share of the tasks merged in the window with `without_owner_fix`, and how many tasks that is. |
| `first_pass_checks_pct`, `first_pass_checks_sample` | Share of the tasks merged in the window with `first_pass_checks`, among those where it is known. |
| `median_lead_time_hours`, `lead_time_sample` | Median lead time of the tasks merged in the window. |
| `median_owner_wait_hours` | Median `owner_wait_hours` of the same tasks. |
| `stage_hours` | Mean time per stage of the tasks merged or done in the window, counting only those that passed through it. |
| `owner_interventions` | Blocks that began in the window. |
| `provider_switches` | Runs of the window that took over from another agent. |
| `deploys_failed` | Always `null`: the factory has no deployment data. |

A task closed without any run, or closed as cancelled, is in none of the delivery numbers. Its runs still count in
`usage`.

**`usage`** is of the runs that started in the window: `runs`, `failed_runs`, `agent_hours`, `average_run_hours`
(finished runs), the token fields above, `by_agent` (`cli`, `provider`, `model`) and `by_role`, each with `runs`,
`failed`, `hours` and tokens, and `daily` (`date` in UTC, `runs`, `tokens`) with `daily_limits`. For the whole
factory a day shows what counted against the limits; for a project it shows its runs, while the limits stay those of
the factory. `daily_limits.runs` is `null` with the agent runtime.

**`tasks`** are up to 20 tasks with runs or a merge in the window, most recent first: `repo`, `number`, `title`,
`stage` and the fields of one task.

`GET /api/v1/items/{owner}/{repo}/{number}` returns the same per-task object in `metrics`.

The tasks known are those of the connected projects the dispatcher has read: right after a restart the delivery
numbers are empty until the first poll ends.
