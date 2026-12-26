/**
 * AI Town Factory — DevSecOps Control Tower v2 (Hermes Webapp / Desktop plugin, plain ESM, no JSX).
 *
 * Seven views over the `/api/plugins/aitown-governance/*` backend (plugin_api.py):
 *   1. Atenção & Decisões   — human decisions only (spec/merge/production, loop caps, defects), parked queue, line health
 *   2. Fluxo & Sandboxes    — boards (switch/create/ad-hoc card), dispatcher, DevSecOps pipeline, live gVisor sandboxes, external repo migration, launcher & card filter
 *   3. Entrega              — Argo CD staging/production/platform, Forgejo/Woodpecker CI on head SHA, policy & drift
 *   4. Monitor              — Monitor -> Plan triage, source health, signals grouped by kind
 *   5. Agentes & Orçamentos — profiles (Forgejo/gateway + OAuth badges), budgets & kill-switch clear, auxiliary models, probes & capabilities
 *   6. Integrações          — GitHub App status, accessible-repository catalog (read-only; setup stays with the operator CLI)
 *   7. Métricas DORA+Sec    — DORA+Sec tiles, inline SVG Kanban/dispatch charts, Hub telemetry, VictoriaMetrics & TokenEconomizer
 *
 * Native Kanban stays in Hermes's built-in `/kanban` view, enriched synchronously via
 * `KANBAN_CARD_AREAS.badges` with governance, loop and budget state chips.
 * Uses only `@hermes/plugin-sdk`, `react`, and `react/jsx-runtime`, with `var(--ui-*)` semantic
 * theme variables and zero hardcoded hex/rgb colors or browser `prompt`/`confirm` popups.
 */
import { Fragment, jsx, jsxs } from "react/jsx-runtime";
import { useEffect, useMemo, useState } from "react";
import {
  Badge,
  Button,
  Checkbox,
  ConfirmDialog,
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Input,
  KANBAN_CARD_AREAS,
  PALETTE_AREA,
  ROUTES_AREA,
  SIDEBAR_NAV_AREA,
  STATUSBAR_AREAS,
  SearchField,
  StatusDot,
  Textarea,
  host,
  useMutation,
  useQuery,
  useQueryClient,
} from "@hermes/plugin-sdk";

const PLUGIN_ID = "aitown-governance";

const TABS = [
  { id: "attention", label: "Atenção & Decisões" },
  { id: "flow", label: "Fluxo & Sandboxes" },
  { id: "delivery", label: "Entrega" },
  { id: "monitor", label: "Monitor" },
  { id: "agents", label: "Agentes & Orçamentos" },
  { id: "integrations", label: "Integrações" },
  { id: "metrics", label: "Métricas DORA+Sec" },
];

const TRACKS = [
  { id: "routine-fix", label: "Routine fix", hint: "bump/CVE/correção pequena · risco routine" },
  { id: "feature-slice", label: "Feature slice", hint: "fatia vertical com .spec/ · risco feature" },
  { id: "architecture-initiative", label: "Architecture initiative", hint: "mudança sensível com spec aprovada" },
  { id: "repo-onboarding", label: "Repo onboarding", hint: "mise.toml + Makefile + AGENTS.md + CI (Draft PR, merge humano)" },
  { id: "baseline-remediation", label: "Baseline remediation", hint: "quarentena/ratchet para zerar CVEs e baseline-red · merge humano" },
];

const TRACK_SHORT = {
  "routine-fix": "routine",
  "feature-slice": "feature",
  "architecture-initiative": "arch",
  "repo-onboarding": "onboard",
  "baseline-remediation": "remed",
};

const STAGES = [
  { id: "plan", label: "Plan" },
  { id: "code", label: "Code" },
  { id: "build", label: "Build" },
  { id: "test", label: "Test" },
  { id: "release", label: "Release" },
  { id: "deploy", label: "Deploy" },
  { id: "operate", label: "Operate" },
];

const KANBAN_COLUMNS = ["triage", "todo", "ready", "running", "review", "blocked", "done"];

// Tracks only accept an existing forge repository; external URLs are migrated first.
const OWNER_REPO_RE = /^[A-Za-z0-9-]+\/[A-Za-z0-9._-]+$/;

// Sources returned by GET /monitor and the finding kinds each one produces.
const MONITOR_SOURCES = [
  {
    id: "victoriametrics",
    label: "VictoriaMetrics",
    hint: "Saúde de pods e deployments",
    kinds: ["crashloop_pods", "oom_killed_containers", "unavailable_deployments", "non_running_pods", "renovate_failed_jobs"],
  },
  { id: "argocd", label: "Argo CD", hint: "Drift e saúde das aplicações", kinds: ["argocd_drift"] },
  { id: "events", label: "K8s Events", hint: "Eventos Warning do cluster", kinds: ["warning_event"] },
  { id: "renovate_jobs", label: "Renovate", hint: "Jobs de atualização de dependências", kinds: ["renovate_job_failure"] },
  { id: "github", label: "Forge PRs", hint: "PRs de dependências classificados por risco", kinds: ["renovate_cve_pr"] },
];

const SIGNAL_KIND_LABELS = {
  crashloop_pods: "Pods em CrashLoop / erro de imagem",
  oom_killed_containers: "Containers encerrados por OOM",
  unavailable_deployments: "Deployments com réplicas indisponíveis",
  non_running_pods: "Pods Failed / Unknown",
  renovate_failed_jobs: "Jobs Renovate com falha (métrica)",
  argocd_drift: "Drift / saúde Argo CD",
  warning_event: "Eventos Warning K8s",
  renovate_job_failure: "Falhas de job Renovate",
  renovate_cve_pr: "PRs de dependências / CVE",
};

const MONITOR_ACTION_LABELS = {
  dispatch_routine_fix: "Despachar routine-fix",
  consolidated_triage: "Criar cartão de triagem consolidado",
  update_triage: "Atualizar cartão de triagem",
};

const MONITOR_GROUP_PREVIEW = 5;

const DECISION_KINDS = {
  merge_approval: { label: "Aprovar merge", variant: "default" },
  spec_approval: { label: "Aprovar spec/plano", variant: "default" },
  instruction_write_approval: { label: "Autorizar instrução", variant: "warn" },
  monitor_triage: { label: "Triagem Monitor", variant: "warn" },
  loop_escalation: { label: "Loop no limite", variant: "warn" },
  factory_defect: { label: "Defeito factory", variant: "destructive" },
  blocked: { label: "Bloqueio", variant: "outline" },
};

const SCOPED_INSTRUCTION_OPTIONS = [
  { value: "", label: "Não autorizar arquivo de instrução" },
  { value: "AGENTS.md", label: "Autorizar AGENTS.md neste cartão" },
  { value: "CLAUDE.md", label: "Autorizar CLAUDE.md neste cartão" },
  { value: "GEMINI.md", label: "Autorizar GEMINI.md neste cartão" },
  { value: ".cursorrules", label: "Autorizar .cursorrules neste cartão" },
  { value: ".cursor", label: "Autorizar .cursor/ neste cartão" },
  { value: ".claude", label: "Autorizar .claude/ neste cartão" },
  { value: ".agents", label: "Autorizar .agents/ neste cartão" },
  { value: "repo-instructions", label: "Autorizar todos os arquivos de instrução do repo" },
];

const RISKS = ["routine", "feature", "sensitive", "infra"];

const AUX_PROVIDERS = [
  "google-ai-ultra",
  "claude-subscription-directsdk-experimental",
  "openai-codex",
  "kilocode",
  "nous",
  "anthropic",
  "openrouter",
];

const PROFILE_ASSIGNEE_OPTIONS = [
  { value: "engineer", label: "engineer (implementação)" },
  { value: "reviewer", label: "reviewer (revisão independente)" },
  { value: "architect-lead", label: "architect-lead (decisão / triagem)" },
];

const SERVICE_LINK_META = [
  { key: "kanban", label: "Kanban", internalRoute: "/kanban" },
  { key: "forgejo", label: "Forgejo" },
  { key: "woodpecker", label: "Woodpecker CI" },
  { key: "argocd", label: "Argo CD" },
  { key: "grafana", label: "Grafana" },
  { key: "komodo", label: "Komodo" },
];

// ---------------------------------------------------------------------------
// Native Kanban card badge cache (sync pure lookup on /kanban)
// ---------------------------------------------------------------------------

const MAX_BADGE_CACHE_SIZE = 500;
const cardBadgeCache = new Map();

function trimBadgeText(text, maxChars) {
  const s = String(text || "").replace(/\s+/g, " ").trim();
  if (!s) return "";
  return s.length > maxChars ? `${s.slice(0, maxChars - 1).trimEnd()}…` : s;
}

function syncCardBadgeCache(tasks, haltedCards, budgetCards) {
  if (!Array.isArray(tasks) && !haltedCards && !Array.isArray(budgetCards)) return;
  const haltedSet = new Set();
  if (haltedCards && typeof haltedCards === "object") {
    for (const k of Object.keys(haltedCards)) haltedSet.add(String(k));
  }
  if (Array.isArray(budgetCards)) {
    for (const row of budgetCards) {
      if (row && row.halted && row.task_id) haltedSet.add(String(row.task_id));
    }
  }
  if (Array.isArray(tasks)) {
    for (const t of tasks) {
      if (!t || t.id == null) continue;
      const tid = String(t.id);
      const st = t.devsecops && typeof t.devsecops === "object" ? t.devsecops : {};
      const bp = Array.isArray(t.blocking_parents) ? t.blocking_parents : [];
      if (cardBadgeCache.size >= MAX_BADGE_CACHE_SIZE && !cardBadgeCache.has(tid)) {
        const firstKey = cardBadgeCache.keys().next().value;
        if (firstKey !== undefined) cardBadgeCache.delete(firstKey);
      }
      cardBadgeCache.set(tid, {
        track: st.track || null,
        stage: st.stage || null,
        risk_class: st.risk_class || t.risk_class || null,
        ci_pending: Boolean(st.ci_pending),
        escalated: Boolean(st.escalated),
        ci_fix_attempts: Number(st.ci_fix_attempts || 0),
        ci_fix_max: Number(st.ci_fix_max || 3),
        review_rounds: Number(st.review_rounds || 0),
        review_rounds_max: Number(st.review_rounds_max || 3),
        blocking_parents_count: bp.length,
        budget_halted: haltedSet.has(tid),
        pr_url: t.pr_url || null,
      });
    }
  } else if (haltedSet.size > 0) {
    for (const tid of haltedSet) {
      const existing = cardBadgeCache.get(tid);
      if (existing) cardBadgeCache.set(tid, { ...existing, budget_halted: true });
    }
  }
}

export function __syncBadgeCacheForTest(tasks, haltedCards, budgetCards) {
  cardBadgeCache.clear();
  syncCardBadgeCache(tasks, haltedCards, budgetCards);
}

function decorateKanbanCard(card, _board) {
  if (!card || card.id == null) return null;
  const meta = cardBadgeCache.get(String(card.id));
  if (!meta) return null;

  const out = [];
  if (meta.budget_halted) {
    out.push({
      label: "orçamento parado",
      tone: "red",
      tooltip: "Kill-switch de orçamento ativo neste cartão.",
    });
  }
  if (meta.escalated) {
    out.push({
      label: "escalado",
      tone: "red",
      tooltip: "Meso-loop atingiu o limite e requer decisão humana.",
    });
  }
  if (meta.ci_fix_attempts > 0) {
    const v = meta.ci_fix_attempts;
    const m = meta.ci_fix_max || 3;
    out.push({
      label: `CI-fix ${v}/${m}`,
      tone: v >= m ? "red" : "yellow",
      tooltip: `Ciclos automáticos de correção de CI: ${v} de ${m}.`,
    });
  }
  if (meta.review_rounds > 0) {
    const v = meta.review_rounds;
    const m = meta.review_rounds_max || 3;
    out.push({
      label: `review ${v}/${m}`,
      tone: v >= m ? "orange" : "sky",
      tooltip: `Rodadas de revisão automatizada: ${v} de ${m}.`,
    });
  }
  if (meta.ci_pending) {
    out.push({
      label: "CI pendente",
      tone: "cyan",
      tooltip: "Aguardando resultado de checks de CI no head SHA.",
    });
  }
  if (meta.blocking_parents_count > 0) {
    out.push({
      label: `pai ${meta.blocking_parents_count} pend.`,
      tone: "orange",
      tooltip: `Aguardando ${meta.blocking_parents_count} cartão(ões) pai(s).`,
    });
  }
  if (meta.risk_class === "sensitive" || meta.risk_class === "infra") {
    out.push({
      label: `risco: ${meta.risk_class}`,
      tone: "magenta",
      tooltip: `Mudança de risco ${meta.risk_class} exige aprovação humana.`,
    });
  }
  if (meta.track) {
    const shortName = TRACK_SHORT[meta.track] || meta.track;
    out.push({
      label: trimBadgeText(shortName, 22),
      tone: "blue",
      tooltip: `Trilha DevSecOps: ${meta.track}`,
    });
  }
  return out.length ? out.slice(0, 2) : null;
}

// ---------------------------------------------------------------------------
// Theme helpers & shared styles (strictly var(--ui-*) semantics, no hex/rgb)
// ---------------------------------------------------------------------------

function tint(colorVar, pct) {
  return `color-mix(in srgb, ${colorVar} ${pct}%, transparent)`;
}

const S = {
  page: {
    padding: "16px 20px 36px",
    maxWidth: "1220px",
    margin: "0 auto",
    display: "flex",
    flexDirection: "column",
    gap: "14px",
    color: "var(--ui-text-primary)",
  },
  row: { display: "flex", flexWrap: "wrap", alignItems: "center", gap: "8px" },
  between: { display: "flex", flexWrap: "wrap", alignItems: "center", justifyContent: "space-between", gap: "8px" },
  stack: { display: "flex", flexDirection: "column", gap: "10px" },
  grid2: { display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(340px, 1fr))", gap: "12px" },
  grid3: { display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(280px, 1fr))", gap: "12px" },
  kpiGrid: { display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(175px, 1fr))", gap: "10px" },
  barTrack: {
    width: "100%",
    height: "6px",
    borderRadius: "999px",
    background: "var(--ui-bg-tertiary)",
    overflow: "hidden",
    display: "flex",
  },
  card: {
    background: "var(--ui-bg-elevated)",
    border: "1px solid var(--ui-stroke-tertiary)",
    borderRadius: "8px",
    padding: "14px",
    display: "flex",
    flexDirection: "column",
    gap: "10px",
  },
  subbox: {
    background: "var(--ui-bg-tertiary)",
    border: "1px solid var(--ui-stroke-tertiary)",
    borderRadius: "6px",
    padding: "10px",
    display: "flex",
    flexDirection: "column",
    gap: "8px",
  },
  label: {
    display: "block",
    fontSize: "11px",
    fontWeight: 600,
    color: "var(--ui-text-secondary)",
    marginBottom: "3px",
  },
  muted: { fontSize: "12px", color: "var(--ui-text-secondary)" },
  mono: { fontFamily: "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace", fontSize: "12px" },
  select: {
    height: "30px",
    padding: "3px 8px",
    borderRadius: "5px",
    border: "1px solid var(--ui-stroke-secondary)",
    background: "var(--ui-bg-editor)",
    color: "var(--ui-text-primary)",
    fontSize: "12px",
  },
  pre: {
    margin: 0,
    padding: "10px",
    borderRadius: "6px",
    border: "1px solid var(--ui-stroke-tertiary)",
    background: "var(--ui-bg-editor)",
    color: "var(--ui-text-primary)",
    fontFamily: "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace",
    fontSize: "11px",
    whiteSpace: "pre-wrap",
    wordBreak: "break-word",
    maxHeight: "300px",
    overflowY: "auto",
  },
  tableWrap: { width: "100%", overflowX: "auto" },
  table: { width: "100%", borderCollapse: "collapse", fontSize: "12px" },
  th: {
    textAlign: "left",
    padding: "6px 8px",
    borderBottom: "1px solid var(--ui-stroke-secondary)",
    color: "var(--ui-text-tertiary)",
    fontSize: "10px",
    textTransform: "uppercase",
    letterSpacing: "0.04em",
  },
  td: {
    textAlign: "left",
    padding: "6px 8px",
    borderBottom: "1px solid var(--ui-stroke-tertiary)",
    verticalAlign: "top",
  },
  linkBtn: {
    background: "transparent",
    border: "none",
    padding: 0,
    margin: 0,
    color: "var(--ui-text-primary)",
    fontWeight: 600,
    fontSize: "12px",
    textAlign: "left",
    cursor: "pointer",
    textDecoration: "underline",
    textUnderlineOffset: "3px",
  },
  bannerWarn: {
    padding: "8px 10px",
    borderRadius: "6px",
    border: "1px solid var(--ui-yellow)",
    background: tint("var(--ui-yellow)", 12),
    color: "var(--ui-text-primary)",
    fontSize: "12px",
  },
  bannerErr: {
    padding: "8px 10px",
    borderRadius: "6px",
    border: "1px solid var(--ui-red)",
    background: tint("var(--ui-red)", 12),
    color: "var(--ui-text-primary)",
    fontSize: "12px",
  },
  bannerOk: {
    padding: "8px 10px",
    borderRadius: "6px",
    border: "1px solid var(--ui-green)",
    background: tint("var(--ui-green)", 10),
    color: "var(--ui-text-primary)",
    fontSize: "12px",
  },
  chipBtn: {
    display: "inline-flex",
    alignItems: "center",
    gap: "6px",
    height: "20px",
    padding: "0 7px",
    borderRadius: "4px",
    border: "1px solid var(--ui-stroke-tertiary)",
    background: "transparent",
    color: "var(--ui-text-secondary)",
    cursor: "pointer",
    fontSize: "11px",
  },
};

function parseError(err) {
  if (!err) return "Erro desconhecido";
  if (typeof err === "string") return err;
  if (typeof err.detail === "string") return err.detail;
  const raw = err.message ? String(err.message) : String(err);
  const m = raw.match(/^\d{3}:\s*(.*)$/s);
  const body = m ? m[1] : raw;
  try {
    const obj = JSON.parse(body);
    if (obj && typeof obj.detail === "string") return obj.detail;
    if (obj && typeof obj.message === "string") return obj.message;
  } catch { /* ignore */ }
  return body || raw;
}

function isSafeHttpUrl(url) {
  if (typeof url !== "string") return false;
  const trimmed = url.trim();
  return /^https?:\/\/[^\s"'<>]+$/i.test(trimmed);
}

async function openSafeExternal(ctx, url) {
  if (!isSafeHttpUrl(url)) {
    host.notifyError(new Error("URL externa inválida"), "Link externo inválido.");
    return;
  }
  const clean = url.trim();
  try {
    if (ctx && ctx.os && typeof ctx.os.openExternal === "function") {
      const opened = await ctx.os.openExternal(clean);
      if (opened !== false) return;
    }
    if (typeof window !== "undefined" && typeof window.open === "function") {
      window.open(clean, "_blank", "noopener,noreferrer");
      return;
    }
    throw new Error("O sistema recusou a abertura do link.");
  } catch (err) {
    if (typeof window !== "undefined" && typeof window.open === "function") {
      window.open(clean, "_blank", "noopener,noreferrer");
      return;
    }
    host.notifyError(err, "Não foi possível abrir o link externo.");
  }
}

function ConfigLink({ ctx, data, name, children }) {
  const url = data?.config_pr_links?.[name];
  return isSafeHttpUrl(url)
    ? jsxs("span", {
        children: [
          jsx("a", {
            href: url,
            target: "_blank",
            rel: "noopener noreferrer",
            onClick: (event) => {
              event.preventDefault();
              void openSafeExternal(ctx, url);
            },
            style: { color: "var(--ui-accent)" },
            children,
          }),
          jsx("span", { style: S.muted, children: " · Edite via PR para manter GitOps como fonte única de verdade." }),
        ],
      })
    : jsx("span", { style: S.muted, children: "Link de configuração indisponível." });
}

function StatusPill({ ok, warn, text }) {
  return jsx(Badge, { variant: ok ? "success" : warn ? "warn" : "destructive", children: text });
}

function CardBox({ title, subtitle, right, children }) {
  return jsxs("div", {
    style: S.card,
    children: [
      jsxs("div", {
        style: S.between,
        children: [
          jsxs("div", {
            children: [
              jsx("div", { style: { fontSize: "13px", fontWeight: 600 }, children: title }),
              subtitle ? jsx("div", { style: S.muted, children: subtitle }) : null,
            ],
          }),
          right || null,
        ],
      }),
      children,
    ],
  });
}

function CheckOption({ checked, onToggle, label }) {
  return jsxs("label", {
    style: { display: "inline-flex", alignItems: "center", gap: "6px", cursor: "pointer", fontSize: "12px" },
    children: [
      jsx(Checkbox, { checked: Boolean(checked), onCheckedChange: (v) => onToggle(Boolean(v)) }),
      jsx("span", { children: label }),
    ],
  });
}

function fmtNum(v, suffix, digits) {
  if (v == null || Number.isNaN(Number(v))) return "—";
  const n = Number(v);
  return `${Number.isInteger(n) ? n : n.toFixed(digits == null ? 1 : digits)}${suffix || ""}`;
}

function fmtCompact(v) {
  if (v == null || Number.isNaN(Number(v))) return "—";
  const n = Number(v);
  if (Math.abs(n) >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`;
  if (Math.abs(n) >= 1_000) return `${(n / 1_000).toFixed(1)}k`;
  return String(Math.round(n));
}

function fmtUsd(v) {
  if (v == null || Number.isNaN(Number(v))) return "—";
  return `$${Number(v).toFixed(2)}`;
}

function fmtAge(hours) {
  if (hours == null || Number.isNaN(Number(hours))) return "—";
  const h = Number(hours);
  if (h < 1) return `${Math.round(h * 60)} min`;
  if (h < 48) return `${h.toFixed(1)} h`;
  return `${(h / 24).toFixed(1)} d`;
}

function fmtTimestamp(ts) {
  if (ts == null || ts === "") return "—";
  const n = Number(ts);
  const d = Number.isFinite(n) ? new Date(n > 1e12 ? n : n * 1000) : new Date(String(ts));
  if (Number.isNaN(d.getTime())) return String(ts);
  return d.toLocaleString("pt-BR", { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" });
}

function shortSha(sha) {
  return sha ? String(sha).slice(0, 12) : "—";
}

function clampPct(v) {
  const n = Number(v);
  if (!Number.isFinite(n) || n < 0) return 0;
  return Math.min(100, n);
}

function ProgressBar({ pct, warnThreshold }) {
  const val = clampPct(pct);
  const warn = warnThreshold == null ? 80 : Number(warnThreshold);
  const fill = val >= 100 ? "var(--ui-red)" : val >= warn ? "var(--ui-yellow)" : "var(--ui-green)";
  return jsx("div", {
    style: S.barTrack,
    children: jsx("div", {
      style: {
        width: `${val}%`,
        height: "100%",
        background: fill,
        borderRadius: "999px",
        transition: "width 180ms ease",
      },
    }),
  });
}

function Kpi({ title, value, sub, tone }) {
  const accent = tone === "good" ? "var(--ui-green)" : tone === "warn" ? "var(--ui-yellow)" : tone === "bad" ? "var(--ui-red)" : null;
  return jsxs("div", {
    style: accent ? { ...S.subbox, borderColor: accent, background: tint(accent, 8) } : S.subbox,
    children: [
      jsx("div", { style: S.muted, children: title }),
      jsx("div", { style: { fontSize: "18px", fontWeight: 700 }, children: value }),
      sub ? jsx("div", { style: { ...S.muted, ...S.mono }, children: sub }) : null,
    ],
  });
}

function LoopMeter({ label, value, max }) {
  const v = Number(value || 0);
  const m = Number(max || 3);
  const tone = v >= m ? "var(--ui-red)" : v > 0 ? "var(--ui-yellow)" : "var(--ui-green)";
  return jsx("span", {
    title: `${label}: ${v}/${m}`,
    style: {
      ...S.mono,
      padding: "1px 6px",
      borderRadius: "4px",
      border: `1px solid ${tone}`,
      background: tint(tone, 12),
    },
    children: `${label} ${v}/${m}`,
  });
}

// ---------------------------------------------------------------------------
// Shared action hook + SDK Modal components (ConfirmDialog & Dialog)
// ---------------------------------------------------------------------------

function useCardActions(ctx, invalidate, ui) {
  const askConfirm = ui && ui.askConfirm;
  const askInput = ui && ui.askInput;
  const onDoneAction = ui && ui.onDoneAction;

  const mut = useMutation({
    mutationFn: ({ path, method, body }) => ctx.rest(path, { method: method || "POST", body }),
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  function act(taskId, action, board, note, extra) {
    return mut.mutateAsync(
      {
        path: "/workflows/cards/action",
        body: { task_id: taskId, action, board: board || null, note: note || null, ...(extra || {}) },
      },
    ).then((res) => {
      const prom = Number((res && res.promoted_dependents) || 0);
      const unlinked = Array.isArray(res && res.unlinked_parents) ? res.unlinked_parents.length : 0;
      const parts = [`Ação '${action}' aplicada (${taskId})`];
      if (Array.isArray(res && res.authorized_instruction_targets) && res.authorized_instruction_targets.length > 0) {
        parts.push(`autorizado: ${res.authorized_instruction_targets.join(", ")}`);
      }
      if (unlinked > 0) parts.push(`${unlinked} dependência(s) desvinculada(s)`);
      if (prom > 0) parts.push(`${prom} dependente(s) liberado(s)`);
      host.notify({ kind: "success", message: `${parts.join(" · ")}.` });
      invalidate();
      if (onDoneAction) onDoneAction(action, taskId);
      return res;
    });
  }

  function specify(taskId, board, assignee) {
    return mut.mutateAsync(
      {
        path: "/workflows/cards/specify",
        body: { task_id: taskId, board: board || null, assignee: assignee || null },
      },
    ).then((res) => {
      if (res && res.ok === false) {
        host.notifyError(new Error(res.reason || "Falha ao especificar cartão"), res.reason || "Não foi possível especificar o cartão");
        return res;
      }
      const titleMsg = res && res.new_title ? ` (${res.new_title})` : "";
      host.notify({ kind: "success", message: `Especificação IA gerada para ${taskId}${titleMsg}.` });
      invalidate();
      return res;
    });
  }

  function batch(taskIds, action, board, note) {
    return mut.mutateAsync(
      { path: "/workflows/cards/batch-action", body: { task_ids: taskIds, action, board: board || null, note: note || null } },
    ).then((res) => {
      host.notify({ kind: "success", message: `Lote '${action}': ${res.succeeded}/${res.requested} aplicado(s).` });
      invalidate();
      return res;
    });
  }

  function call(path, body, okMessage) {
    return mut.mutateAsync({ path, body }).then((res) => {
      host.notify({ kind: "success", message: okMessage });
      invalidate();
      return res;
    });
  }

  function reassign(taskId, currentAssignee, board) {
    const defaultVal = currentAssignee === "engineer" ? "reviewer" : "engineer";
    if (!askInput) return act(taskId, "reassign", board, null, { assignee: defaultVal });
    askInput({
      title: `Reatribuir cartão ${taskId}`,
      description: "Escolha o novo perfil responsável pela execução ou triagem deste cartão.",
      mode: "select",
      options: PROFILE_ASSIGNEE_OPTIONS,
      defaultValue: defaultVal,
      confirmLabel: "Reatribuir",
      onSubmit: (picked) => act(taskId, "reassign", board, null, { assignee: String(picked || defaultVal).trim() }),
    });
  }

  function archive(taskId, title, board) {
    const doArchive = () => act(taskId, "archive", board, "Arquivado via Torre de Controle");
    if (!askConfirm) return doArchive();
    askConfirm({
      title: `Arquivar cartão ${taskId}?`,
      description: title ? `Cartão: "${title}". Ele sairá das filas ativas do board.` : "Ele sairá das filas ativas do board.",
      confirmLabel: "Arquivar",
      destructive: true,
      onConfirm: doArchive,
    });
  }

  function promoteUnlink(taskId, blockingParents, board, assignee) {
    const ids = (blockingParents || []).map((p) => `${p.id} (${p.status})`).join(", ");
    const targetAssignee = assignee === "engineer" || assignee === "reviewer" ? assignee : "engineer";
    const doPromote = () =>
      act(taskId, "promote", board, null, {
        assignee: targetAssignee,
        unlink_parents: true,
        auto_dispatch: true,
      });
    if (!askConfirm) return doPromote();
    askConfirm({
      title: `Desvincular pai(s) e promover ${taskId}?`,
      description: `Dependência(s) atual(is): [${ids}]. Ao confirmar, o vínculo será removido e o cartão irá para READY (${targetAssignee}).`,
      confirmLabel: "Desvincular e promover",
      destructive: false,
      onConfirm: doPromote,
    });
  }

  function requestChanges(taskId, board) {
    if (!askInput) return Promise.resolve();
    askInput({
      title: `Solicitar ajustes em ${taskId}`,
      description: "Descreva objetivamente o que precisa ser corrigido antes da aprovação.",
      mode: "textarea",
      required: true,
      placeholder: "Ex.: Cobrir caso de borda X nos testes e corrigir lint.",
      confirmLabel: "Solicitar ajustes",
      onSubmit: (note) => act(taskId, "request_changes", board, String(note || "").trim()),
    });
  }

  function unblockWithNote(taskId, board, title, defaultInstructionTarget) {
    if (!askInput) return act(taskId, "unblock", board, null);
    askInput({
      title: `Decidir e retomar ${taskId}`,
      description: title ? `Cartão "${title}". A nota opcional será registrada no histórico e na diretriz de execução.` : "A nota opcional será registrada no cartão.",
      mode: "textarea",
      required: false,
      placeholder: "Nota ou decisão operacional (opcional)...",
      extraSelect: {
        label: "Autorização de escrita em arquivo de instrução (opcional)",
        options: SCOPED_INSTRUCTION_OPTIONS,
        defaultValue: defaultInstructionTarget || "",
      },
      confirmLabel: "Destravar e retomar",
      onSubmit: (note, instructionTarget) => {
        const cleanNote = String(note || "").trim() || null;
        const cleanTarget = String(instructionTarget || "").trim();
        const extra = cleanTarget ? { allow_instruction_write: [cleanTarget], auto_dispatch: true } : undefined;
        return act(taskId, "unblock", board, cleanNote, extra);
      },
    });
  }

  function authorizeInstructionWrite(taskId, board, targets, title) {
    const cleanTargets = Array.isArray(targets) ? targets.filter(Boolean) : [];
    if (cleanTargets.length === 0) return unblockWithNote(taskId, board, title);
    const label = cleanTargets.length === 1 ? cleanTargets[0] : "instruções do repositório";
    const doAuth = () =>
      act(taskId, "unblock", board, null, { allow_instruction_write: cleanTargets, auto_dispatch: true });
    if (!askConfirm) return doAuth();
    askConfirm({
      title: `Autorizar edição de ${label} em ${taskId}?`,
      description: `${title ? `Cartão "${title}". ` : ""}A permissão vale apenas no workspace deste cartão. A mudança continua exigindo Draft PR, revisão independente e merge humano.`,
      confirmLabel: "Autorizar e retomar",
      destructive: false,
      onConfirm: doAuth,
    });
  }

  function launchFollowup(taskId, board, followup) {
    const doLaunch = () =>
      mut.mutateAsync({
        path: `/workflows/cards/${encodeURIComponent(taskId)}/launch-followup`,
        body: { board: board || null, auto_dispatch: true },
      }).then((res) => {
        const created = res && res.launched && Array.isArray(res.launched.cards) ? res.launched.cards[0] : null;
        const message = res && res.already_exists
          ? `Próximo card já existe (${(res.card && res.card.id) || "—"}).`
          : `Próximo card criado (${(created && created.id) || "—"}).`;
        host.notify({ kind: "success", message });
        invalidate();
        return res;
      });
    if (!askConfirm) return doLaunch();
    askConfirm({
      title: `Iniciar próximo card a partir de ${taskId}?`,
      description: `${followup && followup.summary ? `Objetivo: "${followup.summary}". ` : ""}Um ${(followup && followup.template_id) || "feature-slice"} será criado${followup && followup.repo ? ` em ${followup.repo}` : ""} e despachado. Spec e merge continuam humanos.`,
      confirmLabel: "Iniciar próximo card",
      destructive: false,
      onConfirm: doLaunch,
    });
  }

  function concludeDefect(taskId, cause) {
    const doConclude = () => act(taskId, "approve_gate", "factory", "Defeito reverificado e concluído via Torre de Controle");
    if (!askConfirm) return doConclude();
    askConfirm({
      title: `Concluir defeito ${taskId}?`,
      description: `${cause ? `Causa: ${cause}. ` : ""}Confirme que a causa raiz da factory foi corrigida outside-in antes de encerrar.`,
      confirmLabel: "Concluir defeito",
      destructive: false,
      onConfirm: doConclude,
    });
  }

  return {
    act,
    specify,
    reassign,
    archive,
    promoteUnlink,
    requestChanges,
    unblockWithNote,
    authorizeInstructionWrite,
    launchFollowup,
    concludeDefect,
    batch,
    call,
    busy: mut.isPending,
  };
}

function ActionInputDialog({ spec, onClose }) {
  const [val, setVal] = useState("");
  const [extraVal, setExtraVal] = useState("");
  const [busy, setBusy] = useState(false);
  const [errMsg, setErrMsg] = useState(null);

  useEffect(() => {
    if (spec) {
      setVal(spec.defaultValue != null ? String(spec.defaultValue) : "");
      setExtraVal(spec.extraSelect ? String(spec.extraSelect.defaultValue || "") : "");
      setBusy(false);
      setErrMsg(null);
    }
  }, [spec]);

  if (!spec) return null;

  async function handleSubmit(event) {
    if (event && event.preventDefault) event.preventDefault();
    const trimmed = String(val || "").trim();
    if (spec.required && !trimmed) {
      setErrMsg("Preencha este campo para continuar.");
      return;
    }
    setBusy(true);
    setErrMsg(null);
    try {
      await spec.onSubmit(spec.mode === "select" ? String(val || "") : trimmed, String(extraVal || "").trim());
      onClose();
    } catch (err) {
      setErrMsg(parseError(err));
      setBusy(false);
    }
  }

  return jsx(Dialog, {
    open: Boolean(spec),
    onOpenChange: (open) => {
      if (!open && !busy) onClose();
    },
    children: jsxs(DialogContent, {
      style: { maxWidth: "520px", width: "min(92vw, 520px)" },
      children: [
        jsxs(DialogHeader, {
          children: [
            jsx(DialogTitle, { children: spec.title || "Entrada necessária" }),
            spec.description ? jsx(DialogDescription, { children: spec.description }) : null,
          ],
        }),
        jsxs("form", {
          onSubmit: handleSubmit,
          style: S.stack,
          children: [
            spec.mode === "select"
              ? jsx("select", {
                  style: { ...S.select, width: "100%" },
                  value: val,
                  onChange: (e) => setVal(e.target.value),
                  children: (spec.options || []).map((opt) =>
                    jsx("option", { value: opt.value, children: opt.label }, opt.value),
                  ),
                })
              : spec.mode === "textarea"
                ? jsx(Textarea, {
                    rows: 4,
                    value: val,
                    placeholder: spec.placeholder || "",
                    onChange: (e) => setVal(e.target.value),
                  })
                : jsx(Input, {
                    value: val,
                    placeholder: spec.placeholder || "",
                    onChange: (e) => setVal(e.target.value),
                  }),
            spec.extraSelect
              ? jsxs("div", {
                  style: S.stackTight,
                  children: [
                    spec.extraSelect.label
                      ? jsx("label", { style: S.muted, children: spec.extraSelect.label })
                      : null,
                    jsx("select", {
                      style: { ...S.select, width: "100%" },
                      value: extraVal,
                      onChange: (e) => setExtraVal(e.target.value),
                      children: (spec.extraSelect.options || []).map((opt) =>
                        jsx("option", { value: opt.value, children: opt.label }, opt.value),
                      ),
                    }),
                  ],
                })
              : null,
            errMsg ? jsx("div", { style: S.bannerErr, children: errMsg }) : null,
            jsxs(DialogFooter, {
              children: [
                jsx(Button, { type: "button", variant: "outline", disabled: busy, onClick: onClose, children: "Cancelar" }),
                jsx(Button, { type: "submit", disabled: busy, children: busy ? "Aplicando..." : spec.confirmLabel || "Confirmar" }),
              ],
            }),
          ],
        }),
      ],
    }),
  });
}

function CreateBoardDialog({ open, onClose, ctx, invalidate, onCreated }) {
  const [slug, setSlug] = useState("");
  const [name, setName] = useState("");
  const [desc, setDesc] = useState("");
  const [switchActive, setSwitchActive] = useState(true);
  const [errMsg, setErrMsg] = useState(null);

  useEffect(() => {
    if (open) {
      setSlug("");
      setName("");
      setDesc("");
      setSwitchActive(true);
      setErrMsg(null);
    }
  }, [open]);

  const mut = useMutation({
    mutationFn: (body) => ctx.rest("/workflows/boards", { method: "POST", body }),
    onSuccess: (res) => {
      const createdSlug = (res && res.board && res.board.slug) || slug.trim();
      host.notify({ kind: "success", message: `Board '${createdSlug}' criado com sucesso.` });
      invalidate();
      if (onCreated) onCreated(createdSlug);
      onClose();
    },
    onError: (err) => setErrMsg(parseError(err)),
  });

  if (!open) return null;

  function submit(e) {
    e.preventDefault();
    const cleanSlug = slug.trim().toLowerCase();
    if (!cleanSlug) {
      setErrMsg("Informe um slug válido (letras minúsculas, números e hífen).");
      return;
    }
    setErrMsg(null);
    mut.mutate({
      slug: cleanSlug,
      name: name.trim() || null,
      description: desc.trim() || null,
      switch: Boolean(switchActive),
    });
  }

  return jsx(Dialog, {
    open,
    onOpenChange: (v) => {
      if (!v && !mut.isPending) onClose();
    },
    children: jsxs(DialogContent, {
      style: { maxWidth: "520px", width: "min(92vw, 520px)" },
      children: [
        jsxs(DialogHeader, {
          children: [
            jsx(DialogTitle, { children: "Criar novo board Kanban" }),
            jsx(DialogDescription, { children: "Cria um board dedicado no Kanban do Hermes com workspace compartilhado." }),
          ],
        }),
        jsxs("form", {
          onSubmit: submit,
          style: S.stack,
          children: [
            jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "Slug do board *" }),
                jsx(Input, { value: slug, placeholder: "ex.: meu-produto", onChange: (e) => setSlug(e.target.value) }),
              ],
            }),
            jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "Nome de exibição (opcional)" }),
                jsx(Input, { value: name, placeholder: "Ex.: Meu Produto", onChange: (e) => setName(e.target.value) }),
              ],
            }),
            jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "Descrição (opcional)" }),
                jsx(Textarea, { rows: 2, value: desc, onChange: (e) => setDesc(e.target.value) }),
              ],
            }),
            jsx(CheckOption, { checked: switchActive, onToggle: setSwitchActive, label: "Definir este novo board como board ativo" }),
            errMsg ? jsx("div", { style: S.bannerErr, children: errMsg }) : null,
            jsxs(DialogFooter, {
              children: [
                jsx(Button, { type: "button", variant: "outline", disabled: mut.isPending, onClick: onClose, children: "Cancelar" }),
                jsx(Button, { type: "submit", disabled: mut.isPending, children: mut.isPending ? "Criando..." : "Criar board" }),
              ],
            }),
          ],
        }),
      ],
    }),
  });
}

function CreateCardDialog({ open, onClose, ctx, board, repos, invalidate }) {
  const [title, setTitle] = useState("");
  const [assignee, setAssignee] = useState("architect-lead");
  const [repo, setRepo] = useState("");
  const [priority, setPriority] = useState("1");
  const [triage, setTriage] = useState(true);
  const [goalMode, setGoalMode] = useState(true);
  const [body, setBody] = useState("");
  const [errMsg, setErrMsg] = useState(null);

  useEffect(() => {
    if (open) {
      setTitle("");
      setAssignee("architect-lead");
      setRepo(Array.isArray(repos) && repos[0] ? repos[0] : "");
      setPriority("1");
      setTriage(true);
      setGoalMode(true);
      setBody("");
      setErrMsg(null);
    }
  }, [open]);

  const mut = useMutation({
    mutationFn: (payload) => ctx.rest("/workflows/cards", { method: "POST", body: payload }),
    onSuccess: (res) => {
      const cid = (res && res.card && res.card.id) || (res && res.id) || "novo";
      host.notify({ kind: "success", message: `Cartão ${cid} criado no board '${board || "ativo"}'.` });
      invalidate();
      onClose();
    },
    onError: (err) => setErrMsg(parseError(err)),
  });

  if (!open) return null;

  function submit(e) {
    e.preventDefault();
    if (!title.trim()) {
      setErrMsg("Informe o título do cartão.");
      return;
    }
    setErrMsg(null);
    mut.mutate({
      title: title.trim(),
      body: body.trim() || null,
      assignee: assignee || null,
      priority: Number(priority) || 1,
      triage: Boolean(triage),
      board: board || null,
      repo: repo.trim() || null,
      goal_mode: assignee === "engineer" ? Boolean(goalMode) : null,
      goal_max_turns: assignee === "engineer" && goalMode ? 12 : null,
    });
  }

  return jsx(Dialog, {
    open,
    onOpenChange: (v) => {
      if (!v && !mut.isPending) onClose();
    },
    children: jsxs(DialogContent, {
      style: { maxWidth: "600px", width: "min(92vw, 600px)" },
      children: [
        jsxs(DialogHeader, {
          children: [
            jsx(DialogTitle, { children: "Novo cartão ad-hoc" }),
            jsx(DialogDescription, { children: `Cria um cartão diretamente no board '${board || "ativo"}'. Cartões para workers passam pela validação de prontidão.` }),
          ],
        }),
        jsxs("form", {
          onSubmit: submit,
          style: S.stack,
          children: [
            jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "Título *" }),
                jsx(Input, { value: title, placeholder: "Ex.: Investigar latência de endpoint", onChange: (e) => setTitle(e.target.value) }),
              ],
            }),
            jsxs("div", {
              style: S.grid3,
              children: [
                jsxs("div", {
                  children: [
                    jsx("label", { style: S.label, children: "Responsável" }),
                    jsx("select", {
                      style: { ...S.select, width: "100%" },
                      value: assignee,
                      onChange: (e) => setAssignee(e.target.value),
                      children: PROFILE_ASSIGNEE_OPTIONS.map((opt) =>
                        jsx("option", { value: opt.value, children: opt.value }, opt.value),
                      ),
                    }),
                  ],
                }),
                jsxs("div", {
                  children: [
                    jsx("label", { style: S.label, children: "Repositório (owner/repo)" }),
                    jsx(Input, {
                      value: repo,
                      placeholder: "owner/repo",
                      list: "riseon-tracked-repos",
                      onChange: (e) => setRepo(e.target.value),
                    }),
                  ],
                }),
                jsxs("div", {
                  children: [
                    jsx("label", { style: S.label, children: "Prioridade (0-100)" }),
                    jsx(Input, {
                      type: "number",
                      min: "0",
                      max: "100",
                      value: priority,
                      onChange: (e) => setPriority(e.target.value),
                    }),
                  ],
                }),
              ],
            }),
            jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "Descrição / critérios de aceite" }),
                jsx(Textarea, { rows: 4, value: body, placeholder: "Contexto, critério de conclusão e `.spec/<id>.md` quando aplicável.", onChange: (e) => setBody(e.target.value) }),
              ],
            }),
            jsxs("div", {
              style: S.row,
              children: [
                jsx(CheckOption, { checked: triage, onToggle: setTriage, label: "Iniciar em TRIAGE" }),
                assignee === "engineer" ? jsx(CheckOption, { checked: goalMode, onToggle: setGoalMode, label: "Goal mode (12 turnos)" }) : null,
              ],
            }),
            errMsg ? jsx("div", { style: S.bannerErr, children: errMsg }) : null,
            jsxs(DialogFooter, {
              children: [
                jsx(Button, { type: "button", variant: "outline", disabled: mut.isPending, onClick: onClose, children: "Cancelar" }),
                jsx(Button, { type: "submit", disabled: mut.isPending, children: mut.isPending ? "Criando..." : "Criar cartão" }),
              ],
            }),
          ],
        }),
      ],
    }),
  });
}

function CardDetailDialog({ ctx, target, onClose, ui, invalidate }) {
  const [innerTab, setInnerTab] = useState("body");
  const taskId = target && target.taskId;
  const board = target && target.board;

  useEffect(() => {
    if (taskId) setInnerTab("body");
  }, [taskId]);

  const detailQ = useQuery({
    queryKey: [ctx.source, "card-detail", taskId || "", board || ""],
    enabled: Boolean(taskId),
    queryFn: () => {
      const qs = new URLSearchParams();
      if (board) qs.set("board", board);
      qs.set("include_ci", "true");
      return ctx.rest(`/workflows/cards/${encodeURIComponent(taskId)}?${qs.toString()}`);
    },
  });

  const clearMut = useMutation({
    mutationFn: (payload) => ctx.rest("/budgets/clear", { method: "POST", body: payload }),
    onSuccess: (res) => {
      host.notify({
        kind: "success",
        message: `Kill-switch do cartão ${taskId} liberado${res && res.unblocked ? " e cartão destravado" : ""}.`,
      });
      invalidate();
      detailQ.refetch && detailQ.refetch();
    },
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  const actions = useCardActions(ctx, () => {
    invalidate();
    if (detailQ.refetch) detailQ.refetch();
  }, ui);

  if (!target || !taskId) return null;

  const detail = detailQ.data || {};
  const card = detail.card || {};
  const comments = Array.isArray(detail.comments) ? detail.comments : [];
  const runs = Array.isArray(detail.runs) ? detail.runs : [];
  const events = Array.isArray(detail.events) ? detail.events : [];
  const budget = detail.budget || null;
  const ci = detail.ci || null;
  const devsec = card.devsecops || {};
  const bp = Array.isArray(card.blocking_parents) ? card.blocking_parents : [];
  const status = String(card.status || "").toLowerCase();
  const resolvedBoard = detail.board || board || null;
  const workerTarget = card.assignee === "engineer" || card.assignee === "reviewer" ? card.assignee : "engineer";

  return jsx(Dialog, {
    open: Boolean(taskId),
    onOpenChange: (v) => {
      if (!v) onClose();
    },
    children: jsxs(DialogContent, {
      style: { maxWidth: "860px", width: "min(94vw, 860px)", maxHeight: "88vh", overflowY: "auto" },
      children: [
        jsxs(DialogHeader, {
          children: [
            jsx(DialogTitle, { children: card.title || `Cartão ${taskId}` }),
            jsx(DialogDescription, {
              children: `Board: ${resolvedBoard || "—"} · ID: ${taskId} · Status: ${card.status || "—"} · Responsável: ${card.assignee || "sem dono"}`,
            }),
          ],
        }),

        detailQ.isLoading
          ? jsx("div", { style: S.muted, children: "Carregando detalhes completos do cartão..." })
          : detailQ.isError
            ? jsx("div", { style: S.bannerErr, children: `Falha ao carregar cartão: ${parseError(detailQ.error)}` })
            : jsxs("div", {
                style: S.stack,
                children: [
                  jsxs("div", {
                    style: S.row,
                    children: [
                      card.status ? jsx(Badge, { variant: "default", children: String(card.status).toUpperCase() }) : null,
                      card.assignee ? jsx(Badge, { variant: "outline", children: card.assignee }) : null,
                      devsec.track ? jsx(Badge, { variant: "outline", children: devsec.track }) : null,
                      devsec.stage ? jsx(Badge, { variant: "outline", children: `estágio: ${devsec.stage}` }) : null,
                      devsec.goal_mode ? jsx(Badge, { variant: "outline", children: `goal ${devsec.goal_max_turns || 12}t` }) : null,
                      jsx(LoopMeter, { label: "CI-fix", value: devsec.ci_fix_attempts, max: devsec.ci_fix_max }),
                      jsx(LoopMeter, { label: "review", value: devsec.review_rounds, max: devsec.review_rounds_max }),
                      isSafeHttpUrl(card.pr_url)
                        ? jsx(Button, {
                            size: "xs",
                            variant: "outline",
                            onClick: () => openSafeExternal(ctx, card.pr_url),
                            children: detail.pr_number ? `Abrir PR ${detail.pr_number}` : "Abrir PR",
                          })
                        : null,
                    ],
                  }),

                  card.blocked_reason ? jsx("div", { style: S.bannerWarn, children: `Motivo de bloqueio/atenção: ${card.blocked_reason}` }) : null,
                  card.parked_reason && !card.blocked_reason ? jsx("div", { style: S.muted, children: card.parked_reason }) : null,

                  budget
                    ? jsxs("div", {
                        style: S.subbox,
                        children: [
                          jsxs("div", {
                            style: S.between,
                            children: [
                              jsx("div", {
                                style: { fontWeight: 600, fontSize: "12px" },
                                children: `Orçamento do cartão (risco ${budget.risk || "feature"})`,
                              }),
                              jsxs("div", {
                                style: S.row,
                                children: [
                                  jsx("span", {
                                    style: { ...S.mono, ...S.muted },
                                    children: `${fmtCompact(budget.total_tokens)} / ${fmtCompact(budget.limit_tokens)} tokens · ${fmtUsd(budget.cost_usd)} / ${fmtUsd(budget.limit_usd)}`,
                                  }),
                                  budget.halted ? jsx(Badge, { variant: "destructive", children: "kill-switch ativo" }) : null,
                                  budget.halted && ui && ui.askConfirm
                                    ? jsx(Button, {
                                        size: "xs",
                                        variant: "destructiveOutline",
                                        disabled: clearMut.isPending,
                                        onClick: () =>
                                          ui.askConfirm({
                                            title: `Liberar kill-switch do cartão ${taskId}?`,
                                            description: "Limpa o bloqueio de orçamento deste cartão e o destrava na fila Kanban.",
                                            confirmLabel: "Liberar e destravar",
                                            destructive: true,
                                            onConfirm: () =>
                                              clearMut.mutateAsync({
                                                scope: "card",
                                                subject: String(taskId),
                                                board: resolvedBoard,
                                                unblock: true,
                                              }),
                                          }),
                                        children: "Liberar kill-switch",
                                      })
                                    : null,
                                ],
                              }),
                            ],
                          }),
                          jsx(ProgressBar, { pct: budget.pct_tokens != null ? budget.pct_tokens : budget.pct_usd }),
                        ],
                      })
                    : null,

                  ci
                    ? jsxs("div", {
                        style: S.subbox,
                        children: [
                          jsxs("div", {
                            style: S.between,
                            children: [
                              jsx("div", { style: { fontWeight: 600, fontSize: "12px" }, children: `CI do PR (${ci.repo || detail.pr_repo || "—"})` }),
                              ci.error
                                ? jsx(Badge, { variant: "warn", children: "erro ao consultar CI" })
                                : jsx(StatusPill, {
                                    ok: ci.all_green === true,
                                    warn: ci.all_green == null,
                                    text: ci.all_green ? "Checks verdes" : ci.all_green === false ? "Falha/pendente" : "Sem veredito",
                                  }),
                            ],
                          }),
                          ci.error ? jsx("div", { style: S.muted, children: ci.error }) : null,
                        ],
                      })
                    : null,

                  jsxs("div", {
                    style: S.row,
                    children: [
                      status === "triage"
                        ? jsxs(Fragment, {
                            children: [
                              !String(card.title || "").startsWith("DF — ")
                                ? jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.specify(taskId, resolvedBoard, card.assignee), children: "Especificar (IA)" })
                                : null,
                              jsx(Button, { size: "xs", disabled: actions.busy, onClick: () => actions.act(taskId, "promote", resolvedBoard, null, { assignee: workerTarget, auto_dispatch: true }), children: `Promover → ${workerTarget}` }),
                            ],
                          })
                        : null,
                      status === "todo"
                        ? bp.length > 0
                          ? jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.promoteUnlink(taskId, bp, resolvedBoard, card.assignee), children: "Desvincular pai & Promover" })
                          : jsx(Button, { size: "xs", disabled: actions.busy, onClick: () => actions.act(taskId, "promote", resolvedBoard, null, { assignee: workerTarget, auto_dispatch: true }), children: `Promover → ${workerTarget}` })
                        : null,
                      card.followup_objective
                        ? jsx(Button, { size: "xs", disabled: actions.busy, onClick: () => actions.launchFollowup(taskId, resolvedBoard, card.followup_objective), children: "Iniciar próximo card" })
                        : null,
                      status === "blocked"
                        ? jsx(Button, { size: "xs", disabled: actions.busy, onClick: () => actions.unblockWithNote(taskId, resolvedBoard, card.title), children: "Destravar" })
                        : null,
                      (card.available_actions || []).includes("request_review")
                        ? jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.act(taskId, "request_review", resolvedBoard, null, { auto_dispatch: true }), children: "Enviar p/ Review" })
                        : null,
                      status === "review"
                        ? jsxs(Fragment, {
                            children: [
                              jsx(Button, { size: "xs", disabled: actions.busy, onClick: () => actions.act(taskId, "approve_gate", resolvedBoard), children: "Aprovar & concluir" }),
                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.requestChanges(taskId, resolvedBoard), children: "Solicitar ajustes" }),
                            ],
                          })
                        : null,
                      status !== "done" && status !== "archived"
                        ? jsxs(Fragment, {
                            children: [
                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.reassign(taskId, card.assignee, resolvedBoard), children: "Reatribuir" }),
                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.archive(taskId, card.title, resolvedBoard), children: "Arquivar" }),
                            ],
                          })
                        : null,
                    ],
                  }),

                  jsxs("div", {
                    style: { ...S.row, borderBottom: "1px solid var(--ui-stroke-tertiary)", paddingBottom: "6px" },
                    children: [
                      jsx(Button, { size: "xs", variant: innerTab === "body" ? "default" : "outline", onClick: () => setInnerTab("body"), children: "Descrição" }),
                      jsx(Button, { size: "xs", variant: innerTab === "comments" ? "default" : "outline", onClick: () => setInnerTab("comments"), children: `Comentários (${comments.length})` }),
                      jsx(Button, { size: "xs", variant: innerTab === "runs" ? "default" : "outline", onClick: () => setInnerTab("runs"), children: `Execuções (${runs.length})` }),
                      jsx(Button, { size: "xs", variant: innerTab === "events" ? "default" : "outline", onClick: () => setInnerTab("events"), children: `Eventos (${events.length})` }),
                    ],
                  }),

                  innerTab === "body"
                    ? jsx("pre", { style: S.pre, children: card.body || "(Sem descrição registrada no cartão.)" })
                    : innerTab === "comments"
                      ? comments.length === 0
                        ? jsx("div", { style: S.muted, children: "Nenhum comentário registrado." })
                        : jsx("div", {
                            style: { ...S.stack, maxHeight: "300px", overflowY: "auto" },
                            children: comments.map((c, idx) =>
                              jsxs(
                                "div",
                                {
                                  style: S.subbox,
                                  children: [
                                    jsxs("div", {
                                      style: S.between,
                                      children: [
                                        jsx("span", { style: { fontWeight: 600, fontSize: "12px" }, children: c.author || "sistema" }),
                                        jsx("span", { style: S.muted, children: fmtTimestamp(c.created_at) }),
                                      ],
                                    }),
                                    jsx("div", { style: { fontSize: "12px", whiteSpace: "pre-wrap", wordBreak: "break-word" }, children: c.body || "" }),
                                  ],
                                },
                                c.id || idx,
                              ),
                            ),
                          })
                      : innerTab === "runs"
                        ? runs.length === 0
                          ? jsx("div", { style: S.muted, children: "Nenhuma execução registrada ainda." })
                          : jsx("div", {
                              style: { ...S.tableWrap, maxHeight: "300px", overflowY: "auto" },
                              children: jsxs("table", {
                                style: S.table,
                                children: [
                                  jsx("thead", {
                                    children: jsx("tr", {
                                      children: ["Perfil", "Status / Resultado", "Modelo", "Tokens / USD", "Início"].map((h) => jsx("th", { style: S.th, children: h }, h)),
                                    }),
                                  }),
                                  jsx("tbody", {
                                    children: runs.map((r, idx) =>
                                      jsxs(
                                        "tr",
                                        {
                                          children: [
                                            jsx("td", { style: { ...S.td, ...S.mono }, children: r.profile || "—" }),
                                            jsx("td", { style: S.td, children: `${r.status || "—"} / ${r.outcome || "—"}` }),
                                            jsx("td", { style: { ...S.td, ...S.mono }, children: r.model || "—" }),
                                            jsx("td", { style: { ...S.td, ...S.mono }, children: `${fmtCompact(r.total_tokens)} · ${fmtUsd(r.cost_usd)}` }),
                                            jsx("td", { style: S.td, children: fmtTimestamp(r.started_at) }),
                                          ],
                                        },
                                        r.id || idx,
                                      ),
                                    ),
                                  }),
                                ],
                              }),
                            })
                        : events.length === 0
                          ? jsx("div", { style: S.muted, children: "Nenhum evento registrado." })
                          : jsx("div", {
                              style: { ...S.stack, maxHeight: "300px", overflowY: "auto" },
                              children: events.map((ev, idx) =>
                                jsxs(
                                  "div",
                                  {
                                    style: S.between,
                                    children: [
                                      jsx("span", { style: { ...S.mono, fontWeight: 600 }, children: ev.kind || "event" }),
                                      jsx("span", { style: S.muted, children: fmtTimestamp(ev.created_at) }),
                                    ],
                                  },
                                  ev.id || idx,
                                ),
                              ),
                            }),
                ],
              }),

        jsx(DialogFooter, {
          children: jsx(Button, { type: "button", variant: "outline", onClick: onClose, children: "Fechar" }),
        }),
      ],
    }),
  });
}

// ---------------------------------------------------------------------------
// Statusbar compact chip + background cache warmer for /kanban card badges
// ---------------------------------------------------------------------------

function FactoryStatusChip({ ctx }) {
  const ovQ = useQuery({
    queryKey: [ctx.source, "overview"],
    queryFn: () => ctx.rest("/overview"),
    refetchInterval: 15000,
    retry: 1,
  });
  const wfQ = useQuery({
    queryKey: [ctx.source, "flow", ""],
    queryFn: () => ctx.rest("/workflows"),
    refetchInterval: 30000,
    staleTime: 15000,
    retry: 1,
  });
  const budgetsQ = useQuery({
    queryKey: [ctx.source, "budgets", ""],
    queryFn: () => ctx.rest("/budgets"),
    refetchInterval: 30000,
    staleTime: 15000,
    retry: 1,
  });

  useEffect(() => {
    const tasks = wfQ.data && Array.isArray(wfQ.data.tasks) ? wfQ.data.tasks : null;
    const haltedCards = budgetsQ.data ? budgetsQ.data.halted_cards : null;
    const budgetCards = budgetsQ.data ? budgetsQ.data.cards : null;
    if (tasks || haltedCards || budgetCards) syncCardBadgeCache(tasks, haltedCards, budgetCards);
  }, [wfQ.data, budgetsQ.data]);

  const data = ovQ.data;
  const active = Boolean(data && data.dispatcher_active);
  const decisions = Number((data && data.decision_requests_count) || 0);
  const drifted = Number((data && data.drifted_count) || 0);
  const halted = Number((data && data.budgets && data.budgets.halted_count) || 0);
  const sbxActive = data && data.sandboxes ? Number(data.sandboxes.active_count || 0) : Number((data && data.active_workers) || 0);
  const sbxMax = data && data.sandboxes && data.sandboxes.max_concurrent != null ? Number(data.sandboxes.max_concurrent) : Number((data && data.max_in_progress) || 3);

  const tone = ovQ.isError || !data ? "muted" : halted > 0 ? "bad" : decisions > 0 || !active || drifted > 0 ? "warn" : "good";
  const label = data
    ? `Factory ${active ? "ON" : "OFF"} ${sbxActive}/${sbxMax}${decisions > 0 ? ` · ⚖${decisions}` : ""}${halted > 0 ? ` · ⛔${halted}` : ""}${drifted > 0 ? ` · Δ${drifted}` : ""}`
    : "Factory";

  return jsxs("button", {
    type: "button",
    style: S.chipBtn,
    title: data
      ? `Board: ${data.current_board} | Sandboxes: ${sbxActive}/${sbxMax} | Decisões: ${decisions} | Kill-switches: ${halted} | Lead: ${data.lead_model} | Policy: ${data.policy_digest}`
      : "Abrir AI Town Factory Control Tower",
    onClick: () => host.navigate("/factory"),
    children: [jsx(StatusDot, { tone }), jsx("span", { style: S.mono, children: label })],
  });
}

// ---------------------------------------------------------------------------
// View 1: Atenção & Decisões
// ---------------------------------------------------------------------------

function AttentionView({ ctx, data, invalidate, ui }) {
  const needs = Array.isArray(data.needs_you) ? data.needs_you : [];
  const parked = Array.isArray(data.parked_queue) ? data.parked_queue : [];
  const defects = Array.isArray(data.factory_defects) ? data.factory_defects : [];
  const lh = data.line_health || {};
  const [selected, setSelected] = useState({});
  const actions = useCardActions(ctx, invalidate, ui);

  const selectedIds = needs.filter((n) => selected[`${n.board}:${n.task_id}`]).map((n) => n.task_id);
  const selectedBoard = (needs.find((n) => selected[`${n.board}:${n.task_id}`]) || {}).board || data.board || null;

  function runRecommended(n) {
    const rec = n.recommendation || {};
    const board = n.board || data.board || null;
    if (n.factory_defect && rec.action === "approve_gate") {
      return actions.concludeDefect(n.task_id, n.cause);
    }
    if (n.decision_kind === "instruction_write_approval" && Array.isArray(n.requested_instruction_targets) && n.requested_instruction_targets.length > 0) {
      return actions.authorizeInstructionWrite(n.task_id, board, n.requested_instruction_targets, n.title);
    }
    if (rec.action === "request_changes") return actions.requestChanges(n.task_id, board);
    if (rec.action === "unblock") return actions.unblockWithNote(n.task_id, board, n.title);
    return actions.act(n.task_id, rec.action, board);
  }

  return jsxs("div", {
    style: S.stack,
    children: [
      jsx(CardBox, {
        title: `Decisões pendentes (${needs.length})`,
        subtitle: `Somente decisões humanas reais: spec/plano, merge, produção, loops no limite e defeitos da factory · board: ${data.board || "—"}`,
        right: jsxs("div", {
          style: S.row,
          children: [
            jsx(Button, {
              size: "sm",
              variant: "outline",
              disabled: actions.busy || selectedIds.length === 0,
              onClick: () => actions.batch(selectedIds, "approve_gate", selectedBoard, "Aprovado em lote via Torre de Controle"),
              children: `Aprovar selecionados (${selectedIds.length})`,
            }),
            jsx(Button, {
              size: "sm",
              variant: "outline",
              disabled: actions.busy,
              onClick: () => actions.call("/workflows/recover", { board: data.board || null, dry_run: false }, "Recuperação determinística executada."),
              children: "Recuperar bloqueios",
            }),
          ],
        }),
        children: jsxs(Fragment, {
          children: [
            data.kanban_unavailable ? jsx("div", { style: S.bannerWarn, children: "Kanban indisponível: dados incompletos." }) : null,
            needs.length === 0
              ? jsx("div", { style: S.muted, children: "Nada precisa de você agora. A linha segue em Zero-Touch." })
              : jsx("div", {
                  style: S.stack,
                  children: needs.map((n) => {
                    const key = `${n.board}:${n.task_id}`;
                    const kind = DECISION_KINDS[n.decision_kind] || { label: n.category || "decisão", variant: "outline" };
                    const rec = n.recommendation || {};
                    const loop = n.devsecops || null;
                    const cached = cardBadgeCache.get(String(n.task_id)) || {};
                    const prUrl = n.pr_url || (n.evidence && n.evidence.pr_url) || cached.pr_url || null;
                    return jsxs(
                      "div",
                      {
                        style: S.subbox,
                        children: [
                          jsxs("div", {
                            style: S.between,
                            children: [
                              jsxs("div", {
                                style: S.row,
                                children: [
                                  jsx(Checkbox, {
                                    checked: Boolean(selected[key]),
                                    onCheckedChange: (v) => setSelected({ ...selected, [key]: Boolean(v) }),
                                  }),
                                  ui && ui.openCard
                                    ? jsx("button", {
                                        type: "button",
                                        style: S.linkBtn,
                                        onClick: () => ui.openCard(n.task_id, n.board || data.board),
                                        children: n.title || n.task_id,
                                      })
                                    : jsx("span", { style: { fontSize: "13px", fontWeight: 600 }, children: n.title || n.task_id }),
                                ],
                              }),
                              jsxs("div", {
                                style: S.row,
                                children: [
                                  jsx(Badge, { variant: kind.variant, children: kind.label }),
                                  loop && loop.track ? jsx(Badge, { variant: "outline", children: loop.track }) : null,
                                  jsx("span", { style: { ...S.muted, ...S.mono }, children: `${n.board || "—"} · ${n.task_id} · ${fmtAge(n.age_hours)}` }),
                                ],
                              }),
                            ],
                          }),
                          n.question ? jsx("div", { style: { fontSize: "12px", whiteSpace: "pre-wrap" }, children: n.question }) : null,
                          loop && (loop.ci_fix_attempts || loop.review_rounds || loop.escalated)
                            ? jsxs("div", {
                                style: S.row,
                                children: [
                                  jsx(LoopMeter, { label: "CI-fix", value: loop.ci_fix_attempts, max: loop.ci_fix_max }),
                                  jsx(LoopMeter, { label: "review", value: loop.review_rounds, max: loop.review_rounds_max }),
                                  loop.head_sha ? jsx("span", { style: { ...S.muted, ...S.mono }, children: `head ${shortSha(loop.head_sha)}` }) : null,
                                ],
                              })
                            : null,
                          jsxs("div", {
                            style: S.row,
                            children: [
                              rec.action
                                ? jsx(Button, { size: "sm", disabled: actions.busy, onClick: () => runRecommended(n), children: rec.label || rec.action })
                                : null,
                              n.followup_objective
                                ? jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => actions.launchFollowup(n.task_id, n.board || data.board, n.followup_objective), children: "Iniciar próximo card" })
                                : null,
                              n.can_request_review || (n.commands && n.commands.request_review)
                                ? jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => actions.act(n.task_id, "request_review", n.board || data.board, null, { auto_dispatch: true }), children: "Enviar p/ Review" })
                                : null,
                              n.decision_kind === "instruction_write_approval"
                                ? jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => actions.unblockWithNote(n.task_id, n.board || data.board, n.title), children: "Destravar sem autorizar" })
                                : null,
                              n.decision_kind === "loop_escalation"
                                ? jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => actions.unblockWithNote(n.task_id, n.board || data.board, n.title), children: "Decidir & retomar" })
                                : null,
                              !n.factory_defect && n.status === "triage"
                                ? jsxs(Fragment, {
                                    children: [
                                      jsx(Button, {
                                        size: "sm",
                                        variant: "outline",
                                        disabled: actions.busy,
                                        onClick: () => actions.act(n.task_id, "promote", n.board, null, { assignee: "engineer", auto_dispatch: true }),
                                        children: "Promover → engineer",
                                      }),
                                      jsx(Button, {
                                        size: "sm",
                                        variant: "outline",
                                        disabled: actions.busy,
                                        onClick: () => actions.archive(n.task_id, n.title, n.board),
                                        children: "Arquivar",
                                      }),
                                    ],
                                  })
                                : null,
                              !n.factory_defect && n.status !== "review" && n.status !== "triage" && rec.action !== "unblock"
                                ? jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => actions.unblockWithNote(n.task_id, n.board, n.title), children: "Destravar" })
                                : null,
                              n.status === "review"
                                ? jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => actions.requestChanges(n.task_id, n.board || data.board), children: "Solicitar ajustes" })
                                : null,
                              isSafeHttpUrl(prUrl)
                                ? jsx(Button, { size: "sm", variant: "outline", onClick: () => openSafeExternal(ctx, prUrl), children: "Abrir PR" })
                                : null,
                              ui && ui.openCard
                                ? jsx(Button, { size: "sm", variant: "ghost", onClick: () => ui.openCard(n.task_id, n.board || data.board), children: "Detalhes" })
                                : null,
                            ],
                          }),
                        ],
                      },
                      key,
                    );
                  }),
                }),
          ],
        }),
      }),

      jsx(CardBox, {
        title: `Fila estacionada · TRIAGE & TODO (${parked.length})`,
        subtitle: `Cartões parados aguardando triagem, dependência de pai ou responsável executável · board: ${data.board || "—"}`,
        children:
          parked.length === 0
            ? jsx("div", { style: S.muted, children: "Nenhum cartão estacionado em TRIAGE ou TODO." })
            : jsx("div", {
                style: S.stack,
                children: parked.map((item) => {
                  const bp = Array.isArray(item.blocking_parents) ? item.blocking_parents : [];
                  const board = item.board || data.board || null;
                  const workerTarget = item.assignee === "engineer" || item.assignee === "reviewer" ? item.assignee : "engineer";
                  return jsxs(
                    "div",
                    {
                      style: S.subbox,
                      children: [
                        jsxs("div", {
                          style: S.between,
                          children: [
                            ui && ui.openCard
                              ? jsx("button", { type: "button", style: S.linkBtn, onClick: () => ui.openCard(item.task_id, board), children: item.title || item.task_id })
                              : jsx("span", { style: { fontSize: "13px", fontWeight: 600 }, children: item.title || item.task_id }),
                            jsxs("div", {
                              style: S.row,
                              children: [
                                jsx(Badge, { variant: "outline", children: String(item.status || "").toUpperCase() }),
                                jsx(Badge, { variant: "outline", children: item.assignee || "sem dono" }),
                                jsx("span", { style: { ...S.muted, ...S.mono }, children: `${board || "—"} · ${item.task_id} · ${fmtAge(item.age_hours)}` }),
                              ],
                            }),
                          ],
                        }),
                        item.parked_reason ? jsx("div", { style: S.muted, children: item.parked_reason }) : null,
                        jsxs("div", {
                          style: S.row,
                          children: [
                            item.status === "triage"
                              ? jsxs(Fragment, {
                                  children: [
                                    jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => actions.specify(item.task_id, board, item.assignee), children: "Especificar (IA)" }),
                                    jsx(Button, { size: "sm", disabled: actions.busy, onClick: () => actions.act(item.task_id, "promote", board, null, { assignee: workerTarget, auto_dispatch: true }), children: `Promover → ${workerTarget}` }),
                                  ],
                                })
                              : bp.length > 0
                                ? jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => actions.promoteUnlink(item.task_id, bp, board, item.assignee), children: "Desvincular pai & Promover" })
                                : jsx(Button, { size: "sm", disabled: actions.busy, onClick: () => actions.act(item.task_id, "promote", board, null, { assignee: workerTarget, auto_dispatch: true }), children: `Promover → ${workerTarget}` }),
                            jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => actions.reassign(item.task_id, item.assignee, board), children: "Reatribuir" }),
                            jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => actions.archive(item.task_id, item.title, board), children: "Arquivar" }),
                            ui && ui.openCard ? jsx(Button, { size: "sm", variant: "ghost", onClick: () => ui.openCard(item.task_id, board), children: "Detalhes" }) : null,
                          ],
                        }),
                      ],
                    },
                    `${board}:${item.task_id}`,
                  );
                }),
              }),
      }),

      jsx(CardBox, {
        title: `Defeitos da factory (${defects.length})`,
        subtitle: "Board factory · defeitos atribuídos ao operador aparecem primeiro (credenciais/permissões), seguidos dos afetados",
        children:
          defects.length === 0
            ? jsx("div", { style: S.muted, children: "Nenhum defeito aberto na factory." })
            : jsx("div", {
                style: S.tableWrap,
                children: jsxs("table", {
                  style: S.table,
                  children: [
                    jsx("thead", {
                      children: jsx("tr", {
                        children: ["Defeito", "Causa", "Dono", "Afetados", "Idade", ""].map((c) => jsx("th", { style: S.th, children: c }, c)),
                      }),
                    }),
                    jsx("tbody", {
                      children: defects.map((d) =>
                        jsxs(
                          "tr",
                          {
                            style: d.needs_operator ? { background: tint("var(--ui-yellow)", 14) } : null,
                            children: [
                              jsx("td", {
                                style: S.td,
                                children: ui && ui.openCard
                                  ? jsx("button", { type: "button", style: S.linkBtn, onClick: () => ui.openCard(d.task_id, "factory"), children: d.title || d.task_id })
                                  : jsx("div", { style: { fontWeight: 600 }, children: d.title || d.task_id }),
                              }),
                              jsx("td", { style: S.td, children: d.cause || d.category || "—" }),
                              jsx("td", { style: { ...S.td, ...S.mono }, children: d.owner || "—" }),
                              jsx("td", { style: { ...S.td, ...S.mono }, children: String((d.affected_cards || []).length) }),
                              jsx("td", { style: S.td, children: fmtAge(d.age_hours) }),
                              jsx("td", {
                                style: S.td,
                                children: jsx(Button, {
                                  size: "xs",
                                  variant: "outline",
                                  disabled: actions.busy,
                                  onClick: () => actions.concludeDefect(d.task_id, d.cause),
                                  children: "Concluir",
                                }),
                              }),
                            ],
                          },
                          d.task_id,
                        ),
                      ),
                    }),
                  ],
                }),
              }),
      }),

      jsx(CardBox, {
        title: "Saúde da linha",
        subtitle: `Últimos ${lh.window_days || 30} dias · intervenções humanas devem tender a zero`,
        children: jsx("div", {
          style: S.kpiGrid,
          children: [
            jsx(Kpi, { title: "Entregues", value: fmtNum(lh.delivered_cards), sub: `${fmtNum(lh.runs_per_delivered_card)} runs/cartão` }, "d"),
            jsx(Kpi, { title: "Intervenções humanas", value: fmtNum(lh.human_interventions), sub: `${fmtNum(lh.human_interventions_per_delivered_card)} por cartão`, tone: Number(lh.human_interventions || 0) > 0 ? "warn" : "good" }, "h"),
            jsx(Kpi, { title: "Decisões de gate", value: fmtNum(lh.gate_decisions), sub: "spec/merge/produção" }, "g"),
            jsx(Kpi, { title: "Paradas factory × produto", value: `${lh.factory_stops || 0} × ${lh.product_stops || 0}`, sub: `${fmtNum(lh.factory_stop_share_pct, "%")} factory` }, "s"),
          ],
        }),
      }),
    ],
  });
}

// ---------------------------------------------------------------------------
// View 2: Fluxo & Sandboxes
// ---------------------------------------------------------------------------

function SandboxesCard({ ctx, ui, invalidate }) {
  const sbxQ = useQuery({
    queryKey: [ctx.source, "sandboxes"],
    queryFn: () => ctx.rest("/sandboxes"),
    refetchInterval: 10000,
  });

  const termMut = useMutation({
    mutationFn: ({ id }) => ctx.rest(`/sandboxes/${encodeURIComponent(id)}?note=Terminated%20via%20Control%20Panel`, { method: "DELETE" }),
    onSuccess: (res) => {
      host.notify({ kind: "success", message: `Sandbox ${(res && res.id) || ""} encerrada e removida.` });
      invalidate();
    },
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  const sbx = sbxQ.data || {};
  const list = Array.isArray(sbx.sandboxes) ? sbx.sandboxes : [];
  const orphans = list.filter((s) => s.orphan);

  function requestTerminate(s) {
    const label = s.name || s.id;
    const doTerm = () => termMut.mutateAsync({ id: s.id });
    if (!ui || !ui.askConfirm) return doTerm();
    ui.askConfirm({
      title: `Encerrar sandbox ${label}?`,
      description: `${s.orphan ? "Este container está marcado como ÓRFÃO (cartão não está em running). " : "ATENÇÃO: este container pode estar em execução ativa. "}Encerrar envia DELETE ao sandbox-broker e interrompe processos dentro do gVisor.`,
      confirmLabel: "Encerrar sandbox",
      destructive: true,
      onConfirm: doTerm,
    });
  }

  return jsx(CardBox, {
    title: `Sandboxes gVisor ao vivo (${sbx.active_count || 0}/${sbx.max_concurrent != null ? sbx.max_concurrent : 3})`,
    subtitle: sbxQ.isLoading
      ? "Consultando sandbox-broker via AF_UNIX..."
      : sbx.available
        ? `Runtime: ${sbx.runtime || "runsc"} · checado em ${fmtTimestamp(sbx.checked_at)}`
        : `Broker indisponível: ${sbx.error || "sem conexão"}`,
    right: jsxs("div", {
      style: S.row,
      children: [
        jsx(StatusPill, {
          ok: Boolean(sbx.available) && orphans.length === 0,
          warn: Boolean(sbx.available) && orphans.length > 0,
          text: !sbx.available ? "Broker offline" : orphans.length > 0 ? `${orphans.length} órfã(s)` : `${list.length} container(s)`,
        }),
        jsx(Button, {
          size: "xs",
          variant: "outline",
          disabled: sbxQ.isFetching,
          onClick: () => sbxQ.refetch && sbxQ.refetch(),
          children: "Atualizar",
        }),
      ],
    }),
    children: jsxs(Fragment, {
      children: [
        orphans.length > 0
          ? jsx("div", {
              style: S.bannerWarn,
              children: `${orphans.length} sandbox(es) órfã(s) detectada(s) sem cartão 'running' correspondente. Você pode encerrá-las manualmente abaixo.`,
            })
          : null,
        list.length === 0
          ? jsx("div", { style: S.muted, children: sbx.available ? "Nenhuma sandbox gVisor em execução no momento." : "Broker de sandboxes inacessível." })
          : jsx("div", {
              style: S.tableWrap,
              children: jsxs("table", {
                style: S.table,
                children: [
                  jsx("thead", {
                    children: jsx("tr", {
                      children: ["Container", "Cartão Kanban", "Imagem / Runtime", "Estado", ""].map((h) => jsx("th", { style: S.th, children: h }, h)),
                    }),
                  }),
                  jsx("tbody", {
                    children: list.map((s) =>
                      jsxs(
                        "tr",
                        {
                          style: s.orphan ? { background: tint("var(--ui-yellow)", 12) } : null,
                          children: [
                            jsxs("td", {
                              style: S.td,
                              children: [
                                jsx("div", { style: { ...S.mono, fontWeight: 600 }, children: s.name || s.id }),
                                jsx("div", { style: { ...S.muted, ...S.mono }, children: `id: ${s.id}` }),
                              ],
                            }),
                            jsxs("td", {
                              style: S.td,
                              children: [
                                s.card_title && ui && ui.openCard && s.task_id
                                  ? jsx("button", {
                                      type: "button",
                                      style: S.linkBtn,
                                      onClick: () => ui.openCard(s.task_id, s.board || null),
                                      children: s.card_title,
                                    })
                                  : jsx("div", { style: { fontWeight: 600 }, children: s.card_title || s.task_id || "—" }),
                                jsxs("div", {
                                  style: { ...S.muted, ...S.mono },
                                  children: `${s.task_id || "—"}${s.card_status ? ` · ${s.card_status}` : ""}${s.assignee ? ` · ${s.assignee}` : ""}`,
                                }),
                              ],
                            }),
                            jsxs("td", {
                              style: S.td,
                              children: [
                                jsx("div", { style: S.mono, children: s.image || "—" }),
                                jsx("div", { style: S.muted, children: `runtime: ${s.runtime || "runsc"}` }),
                              ],
                            }),
                            jsx("td", {
                              style: S.td,
                              children: jsxs("div", {
                                style: S.row,
                                children: [
                                  jsx(Badge, { variant: s.active ? "success" : "outline", children: s.state || "unknown" }),
                                  s.orphan ? jsx(Badge, { variant: "warn", children: "órfão" }) : null,
                                  s.is_lead_scratch ? jsx(Badge, { variant: "outline", children: "lead scratch" }) : null,
                                ],
                              }),
                            }),
                            jsx("td", {
                              style: S.td,
                              children: jsx(Button, {
                                size: "xs",
                                variant: s.orphan ? "destructiveOutline" : "outline",
                                disabled: termMut.isPending,
                                onClick: () => requestTerminate(s),
                                children: "Encerrar",
                              }),
                            }),
                          ],
                        },
                        s.id,
                      ),
                    ),
                  }),
                ],
              }),
            }),
      ],
    }),
  });
}

// ---------------------------------------------------------------------------
// GitHub App integration: read-only catalog of the repositories the installed App
// may read. Credentials live in the operator-side credential gateway (ADR-0010);
// this UI never receives, asks for, or displays a key or token.
// ---------------------------------------------------------------------------

const GITHUB_SETUP_COMMAND = "aitown configure integrations github";
// Fixed fallback: the only outbound GitHub destination that is not derived from backend data.
const GITHUB_INSTALLATIONS_URL = "https://github.com/settings/installations";
const GITHUB_STALE_AFTER_MS = 15 * 60 * 1000;
const GITHUB_ROW_LIMIT = 50;

const GITHUB_STATUS_META = {
  connected: { label: "Conectado", variant: "success", hint: "" },
  not_configured: {
    label: "Não configurado",
    variant: "outline",
    hint: "O GitHub App ainda não foi configurado pelo operador.",
  },
  unavailable: {
    label: "Indisponível",
    variant: "destructive",
    hint: "Não foi possível consultar o GitHub agora. Tente Atualizar em instantes.",
  },
  suspended: {
    label: "Instalação suspensa",
    variant: "warn",
    hint: "A instalação do GitHub App está suspensa. Reative-a no GitHub e use Atualizar.",
  },
  permissions_missing: {
    label: "Permissões insuficientes",
    variant: "warn",
    hint: "O GitHub App não tem todas as permissões necessárias. Ajuste-as no GitHub e use Atualizar.",
  },
};

const GITHUB_SELECTION_LABELS = {
  all: "Todos os repositórios",
  selected: "Repositórios selecionados",
};

function githubQueryKey(ctx) {
  return [ctx.source, "integrations", "github"];
}

function cleanText(value, max = 240) {
  if (typeof value !== "string") return "";
  return value.replace(/[\u0000-\u001f\u007f]+/g, " ").trim().slice(0, max);
}

function githubStatusOf(data) {
  return data && Object.prototype.hasOwnProperty.call(GITHUB_STATUS_META, data.status) ? data.status : "unavailable";
}

function githubCheckedAtMs(ts) {
  if (ts == null || ts === "") return null;
  const n = Number(ts);
  const ms = Number.isFinite(n) ? (n > 1e12 ? n : n * 1000) : Date.parse(String(ts));
  return Number.isFinite(ms) ? ms : null;
}

function githubIsStale(ts) {
  const ms = githubCheckedAtMs(ts);
  return ms == null || Date.now() - ms > GITHUB_STALE_AFTER_MS;
}

// The settings link comes from the backend, so it is only honoured when it is exactly a
// GitHub installation settings page; anything else falls back to the fixed github.com URL.
function safeGithubManageUrl(candidate) {
  if (typeof candidate === "string") {
    try {
      const u = new URL(candidate.trim());
      if (
        u.protocol === "https:" &&
        u.hostname === "github.com" &&
        !u.port &&
        !u.username &&
        !u.password &&
        !u.search &&
        !u.hash &&
        /^\/(?:settings|organizations\/[A-Za-z0-9-]+\/settings)\/installations\/\d+\/?$/.test(u.pathname)
      ) {
        return u.href;
      }
    } catch { /* fall through to the fixed URL */ }
  }
  return GITHUB_INSTALLATIONS_URL;
}

function githubCatalog(data) {
  const raw = data && Array.isArray(data.repositories) ? data.repositories : [];
  return raw.filter((r) => r && typeof r === "object" && typeof r.full_name === "string" && r.full_name);
}

// Returns why a catalog repository cannot be migrated, or "" when it can.
function repoSelectionProblem(repo) {
  if (repo.archived) return "Repositório arquivado.";
  if (repo.blocked) return cleanText(repo.block_reason) || "Bloqueado pelo operador.";
  if (typeof repo.clone_url !== "string" || !repo.clone_url || migrateSourceProblem(repo.clone_url, "github")) {
    return "URL de clone indisponível.";
  }
  return "";
}

function filterRepos(repos, search) {
  const q = search.trim().toLowerCase();
  return q ? repos.filter((r) => r.full_name.toLowerCase().includes(q)) : repos;
}

function useGithubCatalogQuery(ctx, enabled) {
  return useQuery({
    queryKey: githubQueryKey(ctx),
    queryFn: () => ctx.rest("/integrations/github"),
    enabled,
  });
}

// POST /integrations/github/refresh carries no auth fields; it answers with the fresh object.
function useGithubRefresh(ctx) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: () => ctx.rest("/integrations/github/refresh", { method: "POST", body: {} }),
    onSuccess: (res) => {
      if (res && typeof res === "object" && typeof res.status === "string") {
        qc.setQueryData(githubQueryKey(ctx), res);
        if (res.status === "connected") {
          host.notify({ kind: "success", message: `GitHub App atualizado: ${githubCatalog(res).length} repositório(s) acessível(is).` });
        }
      }
      qc.invalidateQueries({ queryKey: [ctx.source, "integrations"] });
    },
    onError: (err) => host.notifyError(err, cleanText(parseError(err), 200)),
  });
}

function GithubSetupGuide() {
  return jsxs("div", {
    style: S.subbox,
    children: [
      jsx("div", { style: { fontSize: "12px", fontWeight: 600 }, children: "Configuração inicial" }),
      jsx("div", { style: S.muted, children: "A configuração é feita pelo operador na estação de trabalho. Execute:" }),
      jsx("div", { style: S.mono, children: GITHUB_SETUP_COMMAND }),
      jsx("div", { style: S.muted, children: "Após aplicar a conexão no Hub conforme indicado pelo assistente, use Atualizar. Nenhuma chave ou token é digitado ou exibido aqui." }),
    ],
  });
}

function GithubField({ label, value, sub }) {
  return jsxs("div", {
    style: S.subbox,
    children: [
      jsx("div", { style: S.label, children: label }),
      jsx("div", { style: { fontSize: "13px", fontWeight: 600, wordBreak: "break-word" }, children: value == null || value === "" ? "—" : String(value) }),
      sub ? jsx("div", { style: S.muted, children: sub }) : null,
    ],
  });
}

function GithubRepoBadges({ repo }) {
  return jsxs(Fragment, {
    children: [
      jsx(Badge, { variant: "outline", children: repo.private ? "Privado" : "Público" }),
      repo.archived ? jsx(Badge, { variant: "warn", children: "Arquivado" }) : null,
      repo.blocked ? jsx(Badge, { variant: "destructive", children: "Bloqueado" }) : null,
    ],
  });
}

function GithubIntegrationCard({ ctx, query, onUseRepo }) {
  const refresh = useGithubRefresh(ctx);
  const [search, setSearch] = useState("");
  const data = query.data && typeof query.data === "object" ? query.data : null;
  const status = githubStatusOf(data);
  const meta = GITHUB_STATUS_META[status];
  const repos = githubCatalog(data);
  const visible = filterRepos(repos, search);
  const total = data && Number.isFinite(Number(data.repository_count)) ? Number(data.repository_count) : repos.length;
  const app = (data && data.app) || {};
  const inst = (data && data.installation) || {};
  const stale = data ? githubIsStale(data.last_checked_at) : false;
  const errorText = data ? cleanText(data.error) : "";
  const manageDisabled = !data || status === "not_configured";
  const selectionLabel = GITHUB_SELECTION_LABELS[inst.repository_selection] || cleanText(inst.repository_selection, 40);

  const header = jsxs("div", {
    style: S.row,
    children: [
      data ? jsx(Badge, { variant: meta.variant, children: meta.label }) : null,
      jsx(Button, {
        size: "sm",
        variant: "outline",
        disabled: refresh.isPending,
        onClick: () => refresh.mutate(),
        children: refresh.isPending ? "Atualizando..." : "Atualizar",
      }),
      jsx(Button, {
        size: "sm",
        variant: "outline",
        disabled: manageDisabled,
        onClick: () => openSafeExternal(ctx, safeGithubManageUrl(inst.settings_url)),
        children: "Gerenciar acesso no GitHub",
      }),
    ],
  });

  let body;
  if (query.isLoading && !data) {
    body = jsx("div", { style: S.muted, children: "Consultando o GitHub App..." });
  } else if (!data) {
    body = jsxs("div", {
      style: S.stack,
      children: [
        query.isError
          ? jsx("div", { style: S.bannerErr, children: `Não foi possível consultar a integração com o GitHub: ${cleanText(parseError(query.error), 200)}` })
          : jsx("div", { style: S.muted, children: "Sem dados da integração. Use Atualizar para consultar o GitHub." }),
      ],
    });
  } else {
    body = jsxs("div", {
      style: S.stack,
      children: [
        query.isError
          ? jsx("div", { style: S.bannerWarn, children: "Falha ao atualizar a consulta; exibindo o último estado conhecido." })
          : null,
        meta.hint ? jsx("div", { style: status === "unavailable" ? S.bannerErr : S.bannerWarn, children: meta.hint }) : null,
        errorText ? jsx("div", { style: S.bannerErr, children: `Erro: ${errorText}` }) : null,
        status === "not_configured" ? jsx(GithubSetupGuide, {}) : null,
        status !== "not_configured"
          ? jsxs("div", {
              style: S.grid3,
              children: [
                jsx(GithubField, { label: "GitHub App", value: cleanText(app.name, 80), sub: cleanText(app.slug, 80) }),
                jsx(GithubField, { label: "Conta", value: cleanText(inst.account, 80) }),
                jsx(GithubField, {
                  label: "Instalação selecionada",
                  value: inst.id != null && inst.id !== "" ? `#${cleanText(String(inst.id), 20)}` : "",
                  sub: selectionLabel,
                }),
                jsx(GithubField, { label: "Repositórios permitidos", value: total }),
                jsx(GithubField, {
                  label: "Última verificação",
                  value: fmtTimestamp(data.last_checked_at),
                  sub: stale ? "Desatualizado: use Atualizar." : "",
                }),
              ],
            })
          : null,
        stale && status !== "not_configured" ? jsx(Badge, { variant: "warn", children: "Verificação desatualizada" }) : null,
        status === "unavailable" ? jsx("div", { style: S.muted, children: `Se o problema persistir, revise a configuração com: ${GITHUB_SETUP_COMMAND}` }) : null,
        refresh.isError ? jsx("div", { style: S.bannerErr, children: cleanText(parseError(refresh.error), 200) }) : null,
      ],
    });
  }

  const showCatalog = data && (repos.length > 0 || status === "connected");
  return jsxs(Fragment, {
    children: [
      jsx(CardBox, {
        title: "GitHub App",
        subtitle: "Acesso somente leitura a repositórios privados, usado pela migração. Credenciais ficam com o operador.",
        right: header,
        children: body,
      }),
      showCatalog
        ? jsx(CardBox, {
            title: `Repositórios acessíveis (${total})`,
            subtitle: "Catálogo do GitHub App instalado. Inspecionar não migra nada; “Usar” apenas preenche a seleção da migração.",
            children: jsxs("div", {
              style: S.stack,
              children: [
                repos.length === 0
                  ? jsx("div", {
                      style: S.muted,
                      children: "O GitHub App não tem acesso a nenhum repositório. Use Gerenciar acesso no GitHub para conceder acesso e depois Atualizar.",
                    })
                  : jsxs(Fragment, {
                      children: [
                        jsx(Input, { value: search, placeholder: "Buscar repositório do GitHub App", onChange: (e) => setSearch(e.target.value), style: { maxWidth: "360px" } }),
                        visible.length === 0
                          ? jsx("div", { style: S.muted, children: "Nenhum repositório corresponde à busca." })
                          : jsx("div", {
                              style: S.stack,
                              children: visible.slice(0, GITHUB_ROW_LIMIT).map((repo) => {
                                const problem = repoSelectionProblem(repo);
                                return jsxs(
                                  "div",
                                  {
                                    style: { ...S.between, ...S.subbox, flexDirection: "row" },
                                    children: [
                                      jsxs("div", {
                                        style: S.stack,
                                        children: [
                                          jsxs("div", {
                                            style: S.row,
                                            children: [
                                              jsx("span", { style: { ...S.mono, fontWeight: 600 }, children: repo.full_name }),
                                              jsx(GithubRepoBadges, { repo }),
                                              repo.default_branch ? jsx("span", { style: S.muted, children: `branch ${cleanText(repo.default_branch, 80)}` }) : null,
                                            ],
                                          }),
                                          problem ? jsx("div", { style: S.muted, children: problem }) : null,
                                        ],
                                      }),
                                      jsx(Button, {
                                        size: "xs",
                                        variant: "outline",
                                        disabled: Boolean(problem),
                                        onClick: () => onUseRepo(repo),
                                        children: `Usar ${repo.full_name} na migração`,
                                      }),
                                    ],
                                  },
                                  repo.full_name,
                                );
                              }),
                            }),
                        visible.length > GITHUB_ROW_LIMIT
                          ? jsx("div", { style: S.muted, children: `Mostrando ${GITHUB_ROW_LIMIT} de ${visible.length}. Refine a busca.` })
                          : null,
                        total > repos.length ? jsx("div", { style: S.muted, children: `O catálogo lista ${repos.length} de ${total} repositório(s) permitidos.` }) : null,
                      ],
                    }),
              ],
            }),
          })
        : null,
    ],
  });
}

function IntegrationsView({ ctx, query, onUseRepo }) {
  return jsx("div", { style: S.stack, children: jsx(GithubIntegrationCard, { ctx, query, onUseRepo }) });
}

// ---------------------------------------------------------------------------
// External repository migration
// ---------------------------------------------------------------------------

// Migration source auth is only a mode choice; the token lives in the operator-side
// credential gateway profile and never passes through this UI (ADR-0010). Private GitHub
// repositories are picked from the GitHub App catalog, never typed or allow-listed here.
const MIGRATE_AUTH_MODES = [
  { id: "none", label: "Repositório público" },
  { id: "github", label: "GitHub privado" },
];

function migrateSourceProblem(url, auth) {
  if (!url) return "";
  let parsed;
  try {
    parsed = new URL(url);
  } catch {
    return "URL inválida. Use https://host/owner/repo.";
  }
  if (parsed.protocol !== "https:") return "Use uma URL HTTPS.";
  if (parsed.username || parsed.password) return "Não inclua credenciais na URL.";
  if (auth === "github" && (parsed.hostname !== "github.com" || parsed.port)) {
    return "O modo GitHub privado aceita apenas URLs HTTPS de github.com.";
  }
  return "";
}

function GithubCatalogPicker({ ctx, gh, refresh, selectedName, onSelect }) {
  const [search, setSearch] = useState("");
  const data = gh.data && typeof gh.data === "object" ? gh.data : null;
  const status = githubStatusOf(data);
  const repos = githubCatalog(data);
  const visible = filterRepos(repos, search);
  const stale = data ? githubIsStale(data.last_checked_at) : false;
  const refreshButton = jsx(Button, {
    size: "sm",
    variant: "outline",
    disabled: refresh.isPending,
    onClick: () => refresh.mutate(),
    children: refresh.isPending ? "Atualizando..." : "Atualizar catálogo",
  });

  let body;
  if (gh.isLoading && !data) {
    body = jsx("div", { style: S.muted, children: "Carregando catálogo do GitHub App..." });
  } else if (!data) {
    body = jsxs(Fragment, {
      children: [
        gh.isError
          ? jsx("div", { style: S.bannerErr, children: `Não foi possível carregar o catálogo do GitHub App: ${cleanText(parseError(gh.error), 200)}` })
          : jsx("div", { style: S.muted, children: "Catálogo do GitHub App ainda não carregado." }),
      ],
    });
  } else if (status !== "connected") {
    body = jsxs(Fragment, {
      children: [
        jsx("div", { style: status === "unavailable" ? S.bannerErr : S.bannerWarn, children: GITHUB_STATUS_META[status].hint }),
        status === "not_configured" ? jsx(GithubSetupGuide, {}) : null,
        cleanText(data.error) ? jsx("div", { style: S.bannerErr, children: `Erro: ${cleanText(data.error)}` }) : null,
      ],
    });
  } else if (repos.length === 0) {
    body = jsx("div", {
      style: S.bannerWarn,
      children: "O GitHub App não tem acesso a nenhum repositório. Conceda acesso em Integrações → Gerenciar acesso no GitHub e atualize o catálogo.",
    });
  } else {
    body = jsxs(Fragment, {
      children: [
        stale
          ? jsx("div", { style: S.bannerWarn, children: `Catálogo desatualizado (última verificação: ${fmtTimestamp(data.last_checked_at)}). Use Atualizar catálogo antes de migrar.` })
          : null,
        jsx(Input, { value: search, placeholder: "Buscar repositório do GitHub App", onChange: (e) => setSearch(e.target.value), style: { maxWidth: "360px" } }),
        visible.length === 0
          ? jsx("div", { style: S.muted, children: "Nenhum repositório corresponde à busca." })
          : jsx("div", {
              style: S.stack,
              children: visible.slice(0, GITHUB_ROW_LIMIT).map((repo) => {
                const problem = repoSelectionProblem(repo);
                return jsxs(
                  "div",
                  {
                    style: S.row,
                    children: [
                      jsx(Button, {
                        size: "sm",
                        variant: selectedName === repo.full_name ? "default" : "outline",
                        "aria-pressed": selectedName === repo.full_name,
                        disabled: Boolean(problem),
                        onClick: () => onSelect(repo.full_name),
                        children: repo.full_name,
                      }),
                      jsx(GithubRepoBadges, { repo }),
                      problem ? jsx("span", { style: S.muted, children: problem }) : null,
                    ],
                  },
                  repo.full_name,
                );
              }),
            }),
        visible.length > GITHUB_ROW_LIMIT ? jsx("div", { style: S.muted, children: `Mostrando ${GITHUB_ROW_LIMIT} de ${visible.length}. Refine a busca.` }) : null,
      ],
    });
  }

  return jsxs("div", {
    style: S.stack,
    children: [
      jsxs("div", {
        style: S.between,
        children: [jsx("label", { style: S.label, children: "Repositório do catálogo do GitHub App" }), refreshButton],
      }),
      body,
      refresh.isError ? jsx("div", { style: S.bannerErr, children: cleanText(parseError(refresh.error), 200) }) : null,
    ],
  });
}

function MigrateRepoCard({ ctx, invalidate, onPrepareOnboarding, selectionRequest, onSelectionApplied }) {
  const [sourceUrl, setSourceUrl] = useState("");
  const [sourceAuth, setSourceAuth] = useState("none");
  const [selectedName, setSelectedName] = useState("");
  const [clean, setClean] = useState(true);
  const [result, setResult] = useState(null);
  const url = sourceUrl.trim();
  const privateMode = sourceAuth === "github";
  const gh = useGithubCatalogQuery(ctx, privateMode);
  const refresh = useGithubRefresh(ctx);

  // "Usar na migração" in Integrações only pre-selects; the operator still starts the migration.
  useEffect(() => {
    if (selectionRequest && selectionRequest.fullName) {
      setSourceAuth("github");
      setSelectedName(selectionRequest.fullName);
      setResult(null);
      if (onSelectionApplied) onSelectionApplied();
    }
  }, [selectionRequest]);

  const data = gh.data && typeof gh.data === "object" ? gh.data : null;
  const catalogReady = Boolean(data) && githubStatusOf(data) === "connected";
  const selectedRepo = catalogReady ? githubCatalog(data).find((r) => r.full_name === selectedName) || null : null;
  const selectionProblem = selectedRepo ? repoSelectionProblem(selectedRepo) : "";
  const selectionMissing = Boolean(selectedName) && catalogReady && !selectedRepo;
  const urlProblem = privateMode ? "" : migrateSourceProblem(url, sourceAuth);
  const canMigrate = privateMode ? Boolean(selectedRepo) && !selectionProblem : Boolean(url) && !urlProblem;

  const migrate = useMutation({
    mutationFn: (body) => ctx.rest("/workflows/migrate", { method: "POST", body }),
    onSuccess: (res) => {
      setResult(res);
      setSourceUrl("");
      setSelectedName("");
      host.notify({ kind: "success", message: res?.imported ? `Repositório migrado: ${res.repo}.` : `${res?.repo} já estava no Forgejo.` });
      invalidate();
    },
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  function startMigration() {
    setResult(null);
    if (privateMode) {
      migrate.mutate({ source_url: selectedRepo.clone_url, source_auth: "github", clean });
    } else {
      migrate.mutate({ source_url: url, source_auth: sourceAuth, clean });
    }
  }

  return jsx(CardBox, {
    title: "Migrar repositório externo",
    subtitle: "Importa um repositório Git para o Forgejo. Não cria cartões nem inicia o onboarding.",
    children: jsxs("div", {
      style: S.stack,
      children: [
        jsxs("div", {
          children: [
            jsx("label", { style: S.label, children: "Autenticação da origem" }),
            jsx("div", {
              style: S.row,
              children: MIGRATE_AUTH_MODES.map((mode) =>
                jsx(
                  Button,
                  {
                    size: "sm",
                    variant: sourceAuth === mode.id ? "default" : "outline",
                    "aria-pressed": sourceAuth === mode.id,
                    disabled: migrate.isPending,
                    onClick: () => setSourceAuth(mode.id),
                    children: mode.label,
                  },
                  mode.id,
                ),
              ),
            }),
            privateMode
              ? jsx("div", {
                  style: S.muted,
                  children:
                    "O GitHub App deve estar instalado com acesso ao repositório e configurado pelo operador. Escolha abaixo um repositório do catálogo; a Factory obtém acesso temporário automaticamente. Nenhuma chave ou token é digitado ou exibido aqui.",
                })
              : null,
          ],
        }),
        privateMode
          ? jsxs(Fragment, {
              children: [
                jsx(GithubCatalogPicker, { ctx, gh, refresh, selectedName, onSelect: (name) => setSelectedName(name) }),
                selectedRepo && !selectionProblem
                  ? jsxs("div", {
                      style: S.subbox,
                      children: [
                        jsxs("div", {
                          style: S.row,
                          children: [
                            jsx(Badge, { variant: "success", children: "Selecionado" }),
                            jsx("span", { style: { ...S.mono, fontWeight: 600 }, children: selectedRepo.full_name }),
                            jsx(Button, { size: "xs", variant: "ghost", onClick: () => setSelectedName(""), children: "Limpar seleção" }),
                          ],
                        }),
                        jsx("div", { style: { ...S.muted, ...S.mono }, children: `origem: ${selectedRepo.clone_url}` }),
                      ],
                    })
                  : null,
                selectionMissing
                  ? jsx("div", {
                      style: S.bannerWarn,
                      children: `${selectedName} não está no catálogo atual do GitHub App. Atualize o catálogo ou escolha outro repositório.`,
                    })
                  : null,
                selectedRepo && selectionProblem ? jsx("div", { style: S.bannerWarn, children: `${selectedRepo.full_name}: ${selectionProblem}` }) : null,
              ],
            })
          : jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "URL HTTPS do repositório de origem" }),
                jsx(Input, { value: sourceUrl, placeholder: "https://github.com/owner/repo", onChange: (e) => setSourceUrl(e.target.value), style: { maxWidth: "420px" } }),
              ],
            }),
        jsx(CheckOption, {
          checked: clean,
          onToggle: setClean,
          label: "Recriar limpo no Forgejo se já existir (remove destino anterior antes de migrar)",
        }),
        jsx("div", {
          style: S.row,
          children: jsx(Button, {
            size: "sm",
            disabled: migrate.isPending || !canMigrate,
            onClick: startMigration,
            children: migrate.isPending ? "Migrando..." : "Migrar repositório",
          }),
        }),
        urlProblem ? jsx("div", { style: S.bannerErr, children: urlProblem }) : null,
        migrate.isError ? jsx("div", { style: S.bannerErr, children: parseError(migrate.error) }) : null,
        result
          ? jsxs("div", {
              style: { ...S.subbox, borderColor: "var(--ui-green)", background: tint("var(--ui-green)", 10) },
              children: [
                jsxs("div", {
                  style: S.row,
                  children: [
                    jsx(Badge, { variant: result.imported ? "success" : "outline", children: result.imported ? "Migrado agora" : "Já existia no Forgejo" }),
                    result.recreated ? jsx(Badge, { variant: "success", children: "Recriado limpo" }) : null,
                    jsx("span", { style: { ...S.mono, fontWeight: 600 }, children: result.repo }),
                  ],
                }),
                result.source ? jsx("div", { style: { ...S.muted, ...S.mono }, children: `origem: ${result.source}` }) : null,
                result.url ? jsx("div", { style: { ...S.muted, ...S.mono }, children: `destino: ${result.url}` }) : null,
                jsxs("div", {
                  style: S.row,
                  children: [
                    isSafeHttpUrl(result.url)
                      ? jsx(Button, { size: "sm", variant: "outline", onClick: () => openSafeExternal(ctx, result.url), children: "Abrir no Forgejo" })
                      : null,
                    result.repo ? jsx(Button, { size: "sm", onClick: () => onPrepareOnboarding(result.repo), children: "Preparar onboarding" }) : null,
                  ],
                }),
                jsx("div", { style: S.muted, children: "Nenhum cartão foi criado. O onboarding só começa quando você lançar a trilha." }),
              ],
            })
          : null,
      ],
    }),
  });
}

function LaunchTrack({ ctx, data, invalidate, draft }) {
  const templates = Array.isArray(data.templates) ? data.templates : [];
  const repos = Array.isArray(data.tracked_repos) ? data.tracked_repos : [];
  const discovered = Array.isArray(data.discovered_repos) ? data.discovered_repos : [];
  const available = TRACKS.filter((t) => templates.some((tpl) => tpl.id === t.id));
  const [track, setTrack] = useState("");
  const [repo, setRepo] = useState("");
  const [summary, setSummary] = useState("");
  const [desc, setDesc] = useState("");
  const [autoDispatch, setAutoDispatch] = useState(true);
  const chosen = track || (available[0] && available[0].id) || "";
  const tpl = templates.find((t) => t.id === chosen) || {};
  const repoInvalid = Boolean(repo.trim()) && !OWNER_REPO_RE.test(repo.trim());

  // A migration result only pre-fills the form; launching stays an explicit click.
  useEffect(() => {
    if (!draft) return;
    setTrack("repo-onboarding");
    setRepo(draft.repo);
    setSummary(`Onboarding de ${draft.repo}`);
    setDesc("");
  }, [draft]);

  const launch = useMutation({
    mutationFn: (body) => ctx.rest("/workflows/launch", { method: "POST", body }),
    onSuccess: (res) => {
      const cards = (res && res.cards) || [];
      host.notify({ kind: "success", message: `Trilha ${chosen} lançada: ${cards.map((c) => `${c.id} (${c.assignee})`).join(" → ")}` });
      setSummary("");
      setDesc("");
      invalidate();
    },
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  return jsx(CardBox, {
    title: "Lançar trilha DevSecOps",
    subtitle: "Plan → Code → Build → Test → Release → Deploy → Operate · o executor só recebe cartões estruturalmente válidos",
    right: jsxs("div", {
      style: S.row,
      children: [
        data.forge_provider ? jsx(Badge, { variant: "outline", children: `Forge: ${data.forge_provider}` }) : null,
        discovered.length > 0 ? jsx(Badge, { variant: "success", children: `${discovered.length} repo(s) descoberto(s)` }) : null,
      ],
    }),
    children: jsxs("div", {
      style: S.stack,
      children: [
        jsx("div", {
          style: S.row,
          children: (available.length ? available : TRACKS).map((t) =>
            jsx(
              Button,
              { size: "sm", variant: chosen === t.id ? "default" : "outline", onClick: () => setTrack(t.id), title: t.hint, children: t.label },
              t.id,
            ),
          ),
        }),
        jsx("div", {
          style: S.muted,
          children: `${(TRACKS.find((t) => t.id === chosen) || {}).hint || ""}${tpl.risk_class ? ` · risco: ${tpl.risk_class}` : ""}${tpl.goal_mode ? ` · goal_mode (${tpl.goal_max_turns || "—"} turnos)` : ""}`,
        }),
        draft && chosen === "repo-onboarding" && repo === draft.repo
          ? jsx("div", { style: S.bannerOk, children: `Formulário preenchido para ${draft.repo}. Revise e clique em “Lançar trilha” para iniciar o onboarding.` })
          : null,
        jsxs("div", {
          style: S.grid2,
          children: [
            jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "Repositório existente (owner/repo)" }),
                jsx(Input, { value: repo, placeholder: repos[0] || "owner/repo", onChange: (e) => setRepo(e.target.value), list: "riseon-tracked-repos" }),
                jsx("datalist", { id: "riseon-tracked-repos", children: repos.map((r) => jsx("option", { value: r }, r)) }),
              ],
            }),
            jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "Resumo" }),
                jsx(Input, { value: summary, placeholder: "Ex.: Expor /healthz", onChange: (e) => setSummary(e.target.value) }),
              ],
            }),
          ],
        }),
        repoInvalid
          ? jsx("div", {
              style: S.bannerWarn,
              children: data.forge_provider === "forgejo"
                ? "Use owner/repo. Para um repositório externo, migre-o primeiro em “Migrar repositório externo”."
                : "Use owner/repo de um repositório existente.",
            })
          : null,
        jsxs("div", {
          children: [
            jsx("label", { style: S.label, children: "Descrição (referencie `.spec/<id>.md` em feature/architecture)" }),
            jsx(Textarea, { rows: 3, value: desc, onChange: (e) => setDesc(e.target.value) }),
          ],
        }),
        jsxs("div", {
          style: S.between,
          children: [
            jsx(CheckOption, { checked: autoDispatch, onToggle: setAutoDispatch, label: "Disparar dispatcher após lançar" }),
            jsx(Button, {
              size: "sm",
              disabled: launch.isPending || !chosen || !summary.trim() || repoInvalid,
              onClick: () =>
                launch.mutate({
                  template_id: chosen,
                  summary: summary.trim(),
                  repo: repo.trim(),
                  description: desc.trim(),
                  board: data.selected_board || null,
                  auto_dispatch: autoDispatch,
                }),
              children: launch.isPending ? "Lançando..." : "Lançar trilha",
            }),
          ],
        }),
      ],
    }),
  });
}

function StagePipeline({ loops }) {
  const byStage = (loops && loops.by_stage) || {};
  return jsx("div", {
    style: { display: "grid", gridTemplateColumns: `repeat(${STAGES.length}, minmax(0, 1fr))`, gap: "6px" },
    children: STAGES.map((st) =>
      jsxs(
        "div",
        {
          style: { ...S.subbox, alignItems: "center", gap: "2px" },
          children: [
            jsx("div", { style: { ...S.muted, fontSize: "11px" }, children: st.label }),
            jsx("div", { style: { fontSize: "18px", fontWeight: 700 }, children: String(byStage[st.id] || 0) }),
          ],
        },
        st.id,
      ),
    ),
  });
}

function FlowView({ ctx, data, invalidate, ui, migrationSelection, onMigrationSelectionApplied }) {
  const disp = data.dispatcher || {};
  const loops = data.devsecops || {};
  const rawTasks = (Array.isArray(data.tasks) ? data.tasks : []).filter((t) => t.status !== "done" && t.status !== "archived");
  const workers = Array.isArray(data.active_workers) ? data.active_workers : [];
  const [restartRequired, setRestartRequired] = useState(false);
  const [searchText, setSearchText] = useState("");
  const [statusFilter, setStatusFilter] = useState("all");
  const [assigneeFilter, setAssigneeFilter] = useState("all");
  const [cardDlgOpen, setCardDlgOpen] = useState(false);
  const [onboardingDraft, setOnboardingDraft] = useState(null);
  const actions = useCardActions(ctx, invalidate, ui);
  const targetBoard = data.selected_board || data.current_board || null;

  const filteredTasks = useMemo(() => {
    const q = searchText.trim().toLowerCase();
    return rawTasks.filter((t) => {
      if (statusFilter !== "all" && String(t.status || "").toLowerCase() !== statusFilter) return false;
      if (assigneeFilter !== "all" && String(t.assignee || "") !== assigneeFilter) return false;
      if (!q) return true;
      const st = t.devsecops || {};
      const hay = `${t.id || ""} ${t.title || ""} ${t.assignee || ""} ${st.track || ""} ${t.parked_reason || ""}`.toLowerCase();
      return hay.includes(q);
    });
  }, [rawTasks, searchText, statusFilter, assigneeFilter]);

  const mut = useMutation({
    mutationFn: ({ path, method, body }) => ctx.rest(path, { method, body }),
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  function setPaused(paused) {
    mut.mutate(
      { path: "/workflows/dispatcher", method: "PUT", body: { dispatch_in_gateway: !paused } },
      {
        onSuccess: () => {
          setRestartRequired(true);
          host.notify({ kind: "success", message: `Dispatcher ${paused ? "pausado" : "retomado"} na configuração (aplicado ao reiniciar o gateway).` });
          invalidate();
        },
      },
    );
  }

  function nudge(dryRun) {
    mut.mutate(
      { path: "/workflows/dispatch", method: "POST", body: { board: data.selected_board || null, dry_run: dryRun } },
      {
        onSuccess: (res) => {
          const d = (res && res.dispatch) || {};
          const spawned = Array.isArray(d.spawned) ? d.spawned.length : Number(d.spawned || 0);
          host.notify({ kind: "success", message: `Dispatch ${dryRun ? "(dry-run) " : ""}executado: ${spawned} worker(s).` });
          invalidate();
        },
      },
    );
  }

  return jsxs("div", {
    style: S.stack,
    children: [
      jsx(CreateCardDialog, {
        open: cardDlgOpen,
        onClose: () => setCardDlgOpen(false),
        ctx,
        board: targetBoard,
        repos: data.tracked_repos,
        invalidate,
      }),

      jsx(CardBox, {
        title: "Dispatcher & boards",
        subtitle: `Perfis: ${(disp.dispatch_profiles || []).join(", ") || "—"} · workers ${workers.length}/${disp.max_in_progress || 3} · sandbox ${data.sandbox_mode || "—"}`,
        right: jsxs("div", {
          style: S.row,
          children: [
            jsx(Button, { size: "sm", variant: "outline", onClick: () => setCardDlgOpen(true), children: "+ Cartão" }),
            jsx(Button, { size: "sm", variant: "outline", onClick: () => host.navigate("/kanban"), children: "Kanban" }),
            jsx(StatusPill, { ok: Boolean(disp.dispatch_in_gateway), text: disp.dispatch_in_gateway ? "Dispatcher ATIVO" : "Dispatcher PAUSADO" }),
            jsx(Button, { size: "sm", variant: "outline", disabled: mut.isPending, onClick: () => setPaused(Boolean(disp.dispatch_in_gateway)), children: disp.dispatch_in_gateway ? "Pausar" : "Retomar" }),
            jsx(Button, { size: "sm", variant: "outline", disabled: mut.isPending, onClick: () => nudge(true), children: "Dry-run" }),
            jsx(Button, { size: "sm", disabled: mut.isPending, onClick: () => nudge(false), children: "Nudge dispatch" }),
          ],
        }),
        children: jsxs(Fragment, {
          children: [
            restartRequired ? jsx("div", { style: S.bannerWarn, children: "Configuração salva; reinicie o gateway com segurança para aplicá-la." }) : null,
            data.kanban_unavailable ? jsx("div", { style: S.bannerWarn, children: "Kanban indisponível neste host." }) : null,
            jsx(StagePipeline, { loops }),
            jsxs("div", {
              style: S.row,
              children: [
                jsx(Badge, { variant: "outline", children: `CI pendente (head SHA): ${loops.ci_pending || 0}` }),
                jsx(Badge, { variant: "outline", children: `CI-fix ativos: ${loops.ci_fix_cards || 0} (máx. ${loops.ci_fix_max || 3})` }),
                jsx(Badge, { variant: "outline", children: `Loops de review: ${loops.review_loop_cards || 0} (máx. ${loops.review_rounds_max || 3})` }),
                jsx(Badge, { variant: Number(loops.escalated || 0) > 0 ? "warn" : "outline", children: `Escalados: ${loops.escalated || 0}` }),
              ],
            }),
            jsx("div", { style: S.muted, children: "O quadro Kanban completo continua na visão nativa `/kanban` do Hermes (enriquecido com badges de governança e loop)." }),
          ],
        }),
      }),

      jsx(SandboxesCard, { ctx, ui, invalidate }),

      data.forge_provider === "forgejo"
        ? jsx(MigrateRepoCard, {
            ctx,
            invalidate,
            onPrepareOnboarding: (repo) => setOnboardingDraft({ repo }),
            selectionRequest: migrationSelection,
            onSelectionApplied: onMigrationSelectionApplied,
          })
        : null,

      jsx(LaunchTrack, { ctx, data, invalidate, draft: onboardingDraft }),

      jsx(CardBox, {
        title: `Cartões ativos (${filteredTasks.length}/${rawTasks.length})`,
        subtitle: "Estágio DevSecOps, goal_mode, Meso-Loop (CI-fix x/3, review y/3) e inspeção detalhada",
        right: jsxs("div", {
          style: S.row,
          children: [
            jsx("select", {
              style: S.select,
              value: statusFilter,
              onChange: (e) => setStatusFilter(e.target.value),
              children: [
                ["all", "Todos status"],
                ["triage", "TRIAGE"],
                ["todo", "TODO"],
                ["ready", "READY"],
                ["running", "RUNNING"],
                ["review", "REVIEW"],
                ["blocked", "BLOCKED"],
              ].map(([v, l]) => jsx("option", { value: v, children: l }, v)),
            }),
            jsx("select", {
              style: S.select,
              value: assigneeFilter,
              onChange: (e) => setAssigneeFilter(e.target.value),
              children: [
                ["all", "Todos perfis"],
                ["architect-lead", "architect-lead"],
                ["engineer", "engineer"],
                ["reviewer", "reviewer"],
              ].map(([v, l]) => jsx("option", { value: v, children: l }, v)),
            }),
          ],
        }),
        children: jsxs("div", {
          style: S.stack,
          children: [
            jsx(SearchField, {
              variant: "box",
              placeholder: "Filtrar cartões por título, id, trilha ou responsável...",
              value: searchText,
              onChange: setSearchText,
              escapeClears: true,
            }),
            filteredTasks.length === 0
              ? jsx("div", { style: S.muted, children: rawTasks.length === 0 ? "Nenhum cartão ativo neste board." : "Nenhum cartão corresponde aos filtros aplicados." })
              : jsx("div", {
                  style: S.tableWrap,
                  children: jsxs("table", {
                    style: S.table,
                    children: [
                      jsx("thead", {
                        children: jsx("tr", {
                          children: ["Cartão", "Trilha / passo", "Estágio", "Goal", "Meso-Loop", "Status", "Ações"].map((c) => jsx("th", { style: S.th, children: c }, c)),
                        }),
                      }),
                      jsx("tbody", {
                        children: filteredTasks.map((t) => {
                          const st = t.devsecops || {};
                          const bp = Array.isArray(t.blocking_parents) ? t.blocking_parents : [];
                          const workerTarget = t.assignee === "engineer" || t.assignee === "reviewer" ? t.assignee : "engineer";
                          return jsxs(
                            "tr",
                            {
                              children: [
                                jsxs("td", {
                                  style: S.td,
                                  children: [
                                    ui && ui.openCard
                                      ? jsx("button", { type: "button", style: S.linkBtn, onClick: () => ui.openCard(t.id, targetBoard), children: t.title || t.id })
                                      : jsx("div", { style: { fontWeight: 600 }, children: t.title || t.id }),
                                    jsx("div", { style: { ...S.muted, ...S.mono }, children: `${t.id} · ${t.assignee || "—"}` }),
                                    t.parked_reason ? jsx("div", { style: S.muted, children: t.parked_reason }) : null,
                                    bp.length > 0
                                      ? jsx("div", {
                                          style: S.row,
                                          children: bp.map((p) => jsx(Badge, { variant: "warn", children: `pai ${p.id} (${p.status})` }, p.id)),
                                        })
                                      : null,
                                  ],
                                }),
                                jsx("td", { style: { ...S.td, ...S.mono }, children: `${st.track || "—"}${st.step ? ` / ${st.step}` : ""}` }),
                                jsx("td", { style: S.td, children: jsx(Badge, { variant: "outline", children: st.stage || "—" }) }),
                                jsx("td", { style: { ...S.td, ...S.mono }, children: st.goal_mode ? `on · ${st.goal_max_turns || "—"} turnos` : "off" }),
                                jsx("td", {
                                  style: S.td,
                                  children: jsxs("div", {
                                    style: S.row,
                                    children: [
                                      jsx(LoopMeter, { label: "CI-fix", value: st.ci_fix_attempts, max: st.ci_fix_max }),
                                      jsx(LoopMeter, { label: "review", value: st.review_rounds, max: st.review_rounds_max }),
                                      st.ci_pending ? jsx(Badge, { variant: "outline", children: "CI ⏳" }) : null,
                                      st.escalated ? jsx(Badge, { variant: "warn", children: "escalado" }) : null,
                                    ],
                                  }),
                                }),
                                jsx("td", { style: S.td, children: jsx(Badge, { variant: "outline", children: t.status }) }),
                                jsx("td", {
                                  style: S.td,
                                  children: jsxs("div", {
                                    style: S.row,
                                    children: [
                                      ui && ui.openCard
                                        ? jsx(Button, { size: "xs", variant: "ghost", onClick: () => ui.openCard(t.id, targetBoard), children: "Detalhes" })
                                        : null,
                                      t.status === "triage"
                                        ? jsxs(Fragment, {
                                            children: [
                                              !String(t.title || "").startsWith("DF — ")
                                                ? jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.specify(t.id, targetBoard, t.assignee), children: "Especificar" })
                                                : null,
                                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.act(t.id, "promote", targetBoard, null, { assignee: workerTarget, auto_dispatch: true }), children: "Promover" }),
                                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.reassign(t.id, t.assignee, targetBoard), children: "Reatribuir" }),
                                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.archive(t.id, t.title, targetBoard), children: "Arquivar" }),
                                            ],
                                          })
                                        : null,
                                      t.status === "todo"
                                        ? jsxs(Fragment, {
                                            children: [
                                              bp.length > 0
                                                ? jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.promoteUnlink(t.id, bp, targetBoard, t.assignee), children: "Desvincular & Promover" })
                                                : jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.act(t.id, "promote", targetBoard, null, { assignee: workerTarget, auto_dispatch: true }), children: "Promover" }),
                                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.reassign(t.id, t.assignee, targetBoard), children: "Reatribuir" }),
                                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.archive(t.id, t.title, targetBoard), children: "Arquivar" }),
                                            ],
                                          })
                                        : null,
                                      t.status === "ready" && t.assignee !== "engineer" && t.assignee !== "reviewer"
                                        ? jsxs(Fragment, {
                                            children: [
                                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.act(t.id, "reassign", targetBoard, null, { assignee: "engineer", auto_dispatch: true }), children: "Atribuir engineer" }),
                                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.archive(t.id, t.title, targetBoard), children: "Arquivar" }),
                                            ],
                                          })
                                        : null,
                                      t.status === "blocked"
                                        ? jsxs(Fragment, {
                                            children: [
                                              jsx(Button, {
                                                size: "xs",
                                                variant: "outline",
                                                disabled: actions.busy,
                                                onClick: () => actions.unblockWithNote(t.id, targetBoard, t.title),
                                                children: "Destravar",
                                              }),
                                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.archive(t.id, t.title, targetBoard), children: "Arquivar" }),
                                            ],
                                          })
                                        : null,
                                      t.status === "review"
                                        ? jsxs(Fragment, {
                                            children: [
                                              jsx(Button, { size: "xs", variant: "outline", disabled: actions.busy, onClick: () => actions.act(t.id, "approve_gate", targetBoard), children: "Aprovar" }),
                                              jsx(Button, {
                                                size: "xs",
                                                variant: "outline",
                                                disabled: actions.busy,
                                                onClick: () => actions.requestChanges(t.id, targetBoard),
                                                children: "Ajustes",
                                              }),
                                            ],
                                          })
                                        : null,
                                    ],
                                  }),
                                }),
                              ],
                            },
                            t.id,
                          );
                        }),
                      }),
                    ],
                  }),
                }),
          ],
        }),
      }),
    ],
  });
}

// ---------------------------------------------------------------------------
// View 3: Entrega (staging/production, CI, drift)
// ---------------------------------------------------------------------------

function EnvironmentColumn({ env, info }) {
  const apps = (info && info.applications) || [];
  return jsx(CardBox, {
    title: env === "production" ? "Production" : env === "staging" ? "Staging" : "Plataforma",
    subtitle: `${apps.length} app(s) · Synced ${(info && info.synced) || 0} · Healthy ${(info && info.healthy) || 0}`,
    right: env === "production" ? jsx(Badge, { variant: "warn", children: "deploy com gate humano" }) : env === "staging" ? jsx(Badge, { variant: "outline", children: "deploy automático" }) : null,
    children:
      apps.length === 0
        ? jsx("div", { style: S.muted, children: "Nenhuma aplicação Argo CD neste ambiente." })
        : jsx("div", {
            style: S.stack,
            children: apps.map((a) =>
              jsxs(
                "div",
                {
                  style: S.between,
                  children: [
                    jsxs("div", {
                      children: [
                        jsx("div", { style: { fontWeight: 600, fontSize: "12px" }, children: a.name }),
                        jsx("div", { style: { ...S.muted, ...S.mono }, children: `rev ${shortSha(a.revision)}${a.operation ? ` · ${a.operation}` : ""}` }),
                      ],
                    }),
                    jsxs("div", {
                      style: S.row,
                      children: [
                        jsx(StatusPill, { ok: a.sync === "Synced", warn: a.sync === "OutOfSync", text: a.sync || "?" }),
                        jsx(StatusPill, { ok: a.health === "Healthy", warn: a.health === "Progressing", text: a.health || "?" }),
                      ],
                    }),
                  ],
                },
                a.name,
              ),
            ),
          }),
  });
}

function DeliveryView({ ctx, data }) {
  const envs = data.environments || {};
  const repos = Array.isArray(data.tracked_repos) ? data.tracked_repos : [];
  const namespaces = data.namespaces && typeof data.namespaces === "object" ? Object.entries(data.namespaces) : [];
  const [repo, setRepo] = useState("");
  const [ref, setRef] = useState(data.default_ref || "main");
  const [ci, setCi] = useState(null);
  const [paths, setPaths] = useState("");
  const [classified, setClassified] = useState(null);

  const govQ = useQuery({ queryKey: [ctx.source, "governance"], queryFn: () => ctx.rest("/governance") });
  const gov = govQ.data || {};
  const drift = gov.drift || {};

  const ciMut = useMutation({
    mutationFn: ({ r, f }) => ctx.rest(`/delivery/ci?repo=${encodeURIComponent(r)}&ref=${encodeURIComponent(f)}`),
    onSuccess: setCi,
    onError: (err) => host.notifyError(err, parseError(err)),
  });
  const classifyMut = useMutation({
    mutationFn: (body) => ctx.rest("/governance/classify", { method: "POST", body }),
    onSuccess: setClassified,
    onError: (err) => host.notifyError(err, parseError(err)),
  });
  const targetRepo = repo.trim() || repos[0] || "";
  const checks = (ci && ci.checks) || [];

  return jsxs("div", {
    style: S.stack,
    children: [
      (data.argocd || {}).error ? jsx("div", { style: S.bannerWarn, children: `Argo CD / K3s observer: ${data.argocd.error}` }) : null,
      jsx("div", {
        style: S.grid2,
        children: [
          jsx(EnvironmentColumn, { env: "staging", info: envs.staging }, "staging"),
          jsx(EnvironmentColumn, { env: "production", info: envs.production }, "production"),
        ],
      }),
      ((envs.platform || {}).applications || []).length ? jsx(EnvironmentColumn, { env: "platform", info: envs.platform }) : null,

      namespaces.length > 0
        ? jsx(CardBox, {
            title: `Namespaces K3s Spoke (${namespaces.length})`,
            subtitle: "Visão consolidada do observer zero-trust sobre workloads do cluster Spoke",
            children: jsx("div", {
              style: S.grid3,
              children: namespaces.map(([ns, info]) => {
                const pods = Array.isArray(info && info.pods) ? info.pods : [];
                const running = pods.filter((p) => String(p.phase || "").toLowerCase() === "running").length;
                const restarts = pods.reduce((acc, p) => acc + Number(p.restarts || 0), 0);
                return jsxs(
                  "div",
                  {
                    style: S.subbox,
                    children: [
                      jsxs("div", {
                        style: S.between,
                        children: [
                          jsx("span", { style: { ...S.mono, fontWeight: 600 }, children: ns }),
                          jsx(StatusPill, { ok: !(info && info.error) && running === pods.length, warn: true, text: (info && info.error) ? "erro" : `${running}/${pods.length} Running` }),
                        ],
                      }),
                      jsx("div", {
                        style: S.muted,
                        children: info && info.error ? info.error : `Restarts: ${restarts} · Eventos recentes: ${((info && info.events) || []).length}`,
                      }),
                    ],
                  },
                  ns,
                );
              }),
            }),
          })
        : null,

      jsx(CardBox, {
        title: "CI no head SHA exato",
        subtitle: "Evidência de integração = checks do Forgejo + Woodpecker CI (ou GitHub Actions) no SHA exato do PR/branch",
        right: jsxs("div", {
          style: S.row,
          children: [
            data.forge_provider ? jsx(Badge, { variant: "outline", children: `Forge: ${data.forge_provider}` }) : null,
            jsx(StatusPill, { ok: Boolean(data.forge_configured), warn: true, text: data.forge_configured ? "Forge pronto" : "Forge pendente" }),
            data.woodpecker_configured ? jsx(Badge, { variant: "success", children: "Woodpecker conectado" }) : null,
          ],
        }),
        children: jsxs("div", {
          style: S.stack,
          children: [
            jsxs("div", {
              style: S.row,
              children: [
                jsx(Input, { value: repo, placeholder: repos[0] || "owner/repo", list: "riseon-delivery-repos", onChange: (e) => setRepo(e.target.value), style: { maxWidth: "280px" } }),
                jsx("datalist", { id: "riseon-delivery-repos", children: repos.map((r) => jsx("option", { value: r }, r)) }),
                jsx(Input, { value: ref, placeholder: "main ou nº do PR", onChange: (e) => setRef(e.target.value), style: { maxWidth: "160px" } }),
                jsx(Button, { size: "sm", disabled: ciMut.isPending || !targetRepo, onClick: () => ciMut.mutate({ r: targetRepo, f: ref.trim() || "main" }), children: ciMut.isPending ? "Consultando..." : "Consultar CI" }),
              ],
            }),
            ci && ci.error ? jsx("div", { style: S.bannerErr, children: ci.error }) : null,
            ci && !ci.error
              ? jsxs("div", {
                  style: S.stack,
                  children: [
                    jsxs("div", {
                      style: S.row,
                      children: [
                        jsx(StatusPill, { ok: ci.all_green === true, warn: ci.all_green == null, text: ci.all_green ? "Todos os checks verdes" : ci.all_green === false ? "Checks com falha/pendentes" : "Sem veredito" }),
                        jsx("span", { style: S.mono, children: `${ci.repo} @ ${shortSha(ci.sha)}` }),
                        ci.source ? jsx(Badge, { variant: "outline", children: ci.source }) : null,
                      ],
                    }),
                    checks.slice(0, 12).map((c, i) =>
                      jsxs(
                        "div",
                        {
                          style: { ...S.row, ...S.mono },
                          children: [
                            jsx(StatusDot, { tone: c.conclusion === "success" ? "good" : c.conclusion ? "bad" : "warn" }),
                            jsx("span", { children: `${c.workflow ? `${c.workflow} / ` : ""}${c.name}` }),
                            jsx("span", { style: S.muted, children: c.conclusion || c.status || "" }),
                          ],
                        },
                        `${c.name}-${i}`,
                      ),
                    ),
                  ],
                })
              : null,
          ],
        }),
      }),

      jsx(CardBox, {
        title: "Governança: política & drift",
        subtitle: `Policy digest ${String(gov.effective_digest || "—").slice(0, 12)} · sandbox ${(gov.execution || {}).sandbox_mode || "—"}`,
        right: jsx(StatusPill, { ok: Number(drift.drifted_count || 0) === 0, warn: true, text: Number(drift.drifted_count || 0) === 0 ? "Sem drift" : `${drift.drifted_count} drift(s)` }),
        children: jsxs("div", {
          style: S.stack,
          children: [
            (drift.items || []).filter((it) => it.drifted).length
              ? jsx("div", {
                  style: S.stack,
                  children: (drift.items || [])
                    .filter((it) => it.drifted)
                    .map((it) => jsx("div", { style: { ...S.mono, ...S.muted }, children: `${it.area}.${it.key}: git=${JSON.stringify(it.git_value)} runtime=${JSON.stringify(it.runtime_value)}` }, `${it.area}.${it.key}`)),
                })
              : null,
            jsx("label", { style: S.label, children: "Simular classificação de risco (um caminho por linha)" }),
            jsx(Textarea, { rows: 3, value: paths, placeholder: ".woodpecker/ci.yml\nsrc/api/health.py", onChange: (e) => setPaths(e.target.value) }),
            jsxs("div", {
              style: S.row,
              children: [
                jsx(Button, {
                  size: "sm",
                  variant: "outline",
                  disabled: classifyMut.isPending || !targetRepo,
                  onClick: () => classifyMut.mutate({ repo: targetRepo, paths: paths.split(/\n+/).map((p) => p.trim()).filter(Boolean) }),
                  children: "Classificar",
                }),
                jsx(ConfigLink, { ctx, data: gov, name: "policy", children: "Editar política via PR" }),
              ],
            }),
            classified
              ? jsxs("div", {
                  style: S.subbox,
                  children: [
                    jsxs("div", { style: S.row, children: [jsx(Badge, { variant: RISKS.indexOf(classified.risk) >= 2 ? "warn" : "outline", children: `risco: ${classified.risk}` }), jsx("span", { style: S.mono, children: Object.entries(classified.gates || {}).map(([g, r]) => `${g}=${r}`).join(" · ") })] }),
                    (classified.reasons || []).length ? jsx("div", { style: S.muted, children: (classified.reasons || []).join(" · ") }) : null,
                  ],
                })
              : null,
          ],
        }),
      }),
    ],
  });
}

// ---------------------------------------------------------------------------
// View 4: Monitor (Monitor -> Plan triage, source health, grouped signals)
// ---------------------------------------------------------------------------

function monitorSourceDetail(id, src) {
  const list = (v) => (Array.isArray(v) ? v : []);
  if (id === "victoriametrics") return `${Object.keys(src.signals || {}).length} consulta(s) PromQL`;
  if (id === "argocd") return `${list(src.applications).length} aplicação(ões) · ${list(src.anomalies).length} com anomalia`;
  if (id === "events") return `${list(src.events).length} evento(s) Warning`;
  if (id === "renovate_jobs") {
    const jobs = src.jobs || {};
    return `${list(jobs.cronjobs).length} CronJob(s) · ${jobs.active || 0} ativo(s) · ${jobs.succeeded || 0} ok · ${list(jobs.failed).length} falha(s)`;
  }
  return `${list(src.pull_requests).length} PR(s) analisado(s)`;
}

function MonitorSourceCard({ source, state, count }) {
  const known = Boolean(state);
  const online = known && Boolean(state.available);
  const incomplete = known && ["no_data", "degraded", "not_configured"].includes(state.status);
  const statusLabel = !known ? "aguardando" : ({ no_data: "sem dados", degraded: "parcial", not_configured: "não configurado" }[state.status] || (online ? "online" : "indisponível"));
  const accent = incomplete ? "var(--ui-yellow)" : !known ? "var(--ui-stroke-tertiary)" : !online ? "var(--ui-red)" : count > 0 ? "var(--ui-yellow)" : "var(--ui-green)";
  return jsxs("div", {
    style: { ...S.card, gap: "6px", borderTop: `3px solid ${accent}` },
    children: [
      jsxs("div", {
        style: S.between,
        children: [
          jsx("span", { style: { fontSize: "13px", fontWeight: 600 }, children: source.label }),
          jsx(StatusPill, { ok: online && !incomplete, warn: !known || incomplete, text: statusLabel }),
        ],
      }),
      // An offline source has an unknown signal count, not zero.
      jsx("div", { style: { fontSize: "22px", fontWeight: 700 }, children: (online && state.status !== "no_data") || count > 0 ? String(count) : "—" }),
      jsx("div", { style: S.muted, children: source.hint }),
      known
        ? jsx("div", { style: { ...S.muted, ...S.mono }, children: online ? monitorSourceDetail(source.id, state) : state.error || "sem detalhe do erro" })
        : null,
    ],
  });
}

function MonitorFinding({ ctx, finding }) {
  const prUrl = finding.pr && finding.pr.html_url;
  return jsxs("div", {
    style: S.subbox,
    children: [
      jsxs("div", {
        style: S.between,
        children: [
          jsx("span", { style: { fontWeight: 600, fontSize: "12px", wordBreak: "break-word" }, children: finding.summary || finding.kind }),
          jsxs("div", {
            style: S.row,
            children: [
              finding.environment ? jsx(Badge, { variant: "outline", children: finding.environment }) : null,
              finding.namespace ? jsx(Badge, { variant: "outline", children: finding.namespace }) : null,
              finding.risk ? jsx(Badge, { variant: finding.risk === "routine" ? "success" : "warn", children: `risco: ${finding.risk}` }) : null,
              isSafeHttpUrl(prUrl) ? jsx(Button, { size: "xs", variant: "ghost", onClick: () => openSafeExternal(ctx, prUrl), children: "Abrir PR" }) : null,
            ],
          }),
        ],
      }),
      finding.fingerprint ? jsx("div", { style: { ...S.muted, ...S.mono }, children: `fingerprint: ${finding.fingerprint}` }) : null,
    ],
  });
}

function MonitorView({ ctx, query, invalidate }) {
  const [lastRun, setLastRun] = useState(null);
  const [expanded, setExpanded] = useState({});

  const runMut = useMutation({
    mutationFn: (dryRun) => ctx.rest("/monitor/run", { method: "POST", body: { dry_run: Boolean(dryRun) } }),
    onSuccess: (res) => {
      setLastRun(res);
      host.notify({
        kind: "success",
        message: `Monitor ${res && res.dry_run ? "(dry-run) " : ""}concluído: ${((res && res.planned_actions) || []).length} ação(ões).`,
      });
      invalidate();
    },
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  // Prefer the latest GET so a refresh is never hidden behind an older run.
  const mon = query.data || (lastRun && lastRun.signals) || null;
  const sources = (mon && mon.sources) || {};
  const findings = mon && Array.isArray(mon.findings) ? mon.findings : [];
  const online = MONITOR_SOURCES.filter((src) => sources[src.id] && sources[src.id].available).length;
  const offline = MONITOR_SOURCES.filter((src) => !sources[src.id] || !sources[src.id].available).length;
  const incomplete = MONITOR_SOURCES.filter((src) => !sources[src.id] || !sources[src.id].available || ["no_data", "degraded"].includes(sources[src.id].status)).length;
  const groups = Object.entries(
    findings.reduce((acc, f) => {
      const kind = f.kind || "outro";
      (acc[kind] = acc[kind] || []).push(f);
      return acc;
    }, {}),
  ).sort((a, b) => b[1].length - a[1].length);
  const planned = (lastRun && lastRun.planned_actions) || [];

  return jsxs("div", {
    style: S.stack,
    children: [
      jsx(CardBox, {
        title: mon ? `Monitor → Plan (${findings.length} sinal(is))` : "Monitor → Plan",
        subtitle: "Detecção de anomalias (pods, Argo drift, Renovate CVE) alimentando cartões MT ou routine-fix",
        right: jsxs("div", {
          style: S.row,
          children: [
            jsx(Button, { size: "sm", variant: "outline", disabled: query.isFetching, onClick: () => query.refetch && query.refetch(), children: "Atualizar sinais" }),
            jsx(Button, { size: "sm", variant: "outline", disabled: runMut.isPending, onClick: () => runMut.mutate(true), children: "Dry-run Monitor" }),
            jsx(Button, { size: "sm", disabled: runMut.isPending, onClick: () => runMut.mutate(false), children: runMut.isPending ? "Executando..." : "Rodar triagem" }),
          ],
        }),
        children: jsxs("div", {
          style: S.stack,
          children: [
            query.isError ? jsx("div", { style: S.bannerWarn, children: `Monitor indisponível: ${parseError(query.error)}` }) : null,
            query.isLoading ? jsx("div", { style: S.muted, children: "Consultando fontes do Monitor..." }) : null,
            jsxs("div", {
              style: S.kpiGrid,
              children: [
                jsx(Kpi, { title: "Sinais ativos", value: mon ? String(findings.length) : "—", sub: `${groups.length} tipo(s)`, tone: findings.length > 0 ? "warn" : null }),
                jsx(Kpi, { title: "Fontes online", value: mon ? `${online}/${MONITOR_SOURCES.length}` : "—", sub: `${offline} indisponível(is)`, tone: offline > 0 ? "bad" : online === MONITOR_SOURCES.length ? "good" : null }),
              ],
            }),
            lastRun
              ? jsxs("div", {
                  style: S.bannerOk,
                  children: [
                    jsx("div", {
                      children: `Última execução ${lastRun.dry_run ? "(dry-run)" : ""}: ${(lastRun.active_anomalies || []).length} anomalia(s) ativa(s) · ${(lastRun.routine_dispatches || []).length} routine-fix · ${(lastRun.informational_prs || []).length} PR(s) informativo(s).`,
                    }),
                    planned.length === 0
                      ? jsx("div", { children: "Nenhuma ação planejada." })
                      : planned.map((a, i) =>
                          jsx("div", { children: `• ${MONITOR_ACTION_LABELS[a.action] || a.action}${a.board ? ` · board: ${a.board}` : ""}${a.count ? ` (${a.count} sinal(is))` : ""}` }, `${a.action}-${a.fingerprint || i}`),
                        ),
                  ],
                })
              : null,
          ],
        }),
      }),

      jsx("div", {
        style: S.kpiGrid,
        children: MONITOR_SOURCES.map((src) =>
          jsx(MonitorSourceCard, { source: src, state: sources[src.id], count: findings.filter((f) => src.kinds.includes(f.kind)).length }, src.id),
        ),
      }),

      mon
        ? jsx(CardBox, {
            title: "Sinais por tipo",
            children: groups.length === 0
              ? jsx("div", {
                  style: incomplete > 0 ? S.bannerWarn : S.muted,
                  children: incomplete > 0
                    ? `Nenhum sinal nas fontes disponíveis. ${incomplete} fonte(s) sem cobertura completa: o resultado está incompleto.`
                    : "Nenhuma anomalia ativa detectada pelo Monitor.",
                })
              : jsx("div", {
                  style: S.stack,
                  children: groups.map(([kind, rows]) => {
                    const open = Boolean(expanded[kind]);
                    return jsxs(
                      "div",
                      {
                        style: S.stack,
                        children: [
                          jsxs("div", {
                            style: S.between,
                            children: [
                              jsx("span", { style: { fontSize: "12px", fontWeight: 600 }, children: SIGNAL_KIND_LABELS[kind] || kind }),
                              jsx(Badge, { variant: "outline", children: String(rows.length) }),
                            ],
                          }),
                          // Share of all signals: a neutral fill, since it is not a health measure.
                          jsx("div", {
                            style: S.barTrack,
                            children: jsx("div", { style: { width: `${clampPct((rows.length / findings.length) * 100)}%`, height: "100%", background: "var(--ui-accent)" } }),
                          }),
                          (open ? rows : rows.slice(0, MONITOR_GROUP_PREVIEW)).map((f, i) => jsx(MonitorFinding, { ctx, finding: f }, f.fingerprint || i)),
                          rows.length > MONITOR_GROUP_PREVIEW
                            ? jsx(Button, {
                                size: "xs",
                                variant: "ghost",
                                onClick: () => setExpanded({ ...expanded, [kind]: !open }),
                                children: open ? "Mostrar menos" : `Mostrar mais ${rows.length - MONITOR_GROUP_PREVIEW}`,
                              })
                            : null,
                        ],
                      },
                      kind,
                    );
                  }),
                }),
          })
        : null,
    ],
  });
}

// ---------------------------------------------------------------------------
// View 5: Agentes & Orçamentos
// ---------------------------------------------------------------------------

function AuxiliaryModelsCard({ ctx, auxiliary, invalidate }) {
  const aux = auxiliary && typeof auxiliary === "object" ? auxiliary : {};
  const tasksMap = aux.tasks && typeof aux.tasks === "object" ? aux.tasks : {};
  const defaultsMap = aux.defaults && typeof aux.defaults === "object" ? aux.defaults : {};
  const availableProviders = Array.isArray(aux.available_providers) ? aux.available_providers : [];
  const suggestedRoutes = Array.isArray(aux.suggested_routes) ? aux.suggested_routes : [];
  const taskKeys = Object.keys(tasksMap).length ? Object.keys(tasksMap) : ["triage_specifier", "kanban_decomposer"];

  const [selectedTask, setSelectedTask] = useState(taskKeys[0] || "triage_specifier");
  const [drafts, setDrafts] = useState({});

  const activeKey = taskKeys.includes(selectedTask) ? selectedTask : (taskKeys[0] || "triage_specifier");
  const serverTask = tasksMap[activeKey] || {
    task: activeKey,
    label: activeKey === "kanban_decomposer" ? "Kanban Decomposer (Decompor cartões)" : "Triage Specifier (Especificar cartões)",
    provider: "google-ai-ultra",
    model: "gemini-3.5-flash-lite",
    timeout: 120,
    fallback_chain: [],
    in_sync: true,
  };
  const form = drafts[activeKey] || serverTask;
  const chain = Array.isArray(form.fallback_chain) ? form.fallback_chain : [];
  const defaultEntry = defaultsMap[activeKey] || null;
  const dirty = Boolean(drafts[activeKey]);

  const primaryProviders = Array.from(
    new Set([...AUX_PROVIDERS, ...availableProviders, "auto", String(form.provider || "").trim()].filter(Boolean)),
  );
  const fallbackProviders = Array.from(
    new Set(
      [...AUX_PROVIDERS, ...availableProviders, ...chain.map((r) => String((r && r.provider) || "").trim())].filter(
        (p) => Boolean(p) && p !== "auto",
      ),
    ),
  );

  function updateForm(patch) {
    setDrafts((prev) => ({
      ...prev,
      [activeKey]: {
        provider: form.provider || "google-ai-ultra",
        model: form.model || "",
        timeout: Number(form.timeout || 120),
        fallback_chain: chain.map((r) => ({ provider: r.provider || "kilocode", model: r.model || "" })),
        ...patch,
      },
    }));
  }

  function updateFallbackRow(idx, patch) {
    const next = chain.map((r, i) => (i === idx ? { provider: r.provider || "kilocode", model: r.model || "", ...patch } : r));
    updateForm({ fallback_chain: next });
  }

  function moveFallbackRow(idx, delta) {
    const target = idx + delta;
    if (target < 0 || target >= chain.length) return;
    const next = chain.slice();
    const item = next[idx];
    next[idx] = next[target];
    next[target] = item;
    updateForm({ fallback_chain: next });
  }

  function removeFallbackRow(idx) {
    updateForm({ fallback_chain: chain.filter((_, i) => i !== idx) });
  }

  function addFallbackRow() {
    if (chain.length >= 8) return;
    const used = new Set(chain.map((r) => `${r.provider}/${r.model}`));
    used.add(`${form.provider}/${form.model}`);
    const nextCandidate =
      suggestedRoutes.find((r) => r && r.provider !== "auto" && !used.has(`${r.provider}/${r.model}`)) || {
        provider: "claude-subscription-directsdk-experimental",
        model: "claude-haiku-4-5",
      };
    updateForm({ fallback_chain: [...chain, { provider: nextCandidate.provider, model: nextCandidate.model }] });
  }

  const saveMut = useMutation({
    mutationFn: (body) => ctx.rest("/workflows/auxiliary", { method: "PUT", body }),
    onSuccess: () => {
      setDrafts((prev) => {
        const next = { ...prev };
        delete next[activeKey];
        return next;
      });
      host.notify({ kind: "success", message: `Configuração auxiliar de '${activeKey}' salva (aplicação imediata em root + architect-lead).` });
      invalidate();
    },
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  function saveCurrent() {
    const parsedTimeout = Number(form.timeout);
    saveMut.mutate({
      task: activeKey,
      provider: String(form.provider || "").trim(),
      model: String(form.model || "").trim(),
      timeout: Number.isFinite(parsedTimeout) ? Math.round(parsedTimeout) : 120,
      fallback_chain: chain.map((r) => ({
        provider: String((r && r.provider) || "").trim(),
        model: String((r && r.model) || "").trim(),
      })),
    });
  }

  return jsx(CardBox, {
    title: "Modelos auxiliares (TRIAGE & Decompose)",
    subtitle: `${serverTask.provider || "auto"}${serverTask.model ? `/${serverTask.model}` : ""} · timeout ${serverTask.timeout || 120}s · ${Array.isArray(serverTask.fallback_chain) ? serverTask.fallback_chain.length : 0} fallback(s)`,
    right: jsxs("div", {
      style: S.row,
      children: [
        jsx(StatusPill, {
          ok: Boolean(serverTask.in_sync),
          warn: true,
          text: serverTask.in_sync ? "Sincronizado (gateway + desktop)" : "Fora de sincronia (salve para alinhar)",
        }),
        jsx(Badge, { variant: "outline", children: "Aplicação imediata (sem restart)" }),
      ],
    }),
    children: jsxs("div", {
      style: S.stack,
      children: [
        jsxs("div", {
          style: S.between,
          children: [
            jsx("div", {
              style: S.row,
              children: taskKeys.map((k) => {
                const label = k === "triage_specifier" ? "Triage Specifier" : k === "kanban_decomposer" ? "Kanban Decomposer" : k;
                return jsx(
                  Button,
                  { size: "sm", variant: activeKey === k ? "default" : "outline", onClick: () => setSelectedTask(k), children: label },
                  k,
                );
              }),
            }),
            availableProviders.length
              ? jsx("div", { style: { ...S.muted, ...S.mono }, children: `Assinaturas/credenciais detectadas: ${availableProviders.join(", ")}` })
              : null,
          ],
        }),
        jsx("datalist", {
          id: "riseon-aux-models",
          children: suggestedRoutes.map((r) => jsx("option", { value: r.model, children: `${r.provider}/${r.model}` }, `${r.provider}/${r.model}`)),
        }),
        jsxs("div", {
          style: S.grid3,
          children: [
            jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "Provider primário" }),
                jsx("select", {
                  style: { ...S.select, width: "100%" },
                  value: form.provider || "google-ai-ultra",
                  onChange: (e) => updateForm({ provider: e.target.value }),
                  children: primaryProviders.map((p) => jsx("option", { value: p, children: p }, p)),
                }),
              ],
            }),
            jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "Modelo primário" }),
                jsx(Input, {
                  value: form.model || "",
                  list: "riseon-aux-models",
                  placeholder: form.provider === "auto" ? "auto (opcional)" : "gemini-3.5-flash-lite",
                  onChange: (e) => updateForm({ model: e.target.value }),
                }),
              ],
            }),
            jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "Timeout (s, 10–600)" }),
                jsx(Input, {
                  type: "number",
                  min: "10",
                  max: "600",
                  value: String(form.timeout ?? 120),
                  onChange: (e) => updateForm({ timeout: e.target.value }),
                }),
              ],
            }),
          ],
        }),
        jsxs("div", {
          style: S.subbox,
          children: [
            jsxs("div", {
              style: S.between,
              children: [
                jsx("div", { style: { fontWeight: 600, fontSize: "12px" }, children: `Cadeia de fallback (${chain.length})` }),
                jsx(Button, {
                  size: "xs",
                  variant: "outline",
                  disabled: chain.length >= 8 || saveMut.isPending,
                  onClick: addFallbackRow,
                  children: "+ Adicionar fallback",
                }),
              ],
            }),
            chain.length === 0
              ? jsx("div", { style: S.bannerWarn, children: "Sem fallback configurado: se o modelo primário falhar ou estiver sem cota, a tarefa irá parar." })
              : chain.map((fb, idx) =>
                  jsxs(
                    "div",
                    {
                      style: S.row,
                      children: [
                        jsx("span", { style: { ...S.mono, ...S.muted, minWidth: "24px" }, children: `${idx + 1}.` }),
                        jsx("select", {
                          style: S.select,
                          value: fb.provider || "kilocode",
                          onChange: (e) => updateFallbackRow(idx, { provider: e.target.value }),
                          children: fallbackProviders.map((p) => jsx("option", { value: p, children: p }, p)),
                        }),
                        jsx("div", {
                          style: { flex: "1 1 220px" },
                          children: jsx(Input, {
                            value: fb.model || "",
                            list: "riseon-aux-models",
                            placeholder: "claude-haiku-4-5",
                            onChange: (e) => updateFallbackRow(idx, { model: e.target.value }),
                          }),
                        }),
                        jsx(Button, { size: "xs", variant: "outline", disabled: idx === 0 || saveMut.isPending, onClick: () => moveFallbackRow(idx, -1), children: "↑" }),
                        jsx(Button, { size: "xs", variant: "outline", disabled: idx === chain.length - 1 || saveMut.isPending, onClick: () => moveFallbackRow(idx, 1), children: "↓" }),
                        jsx(Button, { size: "xs", variant: "outline", disabled: saveMut.isPending, onClick: () => removeFallbackRow(idx), children: "Remover" }),
                      ],
                    },
                    `${activeKey}-fb-${idx}`,
                  ),
                ),
          ],
        }),
        jsxs("div", {
          style: S.between,
          children: [
            jsx("div", {
              style: S.muted,
              children: dirty ? "Alterações não salvas — clique em Salvar configuração para aplicar em gateway e desktop." : "Atualiza config.yaml de default (gateway/API) e architect-lead (Desktop).",
            }),
            jsxs("div", {
              style: S.row,
              children: [
                defaultEntry
                  ? jsx(Button, {
                      size: "sm",
                      variant: "outline",
                      disabled: saveMut.isPending,
                      onClick: () =>
                        updateForm({
                          provider: defaultEntry.provider || "google-ai-ultra",
                          model: defaultEntry.model || "gemini-3.5-flash-lite",
                          timeout: Number(defaultEntry.timeout || 120),
                          fallback_chain: Array.isArray(defaultEntry.fallback_chain)
                            ? defaultEntry.fallback_chain.map((r) => ({ provider: r.provider, model: r.model }))
                            : [],
                        }),
                      children: "Restaurar padrão",
                    })
                  : null,
                jsx(Button, {
                  size: "sm",
                  disabled: saveMut.isPending,
                  onClick: saveCurrent,
                  children: saveMut.isPending ? "Salvando..." : "Salvar configuração",
                }),
              ],
            }),
          ],
        }),
      ],
    }),
  });
}

function BudgetsCard({ ctx, boardSlug, ui, invalidate }) {
  const bQ = useQuery({
    queryKey: [ctx.source, "budgets", boardSlug || ""],
    queryFn: () => ctx.rest(boardSlug ? `/budgets?board=${encodeURIComponent(boardSlug)}` : "/budgets"),
    refetchInterval: 30000,
  });

  const clearMut = useMutation({
    mutationFn: (body) => ctx.rest("/budgets/clear", { method: "POST", body }),
    onSuccess: (res) => {
      host.notify({
        kind: "success",
        message: `Kill-switch liberado para ${(res && res.scope) || ""} '${(res && res.subject) || ""}'.`,
      });
      invalidate();
    },
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  const b = bQ.data || {};
  const profiles = Array.isArray(b.profiles) ? b.profiles : [];
  const cards = Array.isArray(b.cards) ? b.cards : [];
  const warnPct = Math.round(Number(b.warn_ratio || 0.8) * 100);
  const haltedCount = Number(b.halted_count || 0);

  function askClear(scope, subject, reason, canUnblock) {
    const doClear = () =>
      clearMut.mutateAsync({
        scope,
        subject: String(subject),
        board: b.board || boardSlug || null,
        unblock: Boolean(canUnblock),
      });
    if (!ui || !ui.askConfirm) return doClear();
    ui.askConfirm({
      title: `Liberar kill-switch de ${scope === "profile" ? `perfil '${subject}'` : `cartão ${subject}`}?`,
      description: `${reason ? `Motivo atual: ${reason}. ` : ""}${canUnblock ? "Além de remover a trava de orçamento, tentará destravar o cartão para READY." : "Remove a trava persistida no dia UTC para permitir novas execuções."}`,
      confirmLabel: canUnblock ? "Liberar e destravar" : "Liberar kill-switch",
      destructive: true,
      onConfirm: doClear,
    });
  }

  return jsx(CardBox, {
    title: `Orçamentos & Kill-Switch (${profiles.length} perfis · ${cards.length} cartões)`,
    subtitle: bQ.isLoading
      ? "Consultando limites e kill-switches..."
      : b.available
        ? `Alerta em ${warnPct}% · board: ${b.board || "default"} · ${b.enabled ? "política ativa" : "desabilitado"}`
        : b.error || "Política budgets.yaml indisponível",
    right: jsx(StatusPill, {
      ok: Boolean(b.available) && haltedCount === 0 && Number(b.warn_count || 0) === 0,
      warn: Boolean(b.available) && haltedCount === 0,
      text: haltedCount > 0 ? `${haltedCount} kill-switch(es) ativo(s)` : Number(b.warn_count || 0) > 0 ? `${b.warn_count} alerta(s)` : "Dentro do limite",
    }),
    children: jsxs("div", {
      style: S.stack,
      children: [
        haltedCount > 0
          ? jsx("div", {
              style: S.bannerErr,
              children: `${haltedCount} trava(s) de orçamento ativa(s) no kill-switch. Workers parados só podem chamar ferramentas de coordenação Kanban até você liberar abaixo.`,
            })
          : null,
        profiles.length > 0
          ? jsx("div", {
              style: S.grid3,
              children: profiles.map((p) =>
                jsxs(
                  "div",
                  {
                    style: p.halted ? { ...S.subbox, borderColor: "var(--ui-red)", background: tint("var(--ui-red)", 8) } : S.subbox,
                    children: [
                      jsxs("div", {
                        style: S.between,
                        children: [
                          jsx("span", { style: { fontWeight: 600 }, children: p.profile }),
                          p.halted
                            ? jsx(Badge, { variant: "destructive", children: "PARADO" })
                            : jsx("span", { style: { ...S.mono, ...S.muted }, children: `${fmtNum(p.pct_tokens, "%")}` }),
                        ],
                      }),
                      jsx(ProgressBar, { pct: p.pct_tokens != null ? p.pct_tokens : p.pct_usd, warnThreshold: warnPct }),
                      jsx("div", {
                        style: { ...S.muted, ...S.mono },
                        children: `Tokens (UTC): ${fmtCompact(p.total_tokens)} / ${fmtCompact(p.limit_tokens)}`,
                      }),
                      jsx("div", {
                        style: { ...S.muted, ...S.mono },
                        children: `Custo est.: ${fmtUsd(p.cost_usd)} / ${fmtUsd(p.limit_usd)}`,
                      }),
                      p.halted
                        ? jsxs(Fragment, {
                            children: [
                              p.halt_reason ? jsx("div", { style: S.muted, children: p.halt_reason }) : null,
                              jsx(Button, {
                                size: "xs",
                                variant: "destructiveOutline",
                                disabled: clearMut.isPending,
                                onClick: () => askClear("profile", p.profile, p.halt_reason, false),
                                children: "Liberar kill-switch",
                              }),
                            ],
                          })
                        : null,
                    ],
                  },
                  p.profile,
                ),
              ),
            })
          : jsx("div", { style: S.muted, children: "Nenhum consumo diário por perfil registrado ainda." }),

        cards.length > 0
          ? jsx("div", {
              style: S.tableWrap,
              children: jsxs("table", {
                style: S.table,
                children: [
                  jsx("thead", {
                    children: jsx("tr", {
                      children: ["Cartão", "Risco", "Tokens", "USD est.", "Status", ""].map((h) => jsx("th", { style: S.th, children: h }, h)),
                    }),
                  }),
                  jsx("tbody", {
                    children: cards.slice(0, 15).map((c) =>
                      jsxs(
                        "tr",
                        {
                          style: c.halted ? { background: tint("var(--ui-red)", 10) } : null,
                          children: [
                            jsx("td", {
                              style: S.td,
                              children: ui && ui.openCard
                                ? jsx("button", { type: "button", style: S.linkBtn, onClick: () => ui.openCard(c.task_id, b.board || boardSlug || null), children: c.title || c.task_id })
                                : jsx("span", { style: { fontWeight: 600 }, children: c.title || c.task_id }),
                            }),
                            jsx("td", { style: S.td, children: jsx(Badge, { variant: "outline", children: c.risk || "feature" }) }),
                            jsx("td", { style: { ...S.td, ...S.mono }, children: `${fmtCompact(c.total_tokens)} / ${fmtCompact(c.limit_tokens)}` }),
                            jsx("td", { style: { ...S.td, ...S.mono }, children: `${fmtUsd(c.cost_usd)} / ${fmtUsd(c.limit_usd)}` }),
                            jsx("td", {
                              style: S.td,
                              children: c.halted ? jsx(Badge, { variant: "destructive", children: "halted" }) : jsx(Badge, { variant: "outline", children: c.status || "ativo" }),
                            }),
                            jsx("td", {
                              style: S.td,
                              children: c.halted
                                ? jsx(Button, {
                                    size: "xs",
                                    variant: "destructiveOutline",
                                    disabled: clearMut.isPending,
                                    onClick: () => askClear("card", c.task_id, c.halt_reason, true),
                                    children: "Liberar & destravar",
                                  })
                                : null,
                            }),
                          ],
                        },
                        c.task_id,
                      ),
                    ),
                  }),
                ],
              }),
            })
          : null,
      ],
    }),
  });
}

function AgentsView({ ctx, data, boardSlug, ui, invalidate }) {
  const profiles = Array.isArray(data.profiles) ? data.profiles : [];
  const [probes, setProbes] = useState(null);

  const wsQ = useQuery({ queryKey: [ctx.source, "workspaces"], queryFn: () => ctx.rest("/workspaces") });
  const auxQ = useQuery({ queryKey: [ctx.source, "auxiliary"], queryFn: () => ctx.rest("/workflows/auxiliary") });

  const ws = wsQ.data || {};
  const auxData = auxQ.data || data.auxiliary || {};
  const execCaps = ws.executor_capabilities || {};
  const capMap = execCaps.capabilities || {};

  const probeMut = useMutation({
    mutationFn: () => ctx.rest("/agents/probe", { method: "POST" }),
    onSuccess: (res) => {
      setProbes(res);
      invalidate();
    },
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  const probeRows = Object.entries((probes && probes.probes) || {});
  const visibleCapEntries = Object.entries(capMap).filter(
    ([, val]) => val && typeof val === "object" && !Array.isArray(val) && val.applicable !== false && Object.prototype.hasOwnProperty.call(val, "ok"),
  );

  return jsxs("div", {
    style: S.stack,
    children: [
      jsx(CardBox, {
        title: "Perfis da Factory",
        subtitle: "architect-lead (decide/planeja · Holographic) · engineer (sandbox gVisor) · reviewer (sandbox somente leitura)",
        right: jsxs("div", {
          style: S.row,
          children: [
            data.forge_provider ? jsx(Badge, { variant: "outline", children: `Forge: ${data.forge_provider}` }) : null,
            data.credential_gateway_active ? jsx(Badge, { variant: "success", children: "Credential Gateway ativo" }) : null,
          ],
        }),
        children:
          profiles.length === 0
            ? jsx("div", { style: S.muted, children: "Nenhum perfil carregado." })
            : jsx("div", {
                style: S.grid3,
                children: profiles.map((p) => {
                  const env = p.env_readiness || {};
                  const missing = Object.entries(env).filter(([, ok]) => !ok).map(([k]) => k);
                  const oauths = Array.isArray(p.oauth_providers) ? p.oauth_providers : [];
                  const routes = p.delegation && Array.isArray(p.delegation.routes) ? p.delegation.routes : [];
                  const ms = p.memory_store || null;
                  return jsxs(
                    "div",
                    {
                      style: S.subbox,
                      children: [
                        jsxs("div", {
                          style: S.between,
                          children: [
                            jsxs("div", {
                              children: [
                                jsx("div", { style: { fontWeight: 600 }, children: p.name }),
                                p.role ? jsx("div", { style: S.muted, children: p.role }) : null,
                              ],
                            }),
                            jsx(StatusPill, {
                              ok: Boolean(p.exists) && missing.length === 0,
                              warn: Boolean(p.exists),
                              text: !p.exists ? "ausente" : missing.length ? `${missing.length} env faltando` : "pronto",
                            }),
                          ],
                        }),
                        jsx("div", { style: { ...S.muted, ...S.mono }, children: `modelo: ${(p.model || {}).provider || "—"}/${(p.model || {}).default || "—"}` }),
                        jsx("div", {
                          style: S.muted,
                          children: `terminal: ${((p.terminal || {}).backend) || "—"} · memória: ${p.memory_provider || "—"}${ms ? ` (${ms.exists ? "SQLite OK" : "não inicializada"})` : ""}`,
                        }),
                        oauths.length > 0
                          ? jsx("div", {
                              style: S.row,
                              children: oauths.map((prov) =>
                                jsx(Badge, { variant: "success", children: `OAuth: ${prov === "claude-subscription-directsdk-experimental" ? "Claude Sub" : prov}` }, prov),
                              ),
                            })
                          : null,
                        routes.length > 0
                          ? jsx("div", {
                              style: S.muted,
                              children: `Rotas de delegação: ${routes.map((r) => `${r.name} (${r.provider || "?"})`).join(" · ")}`,
                            })
                          : null,
                        missing.length ? jsx("div", { style: { ...S.muted, ...S.mono }, children: `pendências env: ${missing.join(", ")}` }) : null,
                      ],
                    },
                    p.name,
                  );
                }),
              }),
      }),

      jsx(BudgetsCard, { ctx, boardSlug, ui, invalidate }),

      jsx(AuxiliaryModelsCard, { ctx, auxiliary: auxData, invalidate }),

      jsx(CardBox, {
        title: "Probes ao vivo & Capabilities do executor",
        subtitle: `Modo: ${execCaps.sandbox_mode || "docker-gvisor"} · ${(ws.workspaces || []).length} workspace(s) · executor ${execCaps.all_ready ? "pronto" : "aguardando probe"}`,
        right: jsx(Button, { size: "sm", variant: "outline", disabled: probeMut.isPending, onClick: () => probeMut.mutate(), children: probeMut.isPending ? "Testando..." : "Rodar probes" }),
        children: jsxs("div", {
          style: S.stack,
          children: [
            visibleCapEntries.length > 0
              ? jsxs("div", {
                  style: S.row,
                  children: visibleCapEntries.map(([name, val]) =>
                    jsx(StatusPill, { ok: Boolean(val.ok), text: `${name}: ${val.ok ? "OK" : val.detail || "falha"}` }, name),
                  ),
                })
              : null,
            probeRows.length === 0
              ? jsx("div", { style: S.muted, children: "Clique em 'Rodar probes' para validar sandbox-broker (gVisor), Holographic, Forge, K3s observer e VictoriaMetrics." })
              : jsx("div", {
                  style: S.stack,
                  children: probeRows.map(([name, v]) =>
                    jsxs(
                      "div",
                      {
                        style: S.row,
                        children: [
                          jsx(StatusDot, { tone: v.ok ? "good" : "bad" }),
                          jsx("span", { style: { ...S.mono, fontWeight: 600 }, children: name }),
                          jsx("span", { style: { ...S.muted, ...S.mono }, children: String(v.detail || v.version || (v.remaining != null ? `${v.remaining}/${v.limit}` : "") || (v.applications != null ? `${v.applications} apps` : "")) }),
                        ],
                      },
                      name,
                    ),
                  ),
                }),
            jsxs("div", {
              style: S.row,
              children: [
                jsx("span", { style: { ...S.muted, ...S.mono }, children: `workspaces: ${fmtNum((ws.workspaces_disk || {}).used_percent, "%")} usado` }),
                ...(ws.mise_tools_grouped || []).slice(0, 8).map((t) => jsx(Badge, { variant: "outline", children: `${t.tool}@${t.active_version || "—"}` }, t.tool)),
              ],
            }),
          ],
        }),
      }),
    ],
  });
}

// ---------------------------------------------------------------------------
// View 6: Métricas DORA+Sec & Telemetria (with lightweight inline SVG charts)
// ---------------------------------------------------------------------------

function DispatchHistoryChart({ history }) {
  const [win, setWin] = useState("6h");
  const hMap = history && typeof history === "object" ? history : {};
  const bucket = hMap[win] || hMap["6h"] || hMap["24h"] || hMap["1h"] || {};
  const labels = Array.isArray(bucket.labels) ? bucket.labels : [];
  const values = Array.isArray(bucket.dispatch_runs) ? bucket.dispatch_runs.map((v) => Number(v || 0)) : [];
  const maxVal = Math.max(1, ...values);
  const w = 420;
  const h = 132;
  const padX = 18;
  const topY = 18;
  const barAreaH = 82;
  const stepX = labels.length > 0 ? (w - padX * 2) / labels.length : 40;
  const barW = Math.max(14, Math.min(34, stepX * 0.56));

  return jsx(CardBox, {
    title: "Execuções de Dispatch (histórico real)",
    subtitle: "Distribuição temporal das execuções do Kanban por janela",
    right: jsx("div", {
      style: S.row,
      children: ["1h", "6h", "24h"].map((k) =>
        jsx(Button, { size: "xs", variant: win === k ? "default" : "outline", onClick: () => setWin(k), children: k }, k),
      ),
    }),
    children: labels.length === 0
      ? jsx("div", { style: S.muted, children: "Sem série histórica disponível." })
      : jsxs("svg", {
          viewBox: `0 0 ${w} ${h}`,
          style: { width: "100%", maxHeight: "160px", display: "block" },
          children: [
            jsx("line", {
              x1: padX,
              y1: topY + barAreaH,
              x2: w - padX,
              y2: topY + barAreaH,
              stroke: "var(--ui-stroke-secondary)",
              strokeWidth: "1",
            }),
            labels.map((lbl, idx) => {
              const count = values[idx] || 0;
              const cx = padX + stepX * idx + stepX / 2;
              const barH = count > 0 ? Math.max(4, Math.round((count / maxVal) * barAreaH)) : 2;
              const y = topY + barAreaH - barH;
              return jsxs(
                "g",
                {
                  children: [
                    jsx("rect", {
                      x: Math.round(cx - barW / 2),
                      y,
                      width: Math.round(barW),
                      height: barH,
                      rx: "3",
                      fill: count > 0 ? "var(--ui-accent)" : "var(--ui-bg-tertiary)",
                    }),
                    count > 0
                      ? jsx("text", {
                          x: cx,
                          y: y - 4,
                          textAnchor: "middle",
                          fontSize: "10",
                          fill: "var(--ui-text-primary)",
                          children: String(count),
                        })
                      : null,
                    jsx("text", {
                      x: cx,
                      y: h - 6,
                      textAnchor: "middle",
                      fontSize: "10",
                      fill: "var(--ui-text-secondary)",
                      children: lbl,
                    }),
                  ],
                },
                `${win}-${idx}`,
              );
            }),
          ],
        }),
  });
}

function KanbanDistributionChart({ dist }) {
  const counts = (dist && dist.counts) || {};
  const byProf = (dist && dist.by_profile) || {};
  const values = KANBAN_COLUMNS.map((c) => Number(counts[c] || 0));
  const maxVal = Math.max(1, ...values);

  const colColor = (col) => {
    if (col === "done") return "var(--ui-green)";
    if (col === "blocked" || col === "triage") return "var(--ui-yellow)";
    if (col === "running" || col === "review" || col === "ready") return "var(--ui-accent)";
    return "var(--ui-text-tertiary)";
  };

  return jsx(CardBox, {
    title: `Distribuição Kanban (${(dist && dist.total_tasks) || 0} cartões)`,
    subtitle: `Board: ${(dist && dist.board) || "default"}`,
    children: jsxs("div", {
      style: S.stack,
      children: [
        jsx("svg", {
          viewBox: `0 0 420 ${KANBAN_COLUMNS.length * 24 + 8}`,
          style: { width: "100%", maxHeight: "190px", display: "block" },
          children: KANBAN_COLUMNS.map((col, idx) => {
            const val = Number(counts[col] || 0);
            const y = idx * 24 + 6;
            const barMaxW = 260;
            const barW = val > 0 ? Math.max(6, Math.round((val / maxVal) * barMaxW)) : 3;
            return jsxs(
              "g",
              {
                children: [
                  jsx("text", {
                    x: 4,
                    y: y + 12,
                    fontSize: "11",
                    fill: "var(--ui-text-secondary)",
                    children: col.toUpperCase(),
                  }),
                  jsx("rect", {
                    x: 84,
                    y: y + 3,
                    width: barMaxW,
                    height: 11,
                    rx: "3",
                    fill: "var(--ui-bg-tertiary)",
                  }),
                  jsx("rect", {
                    x: 84,
                    y: y + 3,
                    width: barW,
                    height: 11,
                    rx: "3",
                    fill: colColor(col),
                  }),
                  jsx("text", {
                    x: 356,
                    y: y + 12,
                    fontSize: "11",
                    fontWeight: "600",
                    fill: "var(--ui-text-primary)",
                    children: String(val),
                  }),
                ],
              },
              col,
            );
          }),
        }),
        Object.keys(byProf).length > 0
          ? jsx("div", {
              style: S.row,
              children: Object.entries(byProf).map(([prof, n]) =>
                jsx(Badge, { variant: "outline", children: `${prof}: ${n}` }, prof),
              ),
            })
          : null,
      ],
    }),
  });
}

function MetricsView({ data }) {
  const dora = data.dora_sec || {};
  const ciLoops = dora.ci_fix_loops || {};
  const rvLoops = dora.review_loops || {};
  const sec = dora.security || {};
  const host_ = data.host || {};
  const vm = data.victoriametrics || {};
  const te = data.tokeneconomizer || {};

  const tiles = [
    ["Zero-Touch Execution", fmtNum(dora.zero_touch_execution_rate_pct, "%"), `${dora.delivered_cards || 0} entregues sem intervenção humana`, Number(dora.zero_touch_execution_rate_pct) >= 80 ? "good" : dora.zero_touch_execution_rate_pct == null ? null : "warn"],
    ["Loop Convergence", fmtNum(dora.loop_convergence_rate_pct, "%"), "loops CI-fix/review que convergiram", Number(dora.loop_convergence_rate_pct) >= 80 ? "good" : dora.loop_convergence_rate_pct == null ? null : "warn"],
    ["Lead Time (mediana)", fmtAge(dora.lead_time_hours_median), "criação → entrega", null],
    ["Deployment Frequency", `${fmtNum(dora.deployment_frequency_per_week)}/sem`, "merges entregues (proxy)", null],
    ["Change Failure Rate", fmtNum(dora.change_failure_rate_pct, "%"), "reabertos após entrega", Number(dora.change_failure_rate_pct) > 15 ? "bad" : null],
    ["MTTR (mediana)", fmtAge(dora.mttr_hours_median), "bloqueio → destravado", null],
  ];

  return jsxs("div", {
    style: S.stack,
    children: [
      jsx(CardBox, {
        title: "DORA + Sec",
        subtitle: `Janela de ${dora.window_days || 30} dias · ${((dora.sources || {}).deployment_frequency) || ""}`,
        children: jsxs("div", {
          style: S.stack,
          children: [
            jsx("div", { style: S.kpiGrid, children: tiles.map(([t, v, s, tone]) => jsx(Kpi, { title: t, value: v, sub: s, tone }, t)) }),
            jsxs("div", {
              style: S.row,
              children: [
                jsx(Badge, { variant: "outline", children: `CI-fix: ${ciLoops.cards || 0} cartão(ões) · ${ciLoops.attempts || 0} tentativa(s) · ${ciLoops.escalated || 0} no limite` }),
                jsx(Badge, { variant: "outline", children: `Review: ${rvLoops.cards || 0} cartão(ões) · ${rvLoops.rounds || 0} rodada(s) · ${rvLoops.escalated || 0} no limite` }),
                jsx(Badge, { variant: Number(sec.awaiting_human_gate || 0) > 0 ? "warn" : "outline", children: `Sec: ${sec.sensitive_or_infra_open || 0} sensitive/infra abertos · ${sec.awaiting_human_gate || 0} aguardando gate` }),
              ],
            }),
          ],
        }),
      }),

      jsxs("div", {
        style: S.grid2,
        children: [
          jsx(KanbanDistributionChart, { dist: data.kanban_distribution }),
          jsx(DispatchHistoryChart, { history: data.history }),
        ],
      }),

      jsx(CardBox, {
        title: "Telemetria do Hub & VictoriaMetrics",
        subtitle: `${host_.cpu_cores || "—"} vCPU · load 1m ${fmtNum(host_.load_1m, "", 2)} · RAM ${fmtNum(host_.mem_used_gb)}/${fmtNum(host_.mem_total_gb)} GB · disco livre ${fmtNum(host_.disk_free_gb)} GB`,
        right: jsxs("div", {
          style: S.row,
          children: [
            jsx(StatusPill, { ok: Boolean(vm.available), warn: !vm.available, text: vm.available ? `VM online (${vm.targets_up || 0}/${vm.targets_total || 0})` : "VM indisponível" }),
            jsx(Badge, { variant: te.enabled ? "success" : "outline", children: `TokenEconomizer ${te.enabled ? "ativo" : "off"}` }),
          ],
        }),
        children: jsxs("div", {
          style: S.grid3,
          children: [
            jsxs("div", {
              style: S.subbox,
              children: [
                jsxs("div", { style: S.between, children: [jsx("span", { style: S.muted, children: "CPU Hub" }), jsx("span", { style: S.mono, children: fmtNum(host_.load_percent, "%") })] }),
                jsx(ProgressBar, { pct: host_.load_percent }),
              ],
            }),
            jsxs("div", {
              style: S.subbox,
              children: [
                jsxs("div", { style: S.between, children: [jsx("span", { style: S.muted, children: "Memória RAM Hub" }), jsx("span", { style: S.mono, children: fmtNum(host_.mem_used_percent, "%") })] }),
                jsx(ProgressBar, { pct: host_.mem_used_percent }),
              ],
            }),
            jsxs("div", {
              style: S.subbox,
              children: [
                jsxs("div", { style: S.between, children: [jsx("span", { style: S.muted, children: "Disco Hub" }), jsx("span", { style: S.mono, children: fmtNum(host_.disk_used_percent, "%") })] }),
                jsx(ProgressBar, { pct: host_.disk_used_percent }),
              ],
            }),
          ],
        }),
      }),
    ],
  });
}

// ---------------------------------------------------------------------------
// Main page (/factory)
// ---------------------------------------------------------------------------

function FactoryDesktopPage({ ctx }) {
  const qc = useQueryClient();
  const [tab, setTab] = useState("attention");
  const [boardSlug, setBoardSlug] = useState(null);
  const [confirmSpec, setConfirmSpec] = useState(null);
  const [inputSpec, setInputSpec] = useState(null);
  const [cardDetailTarget, setCardDetailTarget] = useState(null);
  // Set by Integrações ("Usar na migração"); only pre-selects the migration card.
  const [migrationSelection, setMigrationSelection] = useState(null);
  const [boardDlgOpen, setBoardDlgOpen] = useState(false);

  const overviewQ = useQuery({
    queryKey: [ctx.source, "overview", boardSlug || ""],
    queryFn: () => ctx.rest(boardSlug ? "/overview?board=" + encodeURIComponent(boardSlug) : "/overview"),
    refetchInterval: 15000,
    // Keep the header and selector on screen while the newly selected board loads.
    placeholderData: (prev) => prev,
  });

  const defaultBoardMut = useMutation({
    mutationFn: (slug) => ctx.rest("/workflows/boards/switch", { method: "POST", body: { slug } }),
    onSuccess: (_res, slug) => {
      host.notify({ kind: "success", message: `Board '${slug}' definido como default.` });
      invalidateAll();
    },
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  const tabPath = useMemo(() => {
    const boardQs = boardSlug ? `?board=${encodeURIComponent(boardSlug)}` : "";
    if (tab === "attention") return `/attention${boardQs}`;
    if (tab === "flow") return `/workflows${boardQs}`;
    if (tab === "delivery") return "/delivery";
    if (tab === "monitor") return "/monitor";
    if (tab === "agents") return "/agents";
    if (tab === "integrations") return "/integrations/github";
    return `/metrics${boardQs}`;
  }, [tab, boardSlug]);

  const tabQ = useQuery({
    // The integrations tab shares its cache entry with the migration catalog picker.
    queryKey: tab === "integrations" ? githubQueryKey(ctx) : [ctx.source, tab, boardSlug || ""],
    queryFn: () => ctx.rest(tabPath),
    refetchInterval: tab === "attention" || tab === "flow" ? 30000 : false,
  });

  useEffect(() => {
    if (tab === "flow" && tabQ.data && Array.isArray(tabQ.data.tasks)) {
      syncCardBadgeCache(tabQ.data.tasks, null, null);
    }
  }, [tab, tabQ.data]);

  function invalidateAll() {
    qc.invalidateQueries({ queryKey: [ctx.source] });
  }

  function selectRepoForMigration(repo) {
    setMigrationSelection({ fullName: repo.full_name });
    setTab("flow");
    host.notify({ kind: "success", message: `${repo.full_name} selecionado. Revise e inicie em “Migrar repositório externo”.` });
  }

  const ui = useMemo(
    () => ({
      askConfirm: (spec) => setConfirmSpec(spec),
      askInput: (spec) => setInputSpec(spec),
      openCard: (taskId, board) => setCardDetailTarget({ taskId, board }),
    }),
    [],
  );

  const ov = overviewQ.data;
  const dora = (ov && ov.metrics && ov.metrics.dora_sec) || {};
  const sbxOv = (ov && ov.sandboxes) || {};
  const budgetOv = (ov && ov.budgets) || {};
  const svcLinks = (ov && ov.service_links) || {};
  const defaultBoard = (ov && ov.current_board) || "default";
  const effectiveBoard = boardSlug || (ov && (ov.selected_board || ov.current_board)) || "default";
  const viewedBoard = (ov && (ov.selected_board || ov.current_board)) || "default";
  const boardOptions = ov && Array.isArray(ov.boards) && ov.boards.length ? ov.boards : [{ slug: defaultBoard }];

  const kpis = ov
    ? [
        ["Decisões pendentes", String(ov.decision_requests_count || 0), "spec · merge · produção · loops", Number(ov.decision_requests_count || 0) > 0 ? "warn" : "good"],
        ["Dispatcher", ov.dispatcher_active ? "ATIVO" : "PAUSADO", `workers ${ov.active_workers || 0}/${ov.max_in_progress || 3} · ${ov.sandbox_mode || "gvisor"}`, ov.dispatcher_active ? "good" : "warn"],
        ["Sandboxes gVisor", `${sbxOv.active_count != null ? sbxOv.active_count : (ov.active_workers || 0)}/${sbxOv.max_concurrent != null ? sbxOv.max_concurrent : (ov.max_in_progress || 3)}`, `${sbxOv.runtime || "runsc"} · ${sbxOv.available ? "online" : "offline"}`, sbxOv.available ? "good" : "warn"],
        ["Orçamentos", budgetOv.halted_count ? `${budgetOv.halted_count} parado(s)` : (budgetOv.warn_count ? `${budgetOv.warn_count} alerta(s)` : "Normal"), `${budgetOv.enabled ? "kill-switch ativo" : "desabilitado"}`, budgetOv.halted_count > 0 ? "bad" : budgetOv.warn_count > 0 ? "warn" : "good"],
        [`Board ${viewedBoard}`, `${ov.open_cards || 0} aberto(s)`, `${ov.running_cards || 0} exec · ${ov.blocked_cards || 0} bloq${viewedBoard === defaultBoard ? " (default)" : ""}`, Number(ov.blocked_cards || 0) > 0 ? "warn" : null],
        ["Zero-Touch & Drift", fmtNum(dora.zero_touch_execution_rate_pct, "%"), `${Number(ov.drifted_count || 0) === 0 ? "GitOps sync" : `${ov.drifted_count} drift(s)`} · ${ov.policy_digest || "—"}`, Number(ov.drifted_count || 0) > 0 ? "warn" : null],
      ]
    : [];

  const quickButtons = SERVICE_LINK_META.filter((m) => m.internalRoute || isSafeHttpUrl(svcLinks[m.key]));

  const d = tabQ.data;
  return jsx("div", {
    style: { height: "100%", overflowY: "auto" },
    children: jsxs("div", {
      style: S.page,
      children: [
        jsx(ConfirmDialog, {
          open: Boolean(confirmSpec),
          onClose: () => setConfirmSpec(null),
          onConfirm: () => (confirmSpec && confirmSpec.onConfirm ? confirmSpec.onConfirm() : undefined),
          title: (confirmSpec && confirmSpec.title) || "Confirmar ação",
          description: confirmSpec && confirmSpec.description,
          confirmLabel: (confirmSpec && confirmSpec.confirmLabel) || "Confirmar",
          cancelLabel: "Cancelar",
          destructive: Boolean(confirmSpec && confirmSpec.destructive),
          dismissOnConfirm: true,
        }),
        jsx(ActionInputDialog, { spec: inputSpec, onClose: () => setInputSpec(null) }),
        jsx(CardDetailDialog, { ctx, target: cardDetailTarget, onClose: () => setCardDetailTarget(null), ui, invalidate: invalidateAll }),
        jsx(CreateBoardDialog, {
          open: boardDlgOpen,
          onClose: () => setBoardDlgOpen(false),
          ctx,
          invalidate: invalidateAll,
          onCreated: (newSlug) => setBoardSlug(newSlug),
        }),

        jsxs("div", {
          style: S.between,
          children: [
            jsxs("div", {
              children: [
                jsx("h1", { style: { margin: 0, fontSize: "18px", fontWeight: 700 }, children: "AI Town Factory · Torre de Controle DevSecOps" }),
                jsx("div", { style: S.muted, children: "Decisões humanas, boards e sandboxes gVisor, Monitor → Plan, orçamentos e DORA+Sec" }),
              ],
            }),
            jsxs("div", {
              style: S.row,
              children: [
                ...quickButtons.map((btn) =>
                  jsx(
                    Button,
                    {
                      size: "xs",
                      variant: "outline",
                      onClick: () =>
                        btn.internalRoute ? host.navigate(btn.internalRoute) : openSafeExternal(ctx, svcLinks[btn.key]),
                      children: btn.label,
                    },
                    btn.key,
                  ),
                ),
                jsx(Button, { size: "sm", variant: "outline", disabled: tabQ.isFetching, onClick: invalidateAll, children: tabQ.isFetching ? "Atualizando..." : "Atualizar" }),
              ],
            }),
          ],
        }),

        // Global board scope: applies to every tab and to the KPI strip.
        ov
          ? jsxs("div", {
              style: S.row,
              children: [
                jsx("select", {
                  "aria-label": "Selecionar board",
                  style: S.select,
                  value: effectiveBoard,
                  onChange: (e) => setBoardSlug(e.target.value || null),
                  children: boardOptions.map((b) => jsx("option", { value: b.slug, children: `${b.slug}${b.slug === defaultBoard ? " (default)" : ""}` }, b.slug)),
                }),
                jsx(Badge, { variant: "outline", children: effectiveBoard === defaultBoard ? "Board default" : `Default: ${defaultBoard}` }),
                ov.current_board && effectiveBoard !== ov.current_board
                  ? jsx(Button, { size: "sm", variant: "outline", disabled: defaultBoardMut.isPending, onClick: () => defaultBoardMut.mutate(effectiveBoard), children: "Definir como default" })
                  : null,
                jsx(Button, { size: "sm", variant: "outline", onClick: () => setBoardDlgOpen(true), children: "+ Board" }),
              ],
            })
          : boardSlug && overviewQ.isError
            ? jsx(Button, { size: "sm", variant: "outline", onClick: () => setBoardSlug(null), children: "Voltar ao board default" })
            : null,

        tabQ.isError && tab !== "integrations"
          ? jsx("div", { style: S.bannerErr, children: `Erro ao consultar backend (/api/plugins/${PLUGIN_ID}${tabPath}): ${parseError(tabQ.error)}` })
          : null,

        kpis.length ? jsx("div", { style: S.kpiGrid, children: kpis.map(([t, v, s, tone]) => jsx(Kpi, { title: t, value: v, sub: s, tone }, t)) }) : null,

        jsx("div", {
          style: { ...S.row, borderBottom: "1px solid var(--ui-stroke-tertiary)", paddingBottom: "8px" },
          children: TABS.map((t) => {
            const countTag =
              t.id === "attention" && ov && Number(ov.decision_requests_count || 0) > 0
                ? ` (${ov.decision_requests_count})`
                : t.id === "agents" && budgetOv && Number(budgetOv.halted_count || 0) > 0
                  ? ` (${budgetOv.halted_count})`
                  : "";
            return jsx(
              Button,
              { size: "sm", variant: tab === t.id ? "default" : "outline", onClick: () => setTab(t.id), children: `${t.label}${countTag}` },
              t.id,
            );
          }),
        }),

        // Monitor and Integrações render their own loading/error states so recovery stays reachable.
        tab === "monitor"
          ? jsx(MonitorView, { ctx, query: tabQ, invalidate: invalidateAll })
          : tab === "integrations"
          ? jsx(IntegrationsView, { ctx, query: tabQ, onUseRepo: selectRepoForMigration })
          : tabQ.isLoading
          ? jsx("div", { style: S.muted, children: "Carregando..." })
          : !d
            ? jsx("div", { style: S.muted, children: "Sem dados disponíveis. Clique em Atualizar." })
            : tab === "attention"
              ? jsx(AttentionView, { ctx, data: d, invalidate: invalidateAll, ui })
              : tab === "flow"
                ? jsx(FlowView, {
                    ctx,
                    data: d,
                    invalidate: invalidateAll,
                    ui,
                    migrationSelection,
                    onMigrationSelectionApplied: () => setMigrationSelection(null),
                  })
                : tab === "delivery"
                  ? jsx(DeliveryView, { ctx, data: d })
                  : tab === "agents"
                    ? jsx(AgentsView, { ctx, data: d, boardSlug, ui, invalidate: invalidateAll })
                    : jsx(MetricsView, { ctx, data: d }),
      ],
    }),
  });
}

// ---------------------------------------------------------------------------
// Plugin entry point
// ---------------------------------------------------------------------------

export default {
  id: PLUGIN_ID,
  name: "AI Town Factory Control Tower",
  defaultEnabled: true,
  register(ctx) {
    ctx.registerMany([
      {
        id: "page",
        area: ROUTES_AREA,
        order: 40,
        data: { path: "/factory" },
        render: () => jsx(FactoryDesktopPage, { ctx }),
      },
      {
        id: "nav",
        area: SIDEBAR_NAV_AREA,
        order: 45,
        data: { path: "/factory", label: "Factory", codicon: "circuit-board" },
      },
      {
        id: "statusbar",
        area: STATUSBAR_AREAS.right,
        order: 120,
        render: () => jsx(FactoryStatusChip, { ctx }),
      },
      {
        id: "kanban-badges",
        area: KANBAN_CARD_AREAS.badges,
        data: { decorate: decorateKanbanCard },
      },
      {
        id: "palette-open",
        area: PALETTE_AREA,
        data: {
          id: "riseon-factory.open",
          label: "Factory: Abrir Torre de Controle",
          keywords: ["factory", "riseon", "devsecops", "dora", "decisoes"],
          run: () => host.navigate("/factory"),
        },
      },
      {
        id: "palette-dispatch",
        area: PALETTE_AREA,
        data: {
          id: "riseon-factory.dispatch",
          label: "Factory: Executar Dispatch Kanban",
          keywords: ["factory", "dispatch", "kanban"],
          run: () => {
            ctx
              .rest("/workflows/dispatch", { method: "POST", body: { dry_run: false } })
              .then(() => host.notify({ kind: "success", message: "Dispatch Kanban executado." }))
              .catch((err) => host.notifyError(err, "Falha ao executar dispatch Kanban"));
          },
        },
      },
      {
        id: "palette-monitor",
        area: PALETTE_AREA,
        data: {
          id: "riseon-factory.monitor",
          label: "Factory: Executar Triagem Monitor -> Plan",
          keywords: ["factory", "monitor", "plan", "triagem"],
          run: () => {
            ctx
              .rest("/monitor/run", { method: "POST", body: { dry_run: false } })
              .then(() => host.notify({ kind: "success", message: "Triagem Monitor -> Plan executada." }))
              .catch((err) => host.notifyError(err, "Falha ao executar Monitor -> Plan"));
          },
        },
      },
    ]);
  },
};
