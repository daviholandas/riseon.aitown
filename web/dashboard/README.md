# AI Town Factory Dashboard

Strict-CSP control-plane front-end built with **React 19**, **TypeScript** and **Vite** (implements `BOARD-CONTRACT.md`, see [ADR-0018](../../docs/en/adr/ADR-0018-react-dashboard.md)).

- `src/` has every screen (login, Home, Board, Task, Agentes, Projetos, Métricas, Saúde), the dialogs and toasts (`src/ui/`), the styles (`src/styles/`) and the texts (`src/i18n/`). `js/` has what has no screen: the API client, the state, the actions, the live updates and the texts of the server values.
- Fonts (`Space Grotesk`, `Plus Jakarta Sans`, `JetBrains Mono`) are self-hosted via `@fontsource` (`latin` and `latin-ext` only). No CDN, no service worker, no offline cache of factory data.
- Strict CSP compatible: no inline `<script>`, no inline `<style>`, no `style` prop or attribute, no `dangerouslySetInnerHTML`/`innerHTML`, and no `data:` URLs (`assetsInlineLimit: 0`).
- Untrusted text from issues and agents is rendered with DOM text nodes and a safe Markdown-to-DOM subset that allows `https://` links only.
- Installable web app (`public/manifest.webmanifest` and PNG icons under `public/icons/`).

## Build and supply chain

The Node version is pinned in `.mise.toml`. Dependencies use exact pins in `package.json`, integrity hashes in `package-lock.json`, and install with `--ignore-scripts`.

```sh
make dashboard-build
```

The build writes static files to `web/dashboard/dist/` (gitignored). The dispatcher production image builds inside a digest-pinned Node stage and copies only `dist/` to `/srv/dashboard`.

## Local development (`dev/` — not included in the production image)

Run the local mock server against `dist/` (Node stdlib only):

```sh
node web/dashboard/dev/server.mjs --port=4173 --scenario=default
```

Default dev password: `factory-dev` (override with `FACTORY_DEV_PASSWORD`, or pass `--auto-auth`). You can also run `npm run dev` in `web/dashboard/` to proxy `/api` to the mock server.

Available `--scenario` values:
- `default`: items across all 8 columns, `needs_owner` actions, agent claim vs failing PR checks discrepancy, and `null` metric fields.
- `empty`: empty board, empty agents, and all nullable metrics set to `null` (`sem dados`).
- `many`: 35+ items across all 8 columns and 3 repos.
- `error`: `github_ok: false` / `stale: true` banner and failing agents/metrics endpoints.
- `malicious`: XSS payloads in titles, Markdown, links, summaries, errors, and events.
- `conflict`: triggers HTTP `409` on item moves to test conflict recovery.
- `history`: an item with `owner_action: accept_history` (the retry only clears it with `{"accept_history":true}`) and a removed issue (`removed: true`).
- `traces`: detailed run history examples covering rejected format (`run.problems`), quota provider switch with `retry_at`, failed command with truncated output, timeout with stderr diagnostics, live polling run, old run (`available: false`), and trace endpoint error recovery.
- `orchestration`: agent runtime enabled; items with a one-part plan, a five-part plan with two levels and warnings, a twenty-part plan, a failed part, a conflict while joining, a waiting part with its reason, long texts, and a no-plan item with messages in every delivery state.
- `task`: the page of a task in each situation: four parts that depend on each other, no plan, twenty parts, a failed part, questions of the readiness check, a plan to approve, a task that came back, two reviews that disagree, a finished task, one that never ran, hostile texts, and an archived task.

The factory health page (`#health`) has data in `default`, hostile texts in `malicious`, and an unknown state in `empty` and `error`.

## Automated tests

```sh
make dashboard-test
```

`make dashboard-test` installs packages if the manifest or lock changed, type-checks (`tsc --noEmit`), builds `dist/`, and runs:
- `test-unit.mjs`: unit tests for formatting, Markdown safety, and state helpers.
- `test-browser.mjs`: headless Chrome E2E tests covering moves, conflicts, the proof of a task, XSS, SSE, themes, and auth expiry.
- `test-shell-browser.mjs`: login states, header + sidebar rail (open/close/reload persistence/tooltips) and mobile drawer (focus/Escape/backdrop/scroll lock), bottom dock, 1024 px breakpoint, horizontal overflow at 390/768/1024/1440, strict CSP (`securitypolicyviolation`) on every route/theme/width, AA contrast for muted ink, reduced motion, manifest and icons, and zero requests outside the origin.
- `test-home-browser.mjs`: Home: what waits for the owner, its actions, conflicts, loading, error and widths.
- `test-board-browser.mjs`: Board: one stage at a time, cards, filters in the side menu, drag to a stage, live updates, error and widths.
- `test-task-browser.mjs`: Task: header, "Agente vs prova GitHub", the isometric floor and its list of parts, live updates that keep the animations, reduced motion and widths.
- `test-task-runs-browser.mjs`: Task: console of the Lead, conversation, runs with live traces, rounds, description, history and metrics.
- `test-task-actions-browser.mjs`: Task: the card of what waits for the owner, the forms (send back, approve, edit, archive, delete, follow up) and the side menu.
- `test-task-team-browser.mjs`: Task: division, team, decisions of the Lead, and the archive.
- `test-agents-browser.mjs`: Agentes: the CLIs and their logins, the order of each team by drag, touch, keyboard and arrows, the test of a member and of the chain, confirmation of what was not tested, conflicts, drafts that survive navigation, and the editor of models without the runtime.
- `test-projects-browser.mjs`: Projetos: connected projects, pause, readiness, labels, connect and disconnect.
- `test-prepare-browser.mjs`: Projetos: the five steps that prepare a repository, from the diagnosis to the connection.
- `test-metrics-browser.mjs`: Métricas: period and project, the indicators, recent tasks, tokens, limits and servers, with "sem dados" for what is not known.
- `test-health-browser.mjs`: Saúde: what waits for the owner, open problems, investigations and repairs, and an unknown state that is never shown as healthy.
- `test-dialogs-browser.mjs`: the dialogs (new task, confirmation with a preview, close a task) and the toasts above them.

`node web/dashboard/dev/capture-shots.mjs [directory] [screen]` takes a screenshot of each screen at 390, 768 and 1440 px in both themes.
