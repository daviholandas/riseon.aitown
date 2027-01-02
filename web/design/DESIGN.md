# AI Town Factory — Acid Foundry Design System

## 1. Visual Identity & Brand Thesis

**AI Town** is an **AI-Native Software Factory** where autonomous agents (`Lead`, `Engineer`, `Reviewer`, `Housekeeper`) refine specifications, build code inside isolated gVisor sandboxes, verify every delivery against cryptographic GitHub proofs, and ship to staging and production under the owner's explicit control.

**Official Brand Mark: CYBER SKYLINE**
- Three precision beveled cyber-factory monoliths rising from a glowing plasma cyan conduit bus (`#00E5FF`) with a molten forge orange central tower (`#FF6B00`), steel-slate flank spire, and three synchronized live telemetry beacons above the spires (cyan, molten orange, acid emerald).
- Represents the "town" of parallel autonomous agents forging software inside a single coordinated factory. Scales cleanly from 64px splash/hero lockup to 40px app icon and 16px favicon as a lightweight 1.2KB pure SVG component.

**Aesthetic Direction: Acid Foundry v2 (Unified Cyber-Industrial Telemetry)**
- **Atmosphere**: A precision cybernetic software forge — deep forged obsidian and gunmetal chassis surfaces punctuated by **Molten Foundry Orange (`#FF6B00`)** for active fabrication and owner actions, **Plasma Cyan (`#00E5FF`)** for live AI orchestration and neural data conduits, **Acid Signal Emerald (`#14F195`)** for verified GitHub proofs and autonomous health, and **Hazard Crimson (`#FF2A5F`)** for blocked work and agent Claim-vs-Proof conflicts.
- **Form Factor**: **Mobile-first** command experience. Every screen is engineered for thumb-first triage on 390px smartphones (compact telemetry header, floating bottom navigation dock with elevated molten `+` button, swipeable pipeline stage rail) and scales fluidly into a multi-column tactical control room on desktop (`>= 1024px`).
- **Functional Cyberpunk**: No decorative noise that hurts scannability. Glows, scan-sweeps, and animated data conduits exist exclusively to communicate **live operational state** (SSE live pulse, active agent run, dependency flow, urgent owner turn).
- **React & Strict-CSP Ready**: All tokens map 1:1 to CSS custom properties (`--af-*`), animations use declarative CSS `@keyframes` and SVG `stroke-dashoffset` classes (zero runtime inline styles, zero CDN dependencies in production, self-hosted fonts).

---

## 2. Color Palette & Semantic Tokens (Dark-First, Light-Ready)

### Chassis & Surfaces
- **Void Chassis (`--af-bg-void`)**: `#07090E` — App canvas with subtle 24px micro-grid (`rgba(0, 229, 255, 0.035)`).
- **Forged Panel (`--af-bg-surface`)**: `#0E121B` — Primary card and module container.
- **Elevated Plate (`--af-bg-elevated`)**: `#141B29` — Nested cards, modals, active stage pills, mobile bottom dock.
- **Hover / Active Plate (`--af-bg-hover`)**: `#1C2436` — Interactive surface feedback.
- **Steel Hairline (`--af-border-subtle`)**: `#202A40` — Default 1px structural border.
- **Chamfer Frame (`--af-border-strong`)**: `#324464` — Highlighted plates, focused inputs, hover frames.

### Typography Ink
- **Primary Ink (`--af-ink-primary`)**: `#F3F6FC` (Contrast > 15:1 on Void)
- **Secondary Ink (`--af-ink-secondary`)**: `#9AA9C4` (Contrast > 7:1 on Surface)
- **Muted Telemetry (`--af-ink-muted`)**: `#7D8CAB` on dark, `#566680` on light (Metadata labels, inactive rails)

> **Muted ink note**: the first version of this guide used `#647491`. It does not reach the WCAG AA 4.5:1 for normal
> text on Void (4.22), Surface (3.97) or Elevated (3.65). The dashboard uses `#7D8CAB` (5.89 / 5.54 / 5.09) and, for the
> light theme, `#566680` (5.22 / 5.82 / 4.98). The prototypes in this folder still show the old value.

### Brand & Operational Accents
- **Molten Forge Orange (`--af-forge`)**: `#FF6B00` | Hover `#FF852E` | Surface Tint `#261408` | Glow `rgba(255, 107, 0, 0.30)` — Primary CTA, active fabrication energy, brand core.
- **Plasma Cyan (`--af-plasma`)**: `#00E5FF` | Hover `#5CF0FF` | Surface Tint `#06222B` | Glow `rgba(0, 229, 255, 0.25)` — AI agents running, live orchestration conduits, active focus rings, SSE live stream.
- **Acid Signal Emerald (`--af-acid`)**: `#14F195` | Surface Tint `#072419` | Glow `rgba(20, 241, 149, 0.22)` — Verified GitHub CI/PR proof, accepted parts, healthy nodes, autonomy KPI.
- **Hazard Amber (`--af-warn`)**: `#FFB800` | Surface Tint `#291F06` — "Sua vez" owner decision required, pending review, quota warning.
- **Critical Crimson (`--af-crit`)**: `#FF2A5F` | Surface Tint `#2B0A14` | Glow `rgba(255, 42, 95, 0.28)` — Blocked items, failed checks, Agent Claim vs. GitHub Proof discrepancy.
- **Gate Violet (`--af-sec`)**: `#A855F7` | Surface Tint `#1F1033` — Sensitive items, security work, production deployment gate.

*Theme Extensibility*: Every component consumes semantic `--af-*` variables. Light Mode ("Cyber-Lab") can be added cleanly via `[data-theme="light"]` token overrides without changing component markup.

---

## 3. Typography System

- **Display & Headings**: `Space Grotesk` (600 SemiBold / 700 Bold, letter-spacing `-0.025em`) — Geometric cyber-industrial headings for page titles, hero banners, KPI numerals, and brand wordmark.
- **Interface Body**: `Plus Jakarta Sans` / `Inter` (400 Regular / 500 Medium / 600 SemiBold) — High-legibility UI copy, issue titles, descriptions, buttons, and forms on mobile viewports.
- **Telemetry & Code**: `JetBrains Mono` (500 Medium / 600 SemiBold, `font-variant-numeric: tabular-nums`) — Issue numbers (`#142`), PR refs (`PR #88`), stage indices (`04/08`), live elapsed timers (`02m 14s`), model IDs, CLI logs, and step traces.

### Type Scale (Mobile-First)
- **Hero Status / KPI Display**: `28px / 1.15` (Mobile) → `34px / 1.1` (Desktop), Space Grotesk 700
- **Section Heading**: `18px / 1.25`, Space Grotesk 700, uppercase micro-label companion (`10px`, JetBrains Mono, `0.12em` tracking)
- **Card Title**: `15px / 1.35`, Plus Jakarta Sans 600
- **Body**: `14px / 1.5`, Plus Jakarta Sans 400
- **Telemetry Badge / Chip**: `11px / 1.2`, JetBrains Mono 600

---

## 4. Geometry, Elevation & Component Language

- **Chamfered Foundry Silhouette**: Cards use a **10px** 45-degree top-right corner chamfer (`clip-path: polygon(0 0, calc(100% - 10px) 0, 100% 10px, 100% 100%, 0 100%)`), matching `acid-foundry-master-v2.html`.
- **Status Edge Rails**: Cards carry a `3px` luminous left status stripe (`--af-warn` for owner turn, `--af-plasma` for running agent, `--af-crit` for blocked/conflict, `--af-acid` for verified).
- **Nested Controls**: Clean `8px` border-radius for chips, filter pills, inputs, and action buttons so dense mobile UI stays sharp and tactile without visual clutter.
- **Touch Targets**: Minimum `44px × 44px` interactive tap targets on mobile for stage tabs, quick actions, and navigation dock items.
- **Claim vs. Proof Comparator**: Dedicated split diagnostic surface comparing what an AI agent *claimed* (amber/plasma badge) against *verified GitHub reality* (acid-green pass or crimson fail badge with direct proof link).

---

## 5. Animation & Micro-Interaction Grammar

1. **Live Telemetry Pulse**: Expanding concentric radar ring on SSE `AO VIVO` indicator and active agent badges (`2.2s ease-out infinite`).
2. **Molten Energy Sweep**: Translucent gradient scan (`#FF6B00` → `#00E5FF`) gliding across active build/run progress bars and live running cards (`2.8s linear infinite`).
3. **Neural Conduit Flow (Orchestration DAG)**: Animated dashed SVG edges (`stroke-dashoffset`) linking multi-agent plan parts (`waiting` → `running` → `accepted` → `joined`) to visualize real-time software assembly.
4. **Tactile Press & Lift**: Crisp `160ms cubic-bezier(0.22, 1, 0.36, 1)` border glow & 2px elevation lift on cards; subtle spring scale (`0.97`) on mobile button taps.
5. **Reduced Motion Compliance**: Full `@media (prefers-reduced-motion: reduce)` override disables continuous sweeps and pulses cleanly.

---

## 6. Mobile-First Navigation & Screen Architecture

### Persistent Chrome (Official Sidebar + Prototype Header & Dock)
- **Top Telemetry Header (`58px`)**: Hamburger button at the left of the official **CYBER SKYLINE** 3-spire emblem + `AI TOWN` wordmark, and live SSE status pill (`AO VIVO` with pulsing dot) at the right.
- **Sidebar (`#sidebar-nav`)**: Top group (`Visão`, `Quadro`, `Fábrica 2.5D`, `Agentes`, `Projetos`, `Métricas`, `Saúde`) and bottom group (`Novo item`, `Alertas`, `Atualizar`, `Tema`, `Sair`) with 24px line icons, hairline border, and plasma active outline/tint. On desktop (`>= 1024px`), it sits below the header as a narrow icon rail when closed (with hover and keyboard tooltips, remembered in the browser) and shifts page content when open. Below `1024px`, the same sidebar opens as a drawer over a dark backdrop with focus management and background scroll lock.
- **Bottom Floating Command Dock (`70px`, safe-area aware, below `1024px`)**: Fixed obsidian glass dock with 4 primary routes (`Visão`, `Quadro`, `Agentes` hexagon icon, `Métricas`, no counters) and centered elevated molten forge orange (`#FF6B00`) `+` FAB.

### Core Screens (Unified v2 Specification)
1. **Visão Geral ("Sua vez")**:
   - **Factory Pulse Hero**: Clean architectural status banner with subtle 45° top-right chamfer, luminous molten left rail, urgent summary, and 3 compact mono KPI telemetry tiles (`SUA VEZ`, `EM FORJA`, `AUTONOMIA`).
   - **Priority Queue — "Sua vez" First**: High-contrast owner action cards (`Aprovar feature`, `Desbloquear`, `Revisar PR de produção`) with immediate 1-tap action buttons and Claim-vs-Proof conflict alerts.
   - **Horizontal "Em produção na fábrica" Rail**: Swipeable cards with 8-segment stage bar, completion percentage, and active agent badge (`Engineer · Codex`).
   - **Squad Heartbeat**: 2×2 mobile / 4×1 desktop telemetry strip showing `Lead`, `Engineer`, `Reviewer`, and `Housekeeper` live status codes (`OK`, `RUN`, `SYNC`).
2. **Quadro / Pipeline Kanban (8 Stages)**:
   - **Mobile Stage Rail**: Horizontal scrollable pill rail with stage index (`01`–`08`), stage name, and item counts.
   - **Quick Filter Strip**: Repo, Type (`Feature`, `Bug`, `Segurança`), and Priority chips.
   - **Tactile Pipeline Cards**: Repo + `#number`, priority/type badges, Claim-vs-Proof chip, live progress sweep on active dev items, and `Mover →` action button.
3. **Detalhe & Foundry Assembly Line DAG**:
   - **Issue Telemetry Header**: Back button, repo `#number`, 8-step mini pipeline progress bar with percentage, and primary actions (`Parar`, `Mover`).
   - **Claim vs. Verified Proof Split Card**: Side-by-side verification panel comparing Agent Claim against Verified GitHub Checks/PR proof.
   - **2.5D Isometric Cyber-Factory Floor + Full-Width Parts List (Orquestração Multi-Agente)**: Top interactive 2.5D isometric vector SVG scene (extruded obsidian deck, glowing cyan grid, 3D conveyor belts carrying glowing artifact cubes between 4 clickable workstations — `P1` verified emerald schema pedestal, `P2` translucent cyan gVisor glass sandbox with forge arm & laser scanner, `P3` amber-violet plasma welding arch, `P4` holographic wireframe QA scanner dock) paired directly below (or side-by-side on desktop) with a spacious **full-width vertical list** of parts stating clearly in plain Portuguese what each agent is actively producing, with live progress bars and expandable mini-logs. Zero cramped side-by-side mobile cards.
   - **Live Execution Trace Timeline**: Expandable run accordion with live elapsed clock, model/token pill, and filterable step rows.
   - **Sticky Bottom Owner Command Console**: Always thumb-accessible bar with mode tabs (`Orientar`, `Pausar e ajustar`, `Pedir ajuste`) and molten-orange send CTA.

### Extended Screens (Round 2 Specification)
4. **Login**:
   - Centered **CYBER SKYLINE** hero emblem with `AI TOWN` / `SOFTWARE FACTORY` (no `V2` suffix) and animated plasma-forge horizon sweep.
   - Clean chamfered obsidian card featuring an **animated Cyberpunk Restricted Access scanner** (animated cyber-lock shield with sweeping laser scanline, subtle tactical hazard micro-trim, and pulsing `RESTRICTED ACCESS` status that transitions to `ACCESS GRANTED` on unlock — no redundant static headings or subtext).
   - Password input with visibility toggle, molten-orange CTA (`Entrar no painel →`), and footer signature **`created by Davi Holanda`**.
5. **Agentes, Papéis & CLIs**:
   - Host CLI health grid featuring all 4 project CLIs with their **official vector SVG brand logos**: **Codex** (OpenAI blossom), **Claude Code** (Claude starburst), **agy** (Google Antigravity mark), and **pi** (`pi.dev` geometric mark), with one-tap login command copy (never asks for raw credentials).
   - Role fallback chain cards (`Lead`, `Engineer`, `Reviewer`, `Housekeeper`) showing ordered `Principal → Reserva 1 → Reserva 2 → Reserva 3` with official CLI logos, **Drag & Drop reordering** (`⋮⋮` grip + accessible `↑` / `↓` buttons for mobile/keyboard), live test status badges, and chain connectivity test CTA.
6. **Projetos & Wizard de Preparação**:
   - Connected repository cards with readiness pills (`CI OK`, `Labels`, `Contrato V2`), live Pause/Resume toggle, and GitHub shortcut.
   - Embedded 5-step repository onboarding wizard (`Diagnóstico → Escolhas → Pull request → Conexão → Conectado`) with glowing cyan active step and diff preview summary.
7. **Métricas & Saúde dos Nós** (100% parity with `web/dashboard/js/views/metrics.js`):
   - Period segmented filter (`7 / 30 / 90 dias`) + Project selector.
   - Hero Autonomy card with animated SVG radial gauge + sample context (`X de Y tarefas`).
   - Full 9-KPI telemetry grid (`Entregas concluídas`, `Testes de primeira`, `Tempo mediano de entrega`, `Esperando você`, `Intervenções do dono`, `Trocas de agente`, `Tempo de agentes`, `Execuções com falha`, `Deploys que falharam`) with strict null-safe `"sem dados"` display.
   - **Tarefas recentes** with stacked horizontal time breakdown bars (`Agentes` / `CI` / `Esperando você` / `Outros`) + expandable table.
   - **Tokens por agente** (with official CLI logos + cache hit %) + **Limite diário da fábrica (hoje, UTC)** (Tokens & Execuções) + expandable usage tables.
   - **Tempo médio por etapa** (all 7 active stages: `Backlog` → `Homologação`) + expandable table.
   - **Máquinas (VPS)** (`Factory VPS`, `Handover VPS`) with threshold-colored `Processador`, `Memória`, `Disco` bars plus `Último backup` and `Último teste de restauração`.
