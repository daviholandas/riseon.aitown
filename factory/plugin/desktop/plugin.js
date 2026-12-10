/**
 * AI Town Factory — DevSecOps Control Tower (Hermes Desktop plugin, plain ESM, no JSX).
 *
 * Four views over the `/api/plugins/aitown-governance/*` backend (plugin_api.py):
 *   1. Atenção & Decisões         — human decisions only (spec/merge/production, loop caps, defects)
 *   2. Fluxo DevSecOps & Loops    — launch tracks, Plan -> Operate stages, goal_mode, Meso-Loop x/3
 *   3. Entrega & Runtime          — Argo CD `staging` vs `production`, CI on the exact head SHA, policy & drift
 *   4. Métricas DORA+Sec & Saúde  — DORA+Sec, profile health, probes, workspaces/toolchains summary
 *
 * The Kanban board itself stays in Hermes's native Kanban view (no duplicated board here).
 * Uses only @hermes/plugin-sdk, react and react/jsx-runtime, with semantic var(--ui-*) theme
 * variables (no hardcoded hex/rgb colors).
 */
import { Fragment, jsx, jsxs } from "react/jsx-runtime";
import { useMemo, useState } from "react";
import {
  Badge,
  Button,
  Checkbox,
  Input,
  PALETTE_AREA,
  ROUTES_AREA,
  SIDEBAR_NAV_AREA,
  STATUSBAR_AREAS,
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
  { id: "flow", label: "Fluxo DevSecOps & Loops" },
  { id: "delivery", label: "Entrega & Runtime" },
  { id: "metrics", label: "Métricas DORA+Sec & Saúde" },
];

const TRACKS = [
  { id: "routine-fix", label: "Routine fix", hint: "bump/CVE/correção pequena · risco routine" },
  { id: "feature-slice", label: "Feature slice", hint: "fatia vertical com .spec/ · risco feature" },
  { id: "architecture-initiative", label: "Architecture initiative", hint: "mudança sensível com spec aprovada" },
  { id: "repo-onboarding", label: "Repo onboarding", hint: "mise.toml + Makefile + AGENTS.md + CI (Draft PR, human merge)" },
];

const STAGES = [
  { id: "plan", label: "Plan" },
  { id: "code", label: "Code" },
  { id: "build", label: "Build" },
  { id: "test", label: "Test" },
  { id: "release", label: "Release" },
  { id: "deploy", label: "Deploy" },
  { id: "operate", label: "Operate" },
];

const DECISION_KINDS = {
  merge_approval: { label: "Aprovar merge", variant: "default" },
  spec_approval: { label: "Aprovar spec/plano", variant: "default" },
  monitor_triage: { label: "Triagem Monitor", variant: "warn" },
  loop_escalation: { label: "Loop no limite", variant: "warn" },
  factory_defect: { label: "Defeito factory", variant: "destructive" },
  blocked: { label: "Bloqueio", variant: "outline" },
};

const RISKS = ["routine", "feature", "sensitive", "infra"];

function tint(colorVar, pct) {
  return `color-mix(in srgb, ${colorVar} ${pct}%, transparent)`;
}

const S = {
  page: {
    padding: "16px 20px 32px",
    maxWidth: "1180px",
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
  kpiGrid: { display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(170px, 1fr))", gap: "10px" },
  telemetryGrid: { display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(200px, 1fr))", gap: "10px" },
  tcGrid: { display: "grid", gridTemplateColumns: "repeat(2, minmax(0, 1fr))", gap: "8px" },
  barTrack: {
    width: "100%",
    height: "6px",
    borderRadius: "999px",
    background: "var(--ui-bg-tertiary)",
    overflow: "hidden",
    display: "flex",
  },
  tcCard: {
    background: "var(--ui-bg-tertiary)",
    border: "1px solid var(--ui-stroke-tertiary)",
    borderRadius: "6px",
    padding: "8px 10px",
    color: "var(--ui-text-primary)",
    textAlign: "left",
    cursor: "pointer",
    display: "flex",
    flexDirection: "column",
    gap: "6px",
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
    maxHeight: "260px",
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

function ConfigLink({ ctx, data, name, children }) {
  const url = data?.config_pr_links?.[name];
  const prefix = "https://github.com/daviholandas/riseon.aitown/edit/main/factory/";
  return typeof url === "string" && url.startsWith(prefix)
    ? jsxs("span", { children: [
        jsx("a", { href: url, onClick: async (event) => {
          event.preventDefault();
          try {
            const opened = await ctx.os.openExternal(url);
            if (opened === false) throw new Error("O sistema recusou a abertura do link.");
          } catch (err) {
            host.notifyError(err, "Não foi possível abrir o link de configuração.");
          }
        }, style: { color: "var(--ui-accent)" }, children }),
        jsx("span", { style: S.muted, children: " · No GitHub, use Propose changes e Create pull request; a alteração não é aplicada automaticamente." }),
      ] })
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

function fmtAge(hours) {
  if (hours == null || Number.isNaN(Number(hours))) return "—";
  const h = Number(hours);
  if (h < 1) return `${Math.round(h * 60)} min`;
  if (h < 48) return `${h.toFixed(1)} h`;
  return `${(h / 24).toFixed(1)} d`;
}

function shortSha(sha) {
  return sha ? String(sha).slice(0, 12) : "—";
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

function useCardActions(ctx, invalidate) {
  const mut = useMutation({
    mutationFn: ({ path, method, body }) => ctx.rest(path, { method: method || "POST", body }),
    onError: (err) => host.notifyError(err, parseError(err)),
  });
  function act(taskId, action, board, note, extra) {
    mut.mutate(
      {
        path: "/workflows/cards/action",
        body: { task_id: taskId, action, board: board || null, note: note || null, ...(extra || {}) },
      },
      {
        onSuccess: (res) => {
          const prom = Number((res && res.promoted_dependents) || 0);
          const unlinked = Array.isArray(res && res.unlinked_parents) ? res.unlinked_parents.length : 0;
          const parts = [`Ação '${action}' aplicada (${taskId})`];
          if (unlinked > 0) parts.push(`${unlinked} dependência(s) desvinculada(s)`);
          if (prom > 0) parts.push(`${prom} dependente(s) liberado(s)`);
          host.notify({ kind: "success", message: `${parts.join(" · ")}.` });
          invalidate();
        },
      },
    );
  }
  function specify(taskId, board, assignee) {
    mut.mutate(
      {
        path: "/workflows/cards/specify",
        body: { task_id: taskId, board: board || null, assignee: assignee || null },
      },
      {
        onSuccess: (res) => {
          if (res && res.ok === false) {
            host.notifyError(new Error(res.reason || "Falha ao especificar cartão"), res.reason || "Não foi possível especificar o cartão");
            return;
          }
          const titleMsg = res && res.new_title ? ` (${res.new_title})` : "";
          host.notify({ kind: "success", message: `Especificação IA gerada para ${taskId}${titleMsg}.` });
          invalidate();
        },
      },
    );
  }
  function batch(taskIds, action, board, note) {
    mut.mutate(
      { path: "/workflows/cards/batch-action", body: { task_ids: taskIds, action, board: board || null, note: note || null } },
      {
        onSuccess: (res) => {
          host.notify({ kind: "success", message: `Lote '${action}': ${res.succeeded}/${res.requested} aplicado(s).` });
          invalidate();
        },
      },
    );
  }
  function call(path, body, okMessage) {
    mut.mutate(
      { path, body },
      {
        onSuccess: () => {
          host.notify({ kind: "success", message: okMessage });
          invalidate();
        },
      },
    );
  }
  function reassign(taskId, currentAssignee, board) {
    const picked = askNote(`Novo responsável para ${taskId} (engineer, reviewer ou architect-lead):`);
    if (picked === null) return;
    const clean = String(picked || "").trim() || (currentAssignee === "engineer" ? "reviewer" : "engineer");
    act(taskId, "reassign", board, null, { assignee: clean });
  }
  function archive(taskId, title, board) {
    const ok = typeof window === "undefined" || window.confirm(`Arquivar o cartão ${taskId} (${title || ""})?`);
    if (!ok) return;
    act(taskId, "archive", board, "Arquivado via Torre de Controle");
  }
  function promoteUnlink(taskId, blockingParents, board, assignee) {
    const ids = (blockingParents || []).map((p) => `${p.id} (${p.status})`).join(", ");
    const ok = typeof window === "undefined" || window.confirm(`Desvincular dependência(s) [${ids}] e promover ${taskId} para READY?`);
    if (!ok) return;
    act(taskId, "promote", board, null, {
      assignee: assignee === "engineer" || assignee === "reviewer" ? assignee : "engineer",
      unlink_parents: true,
      auto_dispatch: true,
    });
  }
  return { act, specify, reassign, archive, promoteUnlink, batch, call, busy: mut.isPending };
}

function askNote(message) {
  if (typeof window === "undefined") return "";
  return window.prompt(message, "");
}

// ---------------------------------------------------------------------------
// Statusbar compact chip
// ---------------------------------------------------------------------------

function FactoryStatusChip({ ctx }) {
  const { data, isError } = useQuery({
    queryKey: [ctx.source, "overview"],
    queryFn: () => ctx.rest("/overview"),
    refetchInterval: 15000,
    retry: 1,
  });
  const active = Boolean(data && data.dispatcher_active);
  const decisions = Number((data && data.decision_requests_count) || 0);
  const drifted = Number((data && data.drifted_count) || 0);
  const tone = isError || !data ? "muted" : decisions > 0 ? "warn" : !active || drifted > 0 ? "warn" : "good";
  const label = data
    ? `Factory ${active ? "ON" : "OFF"} ${data.active_workers || 0}/${data.max_in_progress || 3}${decisions > 0 ? ` · ⚖${decisions}` : ""}${drifted > 0 ? ` · Δ${drifted}` : ""}`
    : "Factory";
  return jsxs("button", {
    type: "button",
    style: S.chipBtn,
    title: data
      ? `Board: ${data.current_board} | Decisões: ${decisions} | Lead: ${data.lead_model} | Sandbox: ${data.sandbox_mode} | Policy: ${data.policy_digest}`
      : "Abrir AI Town Factory Control Tower",
    onClick: () => host.navigate("/factory"),
    children: [jsx(StatusDot, { tone }), jsx("span", { style: S.mono, children: label })],
  });
}

// ---------------------------------------------------------------------------
// View 1: Atenção & Decisões
// ---------------------------------------------------------------------------

function AttentionView({ ctx, data, invalidate }) {
  const needs = Array.isArray(data.needs_you) ? data.needs_you : [];
  const parked = Array.isArray(data.parked_queue) ? data.parked_queue : [];
  const defects = Array.isArray(data.factory_defects) ? data.factory_defects : [];
  const lh = data.line_health || {};
  const [selected, setSelected] = useState({});
  const actions = useCardActions(ctx, invalidate);

  const selectedIds = needs.filter((n) => selected[`${n.board}:${n.task_id}`]).map((n) => n.task_id);
  const selectedBoard = (needs.find((n) => selected[`${n.board}:${n.task_id}`]) || {}).board || data.board || null;

  function runRecommended(n) {
    const rec = n.recommendation || {};
    const board = n.board || data.board || null;
    if (n.factory_defect && rec.action === "approve_gate") {
      const ok = typeof window === "undefined" || window.confirm(`Concluir o defeito ${n.task_id}? Confirme que a causa foi corrigida outside-in.`);
      if (!ok) return;
      return actions.act(n.task_id, "approve_gate", "factory", "Defeito reverificado e concluído via Torre de Controle");
    }
    if (rec.action === "request_changes") return requestChanges(n);
    return actions.act(n.task_id, rec.action, board);
  }

  function requestChanges(n) {
    const note = askNote(`Ajustes solicitados em ${n.task_id} (motivo):`);
    if (note === null || !String(note || "").trim()) return;
    actions.act(n.task_id, "request_changes", n.board || data.board, String(note).trim());
  }

  function decideAndResume(n) {
    const note = askNote(`Decisão para retomar ${n.task_id} (registrada no cartão):`);
    if (note === null) return;
    actions.act(n.task_id, "unblock", n.board || data.board, String(note || "").trim() || null);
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
                                  jsx("span", { style: { fontSize: "13px", fontWeight: 600 }, children: n.title || n.task_id }),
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
                              n.decision_kind === "loop_escalation"
                                ? jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => decideAndResume(n), children: "Decidir & retomar" })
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
                                ? jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => actions.act(n.task_id, "unblock", n.board), children: "Destravar" })
                                : null,
                              n.status === "review"
                                ? jsx(Button, { size: "sm", variant: "outline", disabled: actions.busy, onClick: () => requestChanges(n), children: "Solicitar ajustes" })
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
                            jsx("span", { style: { fontSize: "13px", fontWeight: 600 }, children: item.title || item.task_id }),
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
        subtitle: "Board factory · operator-owned defects first (credentials/permissions), then affected cards",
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
                              jsx("td", { style: S.td, children: jsx("div", { style: { fontWeight: 600 }, children: d.title || d.task_id }) }),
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
                                  onClick: () => runRecommended({ ...d, factory_defect: true, recommendation: { action: "approve_gate" } }),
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
// View 2: Fluxo DevSecOps & Loops
// ---------------------------------------------------------------------------

function LaunchTrack({ ctx, data, invalidate }) {
  const templates = Array.isArray(data.templates) ? data.templates : [];
  const repos = Array.isArray(data.tracked_repos) ? data.tracked_repos : [];
  const available = TRACKS.filter((t) => templates.some((tpl) => tpl.id === t.id));
  const [track, setTrack] = useState("");
  const [repo, setRepo] = useState("");
  const [summary, setSummary] = useState("");
  const [desc, setDesc] = useState("");
  const [autoDispatch, setAutoDispatch] = useState(true);
  const chosen = track || (available[0] && available[0].id) || "";
  const tpl = templates.find((t) => t.id === chosen) || {};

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
        jsxs("div", {
          style: S.grid2,
          children: [
            jsxs("div", {
              children: [
                jsx("label", { style: S.label, children: "Repositório (owner/repo)" }),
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
              disabled: launch.isPending || !chosen || !summary.trim(),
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

const AUX_PROVIDERS = ["openai-codex", "kilocode", "nous", "anthropic", "openrouter"];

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
    provider: "openai-codex",
    model: "gpt-5.6-luna",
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
        provider: form.provider || "openai-codex",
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
        provider: "kilocode",
        model: "qwen/qwen3.8-flash",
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
              ? jsx("div", { style: { ...S.muted, ...S.mono }, children: `Credenciais detectadas: ${availableProviders.join(", ")}` })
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
                  value: form.provider || "openai-codex",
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
                  placeholder: form.provider === "auto" ? "auto (opcional)" : "gpt-5.6-luna",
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
                            placeholder: "qwen/qwen3.8-flash",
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
                          provider: defaultEntry.provider || "openai-codex",
                          model: defaultEntry.model || "gpt-5.6-luna",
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

function FlowView({ ctx, data, boardSlug, onBoardSelect, invalidate }) {
  const disp = data.dispatcher || {};
  const boards = Array.isArray(data.boards) ? data.boards : [];
  const loops = data.devsecops || {};
  const tasks = (Array.isArray(data.tasks) ? data.tasks : []).filter((t) => t.status !== "done" && t.status !== "archived");
  const workers = Array.isArray(data.active_workers) ? data.active_workers : [];
  const [restartRequired, setRestartRequired] = useState(false);
  const actions = useCardActions(ctx, invalidate);
  const targetBoard = data.selected_board || null;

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
      jsx(CardBox, {
        title: "Dispatcher & board",
        subtitle: `Perfis: ${(disp.dispatch_profiles || []).join(", ") || "—"} · workers ${workers.length}/${disp.max_in_progress || 3} · sandbox ${data.sandbox_mode || "—"}`,
        right: jsxs("div", {
          style: S.row,
          children: [
            jsx("select", {
              style: S.select,
              value: boardSlug || data.selected_board || "",
              onChange: (e) => onBoardSelect(e.target.value || null),
              children: boards.map((b) => jsx("option", { value: b.slug, children: `${b.slug}${b.slug === data.current_board ? " (ativo)" : ""}` }, b.slug)),
            }),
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
            jsx("div", { style: S.muted, children: "O quadro Kanban completo continua na visão nativa de Kanban do Hermes." }),
          ],
        }),
      }),

      jsx(LaunchTrack, { ctx, data, invalidate }),

      jsx(CardBox, {
        title: `Cartões ativos (${tasks.length})`,
        subtitle: "Estágio DevSecOps, goal_mode e Meso-Loop (CI-fix x/3, review y/3)",
        children:
          tasks.length === 0
            ? jsx("div", { style: S.muted, children: "Nenhum cartão ativo neste board." })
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
                      children: tasks.map((t) => {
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
                                  jsx("div", { style: { fontWeight: 600 }, children: t.title || t.id }),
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
                                              onClick: () => {
                                                const note = askNote(`Nota de desbloqueio para ${t.id} (opcional):`);
                                                if (note === null) return;
                                                actions.act(t.id, "unblock", targetBoard, String(note || "").trim() || null);
                                              },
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
                                              onClick: () => {
                                                const note = askNote(`Ajustes solicitados em ${t.id} (motivo):`);
                                                if (note === null || !String(note || "").trim()) return;
                                                actions.act(t.id, "request_changes", targetBoard, String(note).trim());
                                              },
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
      }),

      jsx(AuxiliaryModelsCard, { ctx, auxiliary: data.auxiliary, invalidate }),
    ],
  });
}

// ---------------------------------------------------------------------------
// View 3: Entrega & Runtime (staging / production)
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
      (data.argocd || {}).error ? jsx("div", { style: S.bannerWarn, children: `Argo CD: ${data.argocd.error}` }) : null,
      jsx("div", {
        style: S.grid2,
        children: [
          jsx(EnvironmentColumn, { env: "staging", info: envs.staging }, "staging"),
          jsx(EnvironmentColumn, { env: "production", info: envs.production }, "production"),
        ],
      }),
      ((envs.platform || {}).applications || []).length ? jsx(EnvironmentColumn, { env: "platform", info: envs.platform }) : null,

      jsx(CardBox, {
        title: "CI no head SHA exato",
        subtitle: "Evidência de integração = checks do GitHub Actions no SHA do PR/branch (nunca Docker local)",
        children: jsxs("div", {
          style: S.stack,
          children: [
            jsxs("div", {
              style: S.row,
              children: [
                jsx(Input, { value: repo, placeholder: repos[0] || "owner/repo", onChange: (e) => setRepo(e.target.value), style: { maxWidth: "280px" } }),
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
            jsx(Textarea, { rows: 3, value: paths, placeholder: ".github/workflows/ci.yml\nsrc/api/health.py", onChange: (e) => setPaths(e.target.value) }),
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
// View 4: Métricas DORA+Sec & Saúde
// ---------------------------------------------------------------------------

function MetricsView({ ctx, data, invalidate }) {
  const dora = data.dora_sec || {};
  const ciLoops = dora.ci_fix_loops || {};
  const rvLoops = dora.review_loops || {};
  const sec = dora.security || {};
  const host_ = data.host || {};
  const vm = data.victoriametrics || {};
  const [probes, setProbes] = useState(null);

  const agentsQ = useQuery({ queryKey: [ctx.source, "agents"], queryFn: () => ctx.rest("/agents") });
  const wsQ = useQuery({ queryKey: [ctx.source, "workspaces"], queryFn: () => ctx.rest("/workspaces") });
  const profiles = ((agentsQ.data || {}).profiles || []);
  const ws = wsQ.data || {};

  const probeMut = useMutation({
    mutationFn: () => ctx.rest("/agents/probe", { method: "POST" }),
    onSuccess: (res) => {
      setProbes(res);
      invalidate();
    },
    onError: (err) => host.notifyError(err, parseError(err)),
  });

  const tiles = [
    ["Zero-Touch Execution", fmtNum(dora.zero_touch_execution_rate_pct, "%"), `${dora.delivered_cards || 0} entregues sem intervenção humana`, Number(dora.zero_touch_execution_rate_pct) >= 80 ? "good" : dora.zero_touch_execution_rate_pct == null ? null : "warn"],
    ["Loop Convergence", fmtNum(dora.loop_convergence_rate_pct, "%"), "loops CI-fix/review que convergiram", Number(dora.loop_convergence_rate_pct) >= 80 ? "good" : dora.loop_convergence_rate_pct == null ? null : "warn"],
    ["Lead Time (mediana)", fmtAge(dora.lead_time_hours_median), "criação → entrega", null],
    ["Deployment Frequency", `${fmtNum(dora.deployment_frequency_per_week)}/sem`, "merges entregues (proxy)", null],
    ["Change Failure Rate", fmtNum(dora.change_failure_rate_pct, "%"), "reabertos após entrega", Number(dora.change_failure_rate_pct) > 15 ? "bad" : null],
    ["MTTR (mediana)", fmtAge(dora.mttr_hours_median), "bloqueio → destravado", null],
  ];
  const probeRows = Object.entries((probes && probes.probes) || {});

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

      jsx(CardBox, {
        title: "Perfis",
        subtitle: "architect-lead (decide/planeja) · engineer (implementa) · reviewer (revisa)",
        children: agentsQ.isLoading
          ? jsx("div", { style: S.muted, children: "Carregando perfis..." })
          : jsx("div", {
              style: S.grid3,
              children: profiles.map((p) => {
                const env = p.env_readiness || {};
                const missing = Object.entries(env).filter(([, ok]) => !ok).map(([k]) => k);
                return jsxs(
                  "div",
                  {
                    style: S.subbox,
                    children: [
                      jsxs("div", { style: S.between, children: [jsx("span", { style: { fontWeight: 600 }, children: p.name }), jsx(StatusPill, { ok: p.exists && missing.length === 0, warn: p.exists, text: !p.exists ? "ausente" : missing.length ? `${missing.length} env faltando` : "pronto" })] }),
                      jsx("div", { style: { ...S.muted, ...S.mono }, children: `${(p.model || {}).provider || "—"}/${(p.model || {}).default || "—"}` }),
                      jsx("div", { style: S.muted, children: `terminal ${((p.terminal || {}).backend) || "—"} · memória ${p.memory_provider || "—"}` }),
                      missing.length ? jsx("div", { style: { ...S.muted, ...S.mono }, children: `faltando: ${missing.join(", ")}` }) : null,
                    ],
                  },
                  p.name,
                );
              }),
            }),
      }),

      jsx(CardBox, {
        title: "Probes & host",
        subtitle: `VictoriaMetrics ${vm.available ? `online · targets ${vm.targets_up}/${vm.targets_total}` : vm.error || "indisponível"} · CPU ${fmtNum(host_.load_percent, "%")} · RAM ${fmtNum(host_.mem_used_percent, "%")} · disco ${fmtNum(host_.disk_used_percent, "%")}`,
        right: jsx(Button, { size: "sm", variant: "outline", disabled: probeMut.isPending, onClick: () => probeMut.mutate(), children: probeMut.isPending ? "Testando..." : "Rodar probes" }),
        children:
          probeRows.length === 0
            ? jsx("div", { style: S.muted, children: "Rode os probes para checar sandbox gVisor, memória Holographic, VictoriaMetrics, Forge e K3s." })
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
      }),

      jsx(CardBox, {
        title: "Workspaces & toolchains",
        subtitle: `${(ws.workspaces || []).length} workspace(s) · ${(ws.mise_tools_grouped || []).length} toolchain(s) mise · executor ${((ws.executor_capabilities || {}).all_ready) ? "pronto" : "com pendências"}`,
        children: jsxs("div", {
          style: S.row,
          children: [
            jsx("span", { style: { ...S.muted, ...S.mono }, children: `workspaces: ${fmtNum((ws.workspaces_disk || {}).used_percent, "%")} usado` }),
            jsx("span", { style: { ...S.muted, ...S.mono }, children: `toolchains: ${fmtNum((ws.toolchains_disk || {}).used_percent, "%")} usado` }),
            ...(ws.mise_tools_grouped || []).slice(0, 8).map((t) => jsx(Badge, { variant: "outline", children: `${t.tool}@${t.active_version || "—"}` }, t.tool)),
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

  const overviewQ = useQuery({
    queryKey: [ctx.source, "overview"],
    queryFn: () => ctx.rest("/overview"),
    refetchInterval: 15000,
  });

  const tabPath = useMemo(() => {
    const boardQs = boardSlug ? `?board=${encodeURIComponent(boardSlug)}` : "";
    if (tab === "attention") return `/attention${boardQs}`;
    if (tab === "flow") return `/workflows${boardQs}`;
    if (tab === "delivery") return "/delivery";
    return "/metrics";
  }, [tab, boardSlug]);

  const tabQ = useQuery({
    queryKey: [ctx.source, tab, boardSlug || ""],
    queryFn: () => ctx.rest(tabPath),
    refetchInterval: tab === "attention" || tab === "flow" ? 30000 : false,
  });

  function invalidateAll() {
    qc.invalidateQueries({ queryKey: [ctx.source] });
  }

  const ov = overviewQ.data;
  const dora = (ov && ov.metrics && ov.metrics.dora_sec) || {};
  const kpis = ov
    ? [
        ["Decisões pendentes", String(ov.decision_requests_count || 0), "spec · merge · produção · loops"],
        ["Dispatcher", ov.dispatcher_active ? "ATIVO" : "PAUSADO", `workers ${ov.active_workers || 0}/${ov.max_in_progress || 3} · ${ov.sandbox_mode}`],
        [`Board ${ov.current_board || "default"}`, `${ov.open_cards || 0} aberto(s)`, `${ov.running_cards || 0} exec · ${ov.blocked_cards || 0} bloq`],
        ["Zero-Touch", fmtNum(dora.zero_touch_execution_rate_pct, "%"), `convergência ${fmtNum(dora.loop_convergence_rate_pct, "%")}`],
        ["Drift GitOps", Number(ov.drifted_count || 0) === 0 ? "Sincronizado" : `${ov.drifted_count} drift(s)`, `policy ${ov.policy_digest}`],
      ]
    : [];

  const d = tabQ.data;
  return jsx("div", {
    style: { height: "100%", overflowY: "auto" },
    children: jsxs("div", {
      style: S.page,
      children: [
        jsxs("div", {
          style: S.between,
          children: [
            jsxs("div", {
              children: [
                jsx("h1", { style: { margin: 0, fontSize: "18px", fontWeight: 700 }, children: "AI Town Factory · Torre de Controle DevSecOps" }),
                jsx("div", { style: S.muted, children: "Decisões humanas, fluxo e loops, entrega staging/production e métricas DORA+Sec" }),
              ],
            }),
            jsx(Button, { size: "sm", variant: "outline", disabled: tabQ.isFetching, onClick: invalidateAll, children: tabQ.isFetching ? "Atualizando..." : "Atualizar" }),
          ],
        }),

        tabQ.isError
          ? jsx("div", { style: S.bannerErr, children: `Erro ao consultar backend (/api/plugins/${PLUGIN_ID}${tabPath}): ${parseError(tabQ.error)}` })
          : null,

        kpis.length ? jsx("div", { style: S.kpiGrid, children: kpis.map(([t, v, s]) => jsx(Kpi, { title: t, value: v, sub: s }, t)) }) : null,

        jsx("div", {
          style: { ...S.row, borderBottom: "1px solid var(--ui-stroke-tertiary)", paddingBottom: "8px" },
          children: TABS.map((t) => jsx(Button, { size: "sm", variant: tab === t.id ? "default" : "outline", onClick: () => setTab(t.id), children: t.label }, t.id)),
        }),

        tabQ.isLoading
          ? jsx("div", { style: S.muted, children: "Carregando..." })
          : !d
            ? jsx("div", { style: S.muted, children: "Sem dados disponíveis. Clique em Atualizar." })
            : tab === "attention"
              ? jsx(AttentionView, { ctx, data: d, invalidate: invalidateAll })
              : tab === "flow"
                ? jsx(FlowView, { ctx, data: d, boardSlug, onBoardSelect: setBoardSlug, invalidate: invalidateAll })
                : tab === "delivery"
                  ? jsx(DeliveryView, { ctx, data: d })
                  : jsx(MetricsView, { ctx, data: d, invalidate: invalidateAll }),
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
    ]);
  },
};
