# AI Town Factory Dashboard

Static, zero-dependency, strict-CSP front-end for the AI Town Factory v2 control plane (implements `BOARD-CONTRACT.md`).

- Plain HTML, CSS, and ES modules (`type="module"`), no framework, no build step, no CDN, system fonts only.
- Strict CSP compatible: no inline `<script>`, no inline `<style>`, no `style="..."` attributes, no `innerHTML`.
- Untrusted text from issues and agents is rendered with DOM text nodes and a small safe Markdown-to-DOM subset that allows `https://` links only.

## Local development (`dev/` — not included in the production image)

Run the local mock server (Node stdlib only):

```sh
node web/dashboard/dev/server.mjs --port=4173 --scenario=default
```

Default dev password: `factory-dev` (override with `FACTORY_DEV_PASSWORD`, or pass `--auto-auth`).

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

The factory health page (`#health`) has data in `default`, hostile texts in `malicious`, and an unknown state in `empty` and
`error`.

## Automated tests

```sh
node --test web/dashboard/dev/test-unit.mjs
node --test web/dashboard/dev/test-browser.mjs
```

`test-browser.mjs` launches headless Chrome via CDP (zero npm dependencies) and verifies strict CSP compliance, login, overview, 8-column board filters/move/409 conflict, item detail (claim vs proof), item creation, XSS resistance, empty/stale/error states, and light/dark themes.
