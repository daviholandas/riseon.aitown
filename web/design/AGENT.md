# AI Town Factory Dashboard — Visual Identity & React Redesign Guide (`AGENT.md`)

> **Scope**: This document is the consolidated handoff specification for the **AI Town Factory** visual identity (**Acid Foundry**) and future **React** migration of `web/dashboard`.
> **Current Status**: Design & interactive prototypes approved by the owner. Treat the files in `web/design/` as the canonical source of truth.

## 0. Prototype Fidelity Rule (Owner Decision)

Every screen of the dashboard matches `web/design/acid-foundry-master-v2.html` exactly: layout, order, text, font, size, weight, case, color, gradient, glow, spacing, radius, chamfer, left rail, icon, and animation, at 390 px and on the desktop. This rule wins over `AGENT.md`, `DESIGN.md`, an issue, or an older contract when they differ from the prototype.

Only these differences are accepted:
1. The readable muted ink (`#7D8CAB` dark, `#566680` light; see `DESIGN.md`).
2. New screens the prototype does not have (task division and agent teams), using the same components and look.
3. The sidebar with a hamburger button (replaces the prototype top navigation items so more items and submenus fit later).
4. The names in the menus: `Home` (prototype `Visão`), `Board` (`Quadro`) and `Task` (`Fábrica 2.5D`).

What is not a difference: real data replaces sample data (nothing unknown is invented); the preview toolbar and rounded phone frame are not part of the product; light theme comes from `acid-foundry-brand-lab.html`; phone controls may use a larger invisible hit area.

---

## 1. Canonical Source of Truth & Directory Contents

The owner explicitly designated our interactive HTML/SVG/CSS prototypes in `web/design/` as the **canonical visual and interaction reference** (superseding earlier Stitch-generated static screens).

| File | Role |
| :--- | :--- |
| `web/design/AGENT.md` | This consolidated specification and React implementation contract. |
| `web/design/DESIGN.md` | Acid Foundry Design System tokens, typography, geometry, motion grammar, and screen architecture. |
| `web/design/acid-foundry-master-v2.html` | **Master interactive prototype (all 7 screens, Mobile 390px + Desktop preview)** — canonical layout, interactions, Login animation, official CLI logos + Drag & Drop, full 2.5D Isometric Factory Floor, and 100%-parity Metrics screen. |
| `web/design/acid-foundry-brand-lab.html` | **Brand Lab** — Official **CYBER SKYLINE** (Concept B) logo with beacon animation, 12 custom 24×24 cyberpunk icons, color swatches, Dark/Light preview toggle, and motion grammar demos. |
| `web/design/acid-foundry-isometric-factory.html` | **Standalone 2.5D Isometric Cyber-Factory Floor (v3)** — full-craft isometric SVG assembly line + vertical Parts List reference. |
| `web/design/assets/cyber-skyline-logo.svg` | Extracted official **CYBER SKYLINE** vector brand mark (`64×64` viewBox). |
| `web/design/assets/cli-codex.svg` | Official **Codex** (OpenAI) vector SVG logo. |
| `web/design/assets/cli-claude.svg` | Official **Claude Code** (`#D97757` starburst) vector SVG logo. |
| `web/design/assets/cli-agy.svg` | Official **agy** (Google Antigravity) vector SVG logo. |
| `web/design/assets/cli-pi.svg` | Official **pi** (`pi.dev`) vector SVG logo. |

*Archival note*: A Stitch project (`AI Town Factory · Acid Foundry`, ID `4950824127021640419`) exists for historical reference only. **Never copy Stitch renders over `acid-foundry-master-v2.html`, `acid-foundry-brand-lab.html`, or `acid-foundry-isometric-factory.html`.**

---

## 2. Visual Identity — Acid Foundry

### 2.1 Official Brand Logo: CYBER SKYLINE (Concept B)
- **Geometry**: Three beveled cyber-factory monoliths over a glowing Plasma Cyan (`#00E5FF`) conduit bus:
  - Left flank spire: steel slate
  - Center forge spire (tallest): Molten Foundry Orange (`#FF6B00`)
  - Right spire: Plasma Cyan (`#00E5FF`)
  - Three synchronized pulsing telemetry beacons above the spires (cyan, molten orange, acid emerald).
- **Wordmark**: `AI TOWN` / `SOFTWARE FACTORY` (**no `"V2"` suffix** in visible branding).
- **SVG Source**: `web/design/assets/cyber-skyline-logo.svg` (also demonstrated in `acid-foundry-brand-lab.html` at 64px, 40px, and 16px favicon scale).

### 2.2 Color Palette & Semantic Tokens (Dark-First, Light-Ready)
All styling must consume semantic CSS custom properties (`--af-*`) so Dark Mode is the default and Light Mode (`[data-theme="light"]`, "Cyber-Lab") works via pure token overrides without touching component markup:

| Token | Hex / Value | Usage |
| :--- | :--- | :--- |
| `--af-bg-void` | `#07090E` | App canvas with subtle 24px cyan micro-grid (`rgba(0, 229, 255, 0.035)`) |
| `--af-bg-surface` | `#0E121B` | Primary forged cards & panels |
| `--af-bg-elevated` | `#141B29` | Nested cards, modals, active stage pills, floating bottom dock |
| `--af-bg-hover` | `#1C2436` | Interactive hover/pressed surfaces |
| `--af-border-subtle` | `#202A40` | Default 1px structural hairline |
| `--af-border-strong` | `#324464` | Focused inputs, highlighted plates |
| `--af-ink-primary` | `#F3F6FC` | Primary text (> 15:1 contrast on void) |
| `--af-ink-secondary` | `#9AA9C4` | Secondary copy (> 7:1 on surface) |
| `--af-ink-muted` | `#7D8CAB` (light `#566680`; see DESIGN.md) | Telemetry labels, inactive rails |
| `--af-forge` | `#FF6B00` (hover `#FF852E`) | Primary CTAs, active fabrication energy, centered `+` FAB |
| `--af-plasma` | `#00E5FF` (hover `#5CF0FF`) | Active AI orchestration, live conduits, active nav tab, SSE `AO VIVO` |
| `--af-acid` | `#14F195` | Verified GitHub CI/PR proof, accepted parts, healthy nodes, autonomy |
| `--af-warn` | `#FFB800` | `"Sua vez"` owner turn, pending review, quota warning |
| `--af-crit` | `#FF2A5F` | Blocked items, failed runs, Claim-vs-Proof discrepancy |
| `--af-sec` | `#A855F7` | Sensitive/security items, production deployment gate |

### 2.3 Typography (Self-Hosted in Production)
- **Display & Headings**: `Space Grotesk` (600/700, `-0.025em` tracking)
- **UI Body**: `Plus Jakarta Sans` (400/500/600)
- **Telemetry / Code / Numbers**: `JetBrains Mono` (500/600, `font-variant-numeric: tabular-nums`)

### 2.4 Geometry & Motion Grammar
- **Chamfered Foundry Silhouette**: Cards use a **10px** 45° top-right chamfer (`clip-path: polygon(0 0, calc(100% - 10px) 0, 100% 10px, 100% 100%, 0 100%)`), matching `acid-foundry-master-v2.html`.
- **Status Edge Rails**: 3px luminous left rail reflecting live state (`--af-warn`, `--af-plasma`, `--af-crit`, `--af-acid`).
- **Touch Targets**: Minimum `44px × 44px` on mobile.
- **Animations**: Live telemetry radar pulse (`2.2s`), molten energy sweep (`2.8s`), animated SVG conduit dashes (`stroke-dashoffset`), SMIL/CSS 2.5D factory conveyor motion, crisp `160ms` tactile lift.
- **Reduced Motion**: Always honor `@media (prefers-reduced-motion: reduce)`.

---

## 3. Screen-by-Screen Functional & Visual Specification

The dashboard is **mobile-first** with a 58px top header (`hamburger`, `AI TOWN` brand, `AO VIVO` live pill) and a single sidebar (`Home`, `Board`, `Task`, `Agentes`, `Projetos`, `Métricas`, `Saúde` on top; `Nova task`, `Alertas`, `Atualizar`, `Tema`, `Sair` at the bottom):
- **Desktop (`>= 1024px`)**: persistent left rail below the header (starts closed showing 24px icons with tooltips; opens to icon + label and shifts the page content; state remembered in the browser).
- **Phone and tablet (`< 1024px`)**: the same sidebar opens as a drawer with backdrop and scroll lock, and the 70px bottom dock keeps `Home`, `Board`, elevated molten `+` FAB, `Agentes` hexagon icon, and `Métricas` (no counters).

### 3.1 Login (`#login` / unauthenticated state)
Reference: `acid-foundry-master-v2.html` (`01 Login`)
- **Branding**: Centered **CYBER SKYLINE** logo with `AI TOWN` / `SOFTWARE FACTORY`. **Do NOT render `"V2"`**.
- **Restricted Access Module**:
  - **Do NOT render** `"Cofre Do Operador"`, `"Acesso restrito ao dono"`, or the `"Acompanhe..."` subtext.
  - Instead, display the **animated Cyberpunk Restricted Access scanner**: moving hazard micro-trim, sweeping cyan laser scanline, pulsing cyber-lock shield (`RESTRICTED ACCESS`), transitioning smoothly to an unlocked Acid Emerald state (`ACCESS GRANTED`) on successful authentication.
- **Form**: Uppercase mono label `SENHA DO PAINEL`, password field with `Ver` / `Ocultar` toggle + molten-orange CTA (`Entrar no painel →`), posting JSON `{ "password": "..." }` to `POST /api/v1/login`. No theme button on the login screen (it follows the saved theme, defaulting to dark).
- **Footer**: Exact text **`created by Davi Holanda`** (replaces the old `"gVisor SANDBOX · SESSÃO HTTPS · ZERO-TRUST"` footer).

### 3.2 Overview (`#overview` — Visão Geral / "Sua vez")
Reference: `acid-foundry-master-v2.html` (`05 Visão`) & `web/dashboard/js/views/overview.js`
- **Factory Pulse Hero**: Chamfered status banner with luminous molten left rail, urgent owner summary, and 3 mono KPI tiles (`SUA VEZ`, `EM FORJA`, `AUTONOMIA`).
- **Priority Queue ("Sua vez" First)**: High-contrast owner action cards (`Aprovar feature`, `Desbloquear`, `Revisar PR de produção`, `accept_history`, etc.) with 1-tap actions and Claim-vs-Proof conflict indicators.
- **Horizontal "Em produção na fábrica" Rail**: Swipeable cards showing 8-segment pipeline progress bar, completion %, and active agent badge.
- **Squad Heartbeat**: 2×2 mobile / 4×1 desktop strip for `Lead`, `Engineer`, `Reviewer`, and `Housekeeper` live statuses.

### 3.3 Board (`#board` — Quadro Kanban, 8 Stages)
Reference: `acid-foundry-master-v2.html` (`06 Quadro`) & `web/dashboard/js/views/board.js`
- **Mobile Stage Rail**: Horizontally scrollable stage pill bar (`01`–`08` with counts) switching columns on mobile; full multi-column Kanban on desktop.
- **Filters**: Repo, Type (`Feature`, `Bug`, `Segurança`), Priority, and search.
- **Cards**: Repo + `#number`, priority/type badges, Claim-vs-Proof chip, animated energy sweep on active dev runs, `Mover →` action with HTTP `409` conflict recovery modal/banner.
- **Create Issue Modal**: Triggered from the elevated molten `+` FAB (`POST /api/v1/items`, parity with `create-modal.js`).

### 3.4 Item Detail & 2.5D Isometric Cyber-Factory Floor (`#item/{owner}/{repo}/{number}`)
Reference: `acid-foundry-master-v2.html` (`03 Fábrica 2.5D`), `acid-foundry-isometric-factory.html`, `web/dashboard/js/views/detail.js`, `web/dashboard/js/views/orchestration.js`
- **Header**: Back navigation, repo `#number`, 8-step mini pipeline progress bar + %, and primary controls (`Parar`, `Mover`, `Fechar`, `Tentar novamente`).
- **Claim vs. Verified Proof Split Card**: Side-by-side diagnostic comparing what the agent *claimed* vs. *verified GitHub reality* (checks, PR status, direct proof links).
- **2.5D Isometric Cyber-Factory Floor (Orchestration Visualization)**:
  - **CRITICAL**: Do **NOT** use a flat box-and-arrow DAG! Build the full **2.5D Isometric Cyber-Factory Floor** component (`<FactoryFloorIso />`) matching `acid-foundry-isometric-factory.html` and `acid-foundry-master-v2.html`:
    - Pure inline vector SVG (`viewBox="0 0 600 356"`) with extruded obsidian deck, glowing cyan floor grid, 3D isometric conveyor belts, traveling glowing 3D artifact cubes (`<animateMotion>` or CSS keyframe equivalents), clickable 3D workstations:
      - Verified emerald pedestal (accepted/joined parts)
      - Translucent cyan gVisor glass sandbox with animated robotic forge arm, laser scanline, and welding sparks (running build/code parts)
      - Amber-violet plasma welding arch (running secondary/integration parts)
      - Holographic wireframe QA scanner gate + launching PR cube (waiting/QA/join parts)
    - Supports single-part plans, multi-level plans (up to 20+ parts), failed parts (crimson hazard pulse), join conflicts, waiting parts with explicit reasons, and no-plan fallback.
  - **Full-Width Vertical Parts List**: Directly below the 2.5D scene on mobile (or paired cleanly on desktop) — zero cramped side-by-side boxes. Plain Portuguese live status describing what each agent is doing, progress bar, and expandable mini-logs.
- **Live Run Trace Accordion**: Parity with `detail.js` (`GET /api/v1/items/{owner}/{repo}/{number}/runs/{run_id}`), live polling clock, model/token metadata, rejected format problems, quota switch `retry_at`, truncated command outputs, stderr diagnostics.
- **Sticky Bottom Owner Command Console**: Always thumb-accessible bar with mode tabs (`Orientar`, `Pausar e ajustar`, `Pedir ajuste`) posting to `POST /api/v1/items/{owner}/{repo}/{number}/messages` (and showing message delivery states from `GET .../messages`).

### 3.5 Agents, Roles & CLIs (`#agents`)
Reference: `acid-foundry-master-v2.html` (`02 Agentes`), `web/dashboard/js/views/agents.js`, `web/dashboard/js/views/roles.js`
- **Host CLI Health Grid**: Must display all real project CLIs (`Codex`, `Claude Code`, `agy`, `pi`, plus `Hermes` where applicable) using their **official vector SVG logos** (`web/design/assets/cli-*.svg`), status badges, and one-tap copyable login command (**never** ask for raw tokens/credentials in the UI).
- **Role Fallback Chain Cards** (`Lead`, `Engineer`, `Reviewer`, `Housekeeper`):
  - Ordered list: `Principal → Reserva 1 → Reserva 2 → Reserva 3` with official CLI SVG logos.
  - **Drag & Drop Reordering**: Full drag-and-drop support (`⋮⋮` grip handle, pointer/HTML5 DnD or `@dnd-kit`/zero-inline-style equivalent) **plus** accessible `↑` / `↓` buttons for mobile touch and keyboard accessibility.
  - Persists via `PUT /api/v1/clis/roles/{role}` / `DELETE /api/v1/clis/roles/{role}` and runs live tests via `POST /api/v1/clis/roles/{role}/test`.
  - Preserves model catalog & per-role model controls (`GET /api/v1/models`, `POST /api/v1/models/refresh`, `PUT/DELETE /api/v1/models/{role}`, `POST /api/v1/models/{role}/test`).

### 3.6 Projects & Prepare Wizard (`#projects`)
Reference: `acid-foundry-master-v2.html` (`07 Projetos`), `web/dashboard/js/views/projects.js`, `web/dashboard/js/views/prepare.js`
- **Connected Repositories**: Cards with readiness pills (`CI OK`, `Labels`, `Contrato V2`), Pause/Resume/Disconnect actions, label bootstrap, and GitHub links.
- **5-Step Prepare Wizard**: `Diagnóstico → Escolhas → Pull request → Conexão → Conectado` with glowing cyan active step, diff preview, PR creation, refresh, retry, cancel, and connect endpoints (`/api/v1/preparations*`).

### 3.7 Metrics & Node Health (`#metrics`) — 100% Parity Required
Reference: `acid-foundry-master-v2.html` (`04 Métricas`), `web/dashboard/js/views/metrics.js`, `web/dashboard/js/views/time-bar.js`, `web/dashboard/js/views/task-metrics.js`
- **Filters**: Segmented period selector (`7 / 30 / 90 dias`) + Project selector.
- **Strict Null-Safety Rule**: Every `null` numeric/date metric **MUST** render as `"sem dados"` — **never** coerce `null` to `0`.
- **Hero Autonomy Card**: Animated SVG radial gauge (`stroke-dashoffset`) + sample context (`X de Y tarefas`).
- **All 9 Real KPIs**:
  1. `Entregas concluídas`
  2. `Testes de primeira`
  3. `Tempo mediano de entrega`
  4. `Esperando você`
  5. `Intervenções do dono`
  6. `Trocas de agente`
  7. `Tempo de agentes`
  8. `Execuções com falha`
  9. `Deploys que falharam`
- **Tarefas recentes**: Stacked horizontal SVG `time-bar` (`Agentes` / `CI` / `Esperando você` / `Outros`) with legend + expandable `<details>` table.
- **Tokens por agente & Limite diário da fábrica (hoje, UTC)**: Per-agent rows with **official CLI SVG logos**, token totals, cache hit %, and UTC daily budget bars (`Tokens`, `Execuções`) + expandable `<details>` usage tables.
- **Tempo médio por etapa**: All 7 active stages (`Backlog` through `Homologação`, excluding `done`) + expandable `<details>` table.
- **Máquinas (VPS)**: `Factory VPS` & `Handover VPS` cards with threshold-colored `Processador` (`cpu_pct`), `Memória` (`mem_pct`), and `Disco` (`disk_pct`) bars (`<70%` emerald, `70–84%` amber, `>=85%` crimson) plus `Último backup` (`last_backup_at`) and `Último teste de restauração` (`last_restore_test_at`).

### 3.8 Factory Health (`#health`)
Reference: `web/dashboard/js/views/health.js`
- Preserve the existing Factory Health diagnostic view (`GET /api/v1/health/factory`, `POST /api/v1/health/factory/investigate`) styled with the Acid Foundry design tokens, including `default`, `empty`, `error`, and `malicious` scenario handling.

---

## 4. Technical & Security Constraints for the React Migration

### 4.1 Strict CSP Compliance (Non-Negotiable)
`internal/dispatch/http.go` enforces:
```http
Content-Security-Policy: default-src 'self'; object-src 'none'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'
X-Content-Type-Options: nosniff
Referrer-Policy: no-referrer
```
Therefore, the React production bundle **MUST** satisfy:
1. **Zero inline `<script>` tags** (all JS loaded via external bundled module files from `'self'`).
2. **Zero inline `<style>` tags** and **zero inline `style="..."` attributes** in JSX (including dynamic progress widths! Use static CSS classes, quantized utility classes, CSS custom properties set via stylesheet classes, or SVG presentation attributes/viewBox geometry — verify with headless Chrome CSP checks in `test-browser.mjs`).
   - *Note*: The standalone HTML prototypes in `web/design/` contain inline `<style>`/`<script>` only because they are self-contained preview files; when migrating to React, extract all styles into compiled static CSS files.
3. **Zero external CDN requests**: Self-host `Space Grotesk`, `Plus Jakarta Sans`, and `JetBrains Mono` (`.woff2` files via `@fontsource/*` or local static assets bundled into `dist/`).
4. **Zero `dangerouslySetInnerHTML` / `innerHTML`**: Untrusted Markdown from GitHub issues, comments, and agent outputs must be rendered through a safe React AST/token renderer matching `web/dashboard/js/markdown.js` (`https://` links only, escaping all HTML, resilient against `malicious` XSS scenario).

### 4.2 Backend API & Live Stream Contract (`internal/dispatch/http.go`)
The React app must preserve 100% compatibility with existing Go dispatcher routes (same-origin cookie auth `factory_session`, `Content-Type: application/json`, and `Origin` header validation on mutating requests):
- **Auth**: `POST /api/v1/login`, `POST /api/v1/logout`
- **Board & Items**: `GET /api/v1/board`, `POST /api/v1/items`, `GET /api/v1/items/{owner}/{repo}/{number}`, `GET .../runs/{run_id}`, `GET/POST .../messages`, `POST .../move`, `POST .../retry`, `POST .../answer`, `POST .../stop`, `POST .../close`
- **Agents, Models & CLIs**: `GET /api/v1/agents`, `GET /api/v1/models`, `POST /api/v1/models/refresh`, `PUT/DELETE /api/v1/models/{role}`, `POST /api/v1/models/{role}/test`, `GET /api/v1/clis`, `PUT/DELETE /api/v1/clis/roles/{role}`, `POST /api/v1/clis/roles/{role}/test`
- **Projects & Preparations**: `GET /api/v1/projects`, `GET /api/v1/projects/available`, `POST /api/v1/projects/available/refresh`, `POST /api/v1/projects/check`, `POST /api/v1/projects`, `POST /api/v1/projects/{owner}/{repo}/{labels|pause|resume|disconnect}`, `GET/POST /api/v1/preparations`, `GET /api/v1/preparations/{owner}/{repo}`, `POST /api/v1/preparations/{owner}/{repo}/{retry|preview|pr|refresh|connect|cancel}`
- **Live Updates, Metrics & Health**: `GET /api/v1/stream` (SSE via `EventSource`), `GET /api/v1/metrics`, `GET /api/v1/health/factory`, `POST /api/v1/health/factory/investigate`

### 4.3 Packaging & Supply Chain Rules (per root `AGENTS.md`)
- `nodes/bright/images/dispatcher/Dockerfile` currently copies `web/dashboard/*` directly into `/srv/dashboard/`.
- When introducing a React + TypeScript + Vite build:
  - Pin any Node builder base image **by SHA-256 digest** in `nodes/bright/images/dispatcher/Dockerfile` (and update image lockfiles if applicable).
  - Keep `web/dashboard/dev/` mock scenarios (`default`, `empty`, `many`, `error`, `malicious`, `conflict`, `history`, `traces`, `orchestration`) working against the built React app and excluded from the production image.
  - Keep code & primary docs in English and Portuguese docs in sync (`README.md` / `README.pt-BR.md`).
  - Never commit infrastructure identifiers, private domains, or credentials.

### 4.4 Verification Checklist (When Implementing Later)
Before marking any future React migration complete:
1. Run dashboard tests across all dev scenarios (including strict CSP & XSS checks):
   ```sh
   make dashboard-test
   # or:
   node --test web/dashboard/dev/test-unit.mjs
   node --test web/dashboard/dev/test-browser.mjs
   ```
2. Run Go + Bright repository verification per root `AGENTS.md`:
   ```sh
   make cli-test cli-build broker-build
   make validate
   ```
3. Visually verify both **Mobile (390px)** and **Desktop (1280px+)** viewports against `web/design/acid-foundry-master-v2.html` and test Dark + Light (`[data-theme="light"]`) modes and `prefers-reduced-motion: reduce`.
