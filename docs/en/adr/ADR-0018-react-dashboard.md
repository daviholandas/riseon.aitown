# ADR-0018 — React and TypeScript for the dashboard

**Status** Accepted.

## Context

The first factory dashboard used plain HTML, CSS and ES modules with no build step. Each update rebuilt the DOM of the current screen from scratch, which was simple when screens were mostly static tables and cards.

The project is open source and is moving to a richer visual identity (**Acid Foundry**, see `web/design/`) with live animations, mobile-first navigation, an interactive multi-agent orchestration view and a web app manifest so owners can install it on a phone. Full-tree redraws restart CSS animations on every SSE update and make complex interactive controls harder to keep accessible, typed and reusable.

## Decision

- The dashboard uses **React 19**, **TypeScript** and **Vite**, with new code in `web/dashboard/src/`. The build outputs static files to `web/dashboard/dist/`, which is served by the dispatcher with gzip compression (`internal/dispatch/static.go`).
- The screens moved one by one, with a small bridge that mounted the former ones, so that the main branch stayed releasable. The last screen moved with #170, and the bridge, the DOM views and the former stylesheet are gone. `web/dashboard/js/` keeps what has no screen: the API client, the state, the actions, the live updates and the texts of the server values. It builds no DOM, except the safe Markdown renderer.
- The strict Content-Security-Policy of the dispatcher does not change: no inline scripts or styles, no `style` prop in JSX, no `dangerouslySetInnerHTML`, no CDN requests and no `data:` URLs (`assetsInlineLimit: 0`).
- Fonts are self-hosted through `@fontsource` (Space Grotesk 600/700, Plus Jakarta Sans 400/500/600 and JetBrains Mono 500/600; `latin` and `latin-ext` subsets only).
- Visible strings of new components live in `src/i18n/pt-BR.ts` behind a small typed `t()` helper, ready for a second language catalog without adding an i18n library.
- The site ships a `manifest.webmanifest` and PNG icons so phones can install it full screen. There is no service worker and no offline cache of factory data.
- Shell and login follow `web/design/acid-foundry-master-v2.html` (see the fidelity rule in `web/design/AGENT.md`). By owner decision, navigation uses a single sidebar toggled by the header hamburger button (narrow icon rail when closed, shifting content when open on desktop; overlay drawer below 1024 px alongside the prototype bottom dock). The login screen has no theme button and follows the saved theme (dark by default).

## Why now

- **Open-source maintainability:** typed components, clear state boundaries and standard tooling make it easier for contributors to work on individual screens.
- **Reusable components:** icons, status pills, cards, dialogs and live indicators can be shared without duplicating DOM builder code.
- **No animation restarts:** React updates only the changed parts instead of replacing the page on every event.
- **Future native option:** React components and typed view models keep the door open for a mobile wrapper or native app if needed later.

## Costs and containment

Moving from zero dependencies to an npm build introduces supply-chain and build-time risks. We contain them as follows:

- **Minimal runtime surface:** `react`, `react-dom` and the three `@fontsource` font packages are the only dependencies that reach the browser. Any other runtime package requires explicit justification in its pull request.
- **Exact pins and integrity:** every dependency and dev dependency uses an exact version in `web/dashboard/package.json` and is locked with integrity hashes in `web/dashboard/package-lock.json`.
- **No install scripts:** installs use `npm ci --ignore-scripts` both locally (`Makefile`) and in the Docker builder stage.
- **Release cooldown:** Renovate is configured with `rangeStrategy: "pin"` and `minimumReleaseAge: "7 days"` for `web/dashboard/package.json`.
- **Vulnerability scanning:** `scripts/validate.sh scan osv-scanner` scans `web/dashboard/package-lock.json` alongside the Go lockfiles in CI.
- **Clean production image:** the dispatcher `Dockerfile` builds in a Node builder stage pinned by SHA-256 digest (matching `.mise.toml` and recorded in `security/images.lock.yaml`) and copies only `dist/` to `/srv/dashboard`. No `node_modules`, `src/` or dev tools enter the final image.
- **CSP proof:** headless Chrome tests listen for `securitypolicyviolation` across every route, theme and viewport and fail on any request outside the server origin.

## Consequences

- Contributors running `make dashboard-test` need Node (version pinned in `.mise.toml`) and Chromium/Chrome; the Makefile runs `npm ci --ignore-scripts` only when `package.json` or `package-lock.json` changes.
- The dispatcher serves hashed build assets with immutable caching and revalidates `index.html` and `manifest.webmanifest`. Pre-compressed formats (`woff2`, `png`) are never gzipped, and `/api` and `/api/v1/stream` are never compressed or buffered.
- The bundle is larger than the old plain-JS files: 571 kB raw / 164 kB gzipped with every screen. Splitting it by route would shrink the code loaded on the first view, and it is not done yet.
