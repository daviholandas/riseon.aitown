"""Unit and Node ESM render tests for the Entrega 2 Control Panel v2 UI (`desktop/plugin.js`)."""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
from datetime import datetime, timedelta, timezone
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
PLUGIN_JS = REPO / "plugin" / "desktop" / "plugin.js"

OFFICIAL_BADGE_TONES = {
    "neutral",
    "red",
    "orange",
    "yellow",
    "lime",
    "green",
    "mint",
    "cyan",
    "sky",
    "blue",
    "violet",
    "magenta",
    "pink",
}

_STATEFUL_RENDER_SCRIPT = r"""
import fs from "fs";
const src = fs.readFileSync(process.env.PLUGIN_PATH, "utf8");
const fixtures = JSON.parse(process.env.FIXTURES);
globalThis.__FIX__ = fixtures;
globalThis.__INIT_STATE_HOOK__ = JSON.parse(process.env.INIT_STATES || "[]");
globalThis.__OPENS__ = [];

let stateCursor = 0;
const stateOverrides = globalThis.__INIT_STATE_HOOK__;

const stubCode = `
export const Fragment = Symbol("Fragment");
export const jsx = (type, props) => ({ type, props });
export const jsxs = (type, props) => ({ type, props });
export const useEffect = (fn) => { try { fn(); } catch {} };
export const useMemo = (fn) => fn();
let __idx = 0;
const __overrides = ${JSON.stringify(JSON.parse(process.env.INIT_STATES || "{}"))};
export const useState = (init) => {
  const key = __overrides[init];
  if (key !== undefined) return [key, () => {}];
  return [typeof init === "function" ? init() : init, () => {}];
};
export const Badge = "Badge";
export const Button = "Button";
export const Checkbox = "Checkbox";
export const ConfirmDialog = "ConfirmDialog";
export const Dialog = "Dialog";
export const DialogContent = "DialogContent";
export const DialogDescription = "DialogDescription";
export const DialogFooter = "DialogFooter";
export const DialogHeader = "DialogHeader";
export const DialogTitle = "DialogTitle";
export const Input = "Input";
export const SearchField = "SearchField";
export const Textarea = "Textarea";
export const StatusDot = "StatusDot";
export const KANBAN_CARD_AREAS = { badges: "kanban.card.badges" };
export const PALETTE_AREA = "palette";
export const ROUTES_AREA = "routes";
export const SIDEBAR_NAV_AREA = "sidebar";
export const STATUSBAR_AREAS = { left: "sb.left", right: "sb.right" };
export const host = { navigate: () => {}, notify: () => {}, notifyError: () => {} };
export const useMutation = () => ({ mutate: () => {}, mutateAsync: () => Promise.resolve({}), isPending: false });
export const useQuery = ({ queryKey }) => ({
  data: globalThis.__FIX__[queryKey[1]],
  isLoading: false,
  isError: false,
  isFetching: false,
  refetch: () => {},
});
export const useQueryClient = () => ({ invalidateQueries: () => {} });
export default {};
`;
const stubUrl = "data:text/javascript;base64," + Buffer.from(stubCode).toString("base64");
const rewritten = src
  .replace('"react/jsx-runtime"', JSON.stringify(stubUrl))
  .replace('"react"', JSON.stringify(stubUrl))
  .replace('"@hermes/plugin-sdk"', JSON.stringify(stubUrl));
const mod = await import("data:text/javascript;base64," + Buffer.from(rewritten).toString("base64"));

if (fixtures._syncBadgeTasks) {
  mod.__syncBadgeCacheForTest(
    fixtures._syncBadgeTasks,
    fixtures._syncHaltedCards || null,
    fixtures._syncBudgetCards || null,
  );
}

const regs = [];
mod.default.register({
  source: "plugin:aitown-governance",
  registerMany: (arr) => regs.push(...arr),
  rest: () => Promise.resolve({}),
  os: { openExternal: async () => true },
});

const badgeContrib = regs.find((r) => r.id === "kanban-badges");
const badgeResults = (fixtures._cardsToDecorate || []).map((c) => badgeContrib.data.decorate(c, { tenants: [] }));

const texts = [];
const svgs = [];
function collectSvgText(node) {
  if (!node || typeof node !== "object") return "";
  if (typeof node === "string" || typeof node === "number") return String(node);
  const p = node.props || {};
  const attrs = Object.entries(p)
    .filter(([k, v]) => k !== "children" && (typeof v === "string" || typeof v === "number"))
    .map(([k, v]) => `${k}=${v}`)
    .join(" ");
  const ch = Array.isArray(p.children) ? p.children.map(collectSvgText).join(" ") : collectSvgText(p.children);
  return `<${String(node.type)} ${attrs}>${ch}</${String(node.type)}>`;
}
function walk(node, depth) {
  if (depth > 220 || node == null || typeof node === "boolean") return;
  if (typeof node === "string" || typeof node === "number") { texts.push(String(node)); return; }
  if (Array.isArray(node)) { node.forEach((n) => walk(n, depth + 1)); return; }
  if (node.type === "svg") svgs.push(collectSvgText(node));
  if (typeof node.type === "function") { walk(node.type(node.props || {}), depth + 1); return; }
  const props = node.props || {};
  for (const k of ["children", "title", "subtitle", "description", "right", "value", "placeholder"]) {
    walk(props[k], depth + 1);
  }
}
for (const r of regs) if (typeof r.render === "function") walk(r.render(), 0);
process.stdout.write(JSON.stringify({ texts, svgs, badgeResults }));
"""


def _run_node(fixtures: dict, init_states: dict | None = None) -> dict:
    if shutil.which("node") is None:
        pytest.skip("node binary unavailable")
    env = dict(
        os.environ,
        PLUGIN_PATH=str(PLUGIN_JS),
        FIXTURES=json.dumps(fixtures),
        INIT_STATES=json.dumps(init_states or {}),
    )
    proc = subprocess.run(
        ["node", "--input-type=module", "-e", _STATEFUL_RENDER_SCRIPT],
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )
    assert proc.returncode == 0, proc.stderr + proc.stdout
    return json.loads(proc.stdout)


def test_plugin_v2_static_invariants_and_no_legacy_repo_lock():
    src = PLUGIN_JS.read_text(encoding="utf-8")
    assert "window.prompt" not in src
    assert "window.confirm" not in src
    assert "askNote" not in src
    assert "interview" not in src
    assert "hermesDesktop" not in src
    assert "daviholandas/riseon.aitown" not in src
    assert not re.search(r"#[0-9a-fA-F]{3,8}\b", src)
    assert not re.search(r"\brgba?\s*\(", src)
    for icon_ref in ("forgejo", "woodpecker", "argocd", "grafana", "komodo", "kanban"):
        assert f'"{icon_ref}"' in src


def test_kanban_badges_decorator_contract_and_priority():
    tasks = [
        {
            "id": "c_halted",
            "devsecops": {
                "escalated": True,
                "ci_fix_attempts": 2,
                "ci_fix_max": 3,
                "track": "feature-slice",
            },
        },
        {
            "id": "c_ci_rev",
            "devsecops": {
                "ci_fix_attempts": 1,
                "ci_fix_max": 3,
                "review_rounds": 2,
                "review_rounds_max": 3,
                "track": "architecture-initiative",
            },
        },
        {
            "id": "c_pending_parent",
            "blocking_parents": [{"id": "p1", "status": "running"}],
            "devsecops": {
                "ci_pending": True,
                "risk_class": "infra",
                "track": "routine-fix",
            },
        },
        {
            "id": "c_track_only",
            "devsecops": {
                "track": "repo-onboarding",
            },
        },
    ]
    res = _run_node(
        {
            "_syncBadgeTasks": tasks,
            "_syncHaltedCards": {"c_halted": {"reason": "exceeded"}},
            "_cardsToDecorate": [
                {"id": "c_halted", "status": "blocked", "assignee": "engineer", "tenant": None},
                {"id": "c_ci_rev", "status": "running", "assignee": "engineer", "tenant": None},
                {"id": "c_pending_parent", "status": "todo", "assignee": "engineer", "tenant": None},
                {"id": "c_track_only", "status": "ready", "assignee": "engineer", "tenant": None},
                {"id": "c_unknown", "status": "ready", "assignee": "engineer", "tenant": None},
            ],
        },
        {"attention": "attention"},
    )
    badges_list = res["badgeResults"]
    assert badges_list[4] is None

    for card_badges in badges_list[:4]:
        assert isinstance(card_badges, list)
        assert 1 <= len(card_badges) <= 2
        for b in card_badges:
            assert len(b["label"]) <= 24
            assert len(b.get("tooltip") or "") <= 160
            assert b["tone"] in OFFICIAL_BADGE_TONES

    assert [b["label"] for b in badges_list[0]] == ["orçamento parado", "escalado"]
    assert badges_list[0][0]["tone"] == "red"
    assert [b["label"] for b in badges_list[1]] == ["CI-fix 1/3", "review 2/3"]
    assert [b["label"] for b in badges_list[2]] == ["CI pendente", "pai 1 pend."]
    assert [b["label"] for b in badges_list[3]] == ["onboard"]


def test_v2_hero_quicklinks_sandboxes_budgets_monitor_and_svg_charts():
    base_overview = {
        "dispatcher_active": True,
        "decision_requests_count": 1,
        "active_workers": 2,
        "max_in_progress": 3,
        "sandbox_mode": "docker-gvisor",
        "current_board": "prod-app",
        "open_cards": 4,
        "running_cards": 2,
        "blocked_cards": 1,
        "drifted_count": 0,
        "policy_digest": "deadbeef1234",
        "sandboxes": {"available": True, "runtime": "runsc", "active_count": 2, "max_concurrent": 3},
        "budgets": {"enabled": True, "halted_count": 2, "warn_count": 1, "breach_count": 2},
        "service_links": {
            "kanban": "/kanban",
            "forgejo": "https://forge.internal.acme.test",
            "woodpecker": "https://ci.internal.acme.test",
            "argocd": "https://argocd.internal.acme.test",
            "grafana": "https://grafana.internal.acme.test",
            "komodo": "https://komodo.internal.acme.test",
        },
        "metrics": {"dora_sec": {"zero_touch_execution_rate_pct": 88.5, "loop_convergence_rate_pct": 92.0}},
    }

    flow_out = _run_node(
        {
            "overview": {**base_overview, "current_board": "other-board", "selected_board": "prod-app", "boards": [{"slug": "prod-app"}, {"slug": "other-board"}]},
            "flow": {
                "selected_board": "prod-app",
                "current_board": "other-board",
                "boards": [{"slug": "prod-app"}, {"slug": "other-board"}],
                "dispatcher": {"dispatch_in_gateway": True, "dispatch_profiles": ["engineer", "reviewer"]},
                "templates": [{"id": "routine-fix", "risk_class": "routine"}],
                "tracked_repos": ["acme/web-app"],
                "discovered_repos": ["acme/web-app", "acme/api"],
                "forge_provider": "forgejo",
                "devsecops": {"by_stage": {"code": 1}, "ci_pending": 0},
                "tasks": [],
            },
            "sandboxes": {
                "available": True,
                "runtime": "runsc",
                "max_concurrent": 3,
                "active_count": 2,
                "checked_at": "2026-12-15T20:00:00Z",
                "sandboxes": [
                    {
                        "id": "sbx_ok",
                        "name": "aitown-sbx-10",
                        "task_id": "t_10",
                        "image": "aitown/sandbox-base:1.0.0",
                        "runtime": "runsc",
                        "state": "running",
                        "active": True,
                        "orphan": False,
                        "card_title": "Add healthz endpoint",
                        "card_status": "running",
                        "assignee": "engineer",
                    },
                    {
                        "id": "sbx_orphan",
                        "name": "aitown-sbx-99",
                        "task_id": "t_old",
                        "image": "aitown/sandbox-base:1.0.0",
                        "runtime": "runsc",
                        "state": "running",
                        "active": True,
                        "orphan": True,
                        "card_title": "Done card",
                        "card_status": "done",
                        "assignee": "engineer",
                    },
                ],
            },
        },
        {"attention": "flow"},
    )
    flow_txt = " | ".join(flow_out["texts"])
    for needle in (
        "Forgejo",
        "Woodpecker CI",
        "Argo CD",
        "Grafana",
        "Komodo",
        "⛔2",
        "2/3",
        "Sandboxes gVisor ao vivo (2/3)",
        "1 sandbox(es) órfã(s) detectada(s)",
        "Add healthz endpoint",
        "órfão",
        "Definir como default",
        "+ Board",
        "+ Cartão",
        "2 repo(s) descoberto(s)",
    ):
        assert needle in flow_txt, needle

    agents_out = _run_node(
        {
            "overview": base_overview,
            "agents": {
                "forge_provider": "forgejo",
                "credential_gateway_active": True,
                "profiles": [
                    {
                        "name": "architect-lead",
                        "role": "Lead conversacional",
                        "exists": True,
                        "env_readiness": {"AITOWN_FORGEJO_LEAD_TOKEN": True},
                        "model": {"provider": "claude-subscription-directsdk-experimental", "default": "claude-opus-4-6"},
                        "oauth_providers": ["claude-subscription-directsdk-experimental"],
                        "terminal": {"backend": "local"},
                        "memory_provider": "none",
                        "memory_store": {"exists": True},
                    }
                ],
            },
            "budgets": {
                "available": True,
                "enabled": True,
                "board": "prod-app",
                "warn_ratio": 0.8,
                "halted_count": 2,
                "warn_count": 0,
                "profiles": [
                    {
                        "profile": "engineer",
                        "total_tokens": 1200000,
                        "limit_tokens": 1000000,
                        "cost_usd": 3.5,
                        "limit_usd": 3.0,
                        "pct_tokens": 120.0,
                        "halted": True,
                        "halt_reason": "Daily budget exceeded",
                    }
                ],
                "cards": [
                    {
                        "task_id": "t_halt",
                        "title": "Heavy migration",
                        "risk": "feature",
                        "total_tokens": 500000,
                        "limit_tokens": 400000,
                        "cost_usd": 1.8,
                        "limit_usd": 1.5,
                        "pct_tokens": 125.0,
                        "halted": True,
                        "halt_reason": "Card token limit reached",
                    }
                ],
            },
            "auxiliary": {"tasks": {}, "available_providers": ["google-ai-ultra"], "suggested_routes": []},
            "workspaces": {"workspaces": [], "mise_tools_grouped": [], "executor_capabilities": {"all_ready": True, "sandbox_mode": "docker-gvisor", "capabilities": {"sandbox_broker": {"ok": True}, "tar_bwrap_openat2": {"ok": False, "applicable": False}}}},
        },
        {"attention": "agents"},
    )
    ag_txt = " | ".join(agents_out["texts"])
    for needle in (
        "Credential Gateway ativo",
        "OAuth: Claude Sub",
        "2 kill-switch(es) ativo(s)",
        "Daily budget exceeded",
        "Liberar kill-switch",
        "Heavy migration",
        "Liberar & destravar",
        "sandbox_broker: OK",
    ):
        assert needle in ag_txt, needle
    assert "tar_bwrap_openat2" not in ag_txt

    metrics_out = _run_node(
        {
            "overview": base_overview,
            "metrics": {
                "dora_sec": {"window_days": 30, "zero_touch_execution_rate_pct": 88.5, "loop_convergence_rate_pct": 92.0, "ci_fix_loops": {}, "review_loops": {}, "security": {}},
                "host": {"cpu_cores": 2, "load_1m": 0.42, "load_percent": 21.0, "mem_used_gb": 3.2, "mem_total_gb": 8.0, "mem_used_percent": 40.0, "disk_free_gb": 45.0, "disk_used_percent": 52.0},
                "victoriametrics": {"available": True, "targets_up": 5, "targets_total": 5},
                "kanban_distribution": {"board": "prod-app", "total_tasks": 6, "counts": {"running": 2, "review": 1, "done": 3}, "by_profile": {"engineer": 4, "reviewer": 2}},
                "history": {"6h": {"labels": ["-6h", "-3h", "Agora"], "dispatch_runs": [2, 0, 5]}},
                "tokeneconomizer": {"enabled": True},
            },
        },
        {"attention": "metrics"},
    )
    assert len(metrics_out["svgs"]) == 2
    for svg in metrics_out["svgs"]:
        assert not re.search(r"#[0-9a-fA-F]{3,8}\b", svg)
        assert not re.search(r"\brgba?\s*\(", svg)
        assert "var(--ui-" in svg
    met_txt = " | ".join(metrics_out["texts"])
    assert "Distribuição Kanban (6 cartões)" in met_txt
    assert "Execuções de Dispatch (histórico real)" in met_txt
    assert "TokenEconomizer ativo" in met_txt
    assert "VM online (5/5)" in met_txt


_INTERACTIVE_RENDER_SCRIPT = r"""
import fs from "fs";
const src = fs.readFileSync(process.env.PLUGIN_PATH, "utf8");
const fixtures = JSON.parse(process.env.FIXTURES);
globalThis.__FIX__ = fixtures;
globalThis.__COMP_STATES__ = new Map();
globalThis.__CURRENT_COMP__ = "root";
globalThis.__COMP_CURSOR__ = 0;
globalThis.__CALLS__ = [];
globalThis.__OPENS__ = [];
globalThis.__ERRORS__ = [];
globalThis.__NOTICES__ = [];
globalThis.__INVALIDATED__ = [];

const stubCode = `
export const Fragment = Symbol("Fragment");
export const jsx = (type, props) => ({ type, props });
export const jsxs = (type, props) => ({ type, props });
export const useEffect = (fn, deps) => {
  const key = globalThis.__CURRENT_COMP__;
  let slots = globalThis.__COMP_STATES__.get(key);
  if (!slots) {
    slots = [];
    globalThis.__COMP_STATES__.set(key, slots);
  }
  const idx = globalThis.__COMP_CURSOR__++;
  const prev = slots[idx];
  if (!prev || !deps || deps.some((d, i) => d !== prev.deps[i])) {
    slots[idx] = { deps };
    fn();
  }
};
export const useMemo = (fn) => fn();
export const useState = (init) => {
  const key = globalThis.__CURRENT_COMP__;
  let slots = globalThis.__COMP_STATES__.get(key);
  if (!slots) {
    slots = [];
    globalThis.__COMP_STATES__.set(key, slots);
  }
  const idx = globalThis.__COMP_CURSOR__++;
  if (idx >= slots.length) {
    slots.push(typeof init === "function" ? init() : init);
  }
  return [
    slots[idx],
    (next) => {
      slots[idx] = typeof next === "function" ? next(slots[idx]) : next;
    },
  ];
};
export const Badge = "Badge";
export const Button = "Button";
export const Checkbox = "Checkbox";
export const ConfirmDialog = "ConfirmDialog";
export const Dialog = "Dialog";
export const DialogContent = "DialogContent";
export const DialogDescription = "DialogDescription";
export const DialogFooter = "DialogFooter";
export const DialogHeader = "DialogHeader";
export const DialogTitle = "DialogTitle";
export const Input = "Input";
export const SearchField = "SearchField";
export const Textarea = "Textarea";
export const StatusDot = "StatusDot";
export const KANBAN_CARD_AREAS = { badges: "kanban.card.badges" };
export const PALETTE_AREA = "palette";
export const ROUTES_AREA = "routes";
export const SIDEBAR_NAV_AREA = "sidebar";
export const STATUSBAR_AREAS = { left: "sb.left", right: "sb.right" };
export const host = {
  navigate: () => {},
  notify: (n) => globalThis.__NOTICES__.push(n),
  notifyError: (err, msg) => globalThis.__ERRORS__.push({ message: String((err && err.message) || err), shown: msg }),
};
export const useMutation = ({ mutationFn, onSuccess, onError }) => {
  const run = (vars) => {
    let res;
    try {
      res = mutationFn(vars);
    } catch (err) {
      if (onError) onError(err);
      return undefined;
    }
    if (onSuccess) onSuccess(res, vars);
    return res;
  };
  return { mutate: run, mutateAsync: (vars) => Promise.resolve(run(vars)), isPending: false };
};
// fixtures.__query__[name] simulates request state: {isLoading, isError, error}.
export const useQuery = ({ queryKey, queryFn, enabled }) => {
  // Opt-in: run queryFn so tests can assert the requested paths.
  if (globalThis.__FIX__.__record_queries__ && queryFn && enabled !== false) queryFn();
  const st = (globalThis.__FIX__.__query__ || {})[queryKey[1]] || {};
  const hidden = enabled === false || st.isLoading;
  return {
    data: hidden ? undefined : globalThis.__FIX__[queryKey[1]],
    isLoading: Boolean(st.isLoading) && enabled !== false,
    isError: Boolean(st.isError),
    error: st.error,
    isFetching: false,
    refetch: () => {},
  };
};
export const useQueryClient = () => ({
  invalidateQueries: (opts) => globalThis.__INVALIDATED__.push(opts && opts.queryKey),
  // Mirrors a real cache write so later renders see the refreshed object.
  setQueryData: (key, value) => { globalThis.__FIX__[key[1]] = value; },
});
export default {};
`;
const stubUrl = "data:text/javascript;base64," + Buffer.from(stubCode).toString("base64");
const rewritten = src
  .replace('"react/jsx-runtime"', JSON.stringify(stubUrl))
  .replace('"react"', JSON.stringify(stubUrl))
  .replace('"@hermes/plugin-sdk"', JSON.stringify(stubUrl));
const mod = await import("data:text/javascript;base64," + Buffer.from(rewritten).toString("base64"));

const regs = [];
mod.default.register({
  source: "plugin:aitown-governance",
  registerMany: (arr) => regs.push(...arr),
  rest: (path, options) => {
    globalThis.__CALLS__.push({ path, method: (options && options.method) || "GET", body: (options && options.body) || null });
    const resp = (globalThis.__FIX__.__responses__ || {})[path] || {};
    if (resp.__throw__) throw new Error(resp.__throw__);
    return resp;
  },
  os: { openExternal: async (url) => { globalThis.__OPENS__.push(url); return true; } },
});
const pageContrib = regs.find((r) => r.id === "page");

function collect() {
  const texts = [];
  const clicks = [];
  const inputs = [];
  const checks = [];
  const selects = [];
  function walk(node, depth, path) {
    if (depth > 220 || node == null || typeof node === "boolean") return;
    if (typeof node === "string" || typeof node === "number") { texts.push(String(node)); return; }
    if (Array.isArray(node)) { node.forEach((n, idx) => walk(n, depth + 1, `${path}.${idx}`)); return; }
    if (typeof node.type === "function") {
      const prevComp = globalThis.__CURRENT_COMP__;
      const prevCur = globalThis.__COMP_CURSOR__;
      globalThis.__CURRENT_COMP__ = `${node.type.name || "fn"}@${path}`;
      globalThis.__COMP_CURSOR__ = 0;
      const rendered = node.type(node.props || {});
      globalThis.__CURRENT_COMP__ = prevComp;
      globalThis.__COMP_CURSOR__ = prevCur;
      walk(rendered, depth + 1, path);
      return;
    }
    const props = node.props || {};
    if (node.type === "label" && Array.isArray(props.children)) {
      const [box, span] = props.children;
      if (box && box.props && typeof box.props.onCheckedChange === "function") {
        checks.push({ label: span.props.children, checked: box.props.checked, onCheckedChange: box.props.onCheckedChange });
      }
    }
    if (typeof props.onClick === "function") {
      const lbl = typeof props.children === "string" ? props.children : (Array.isArray(props.children) ? props.children.filter((x) => typeof x === "string").join(" ") : "");
      clicks.push({ label: lbl, onClick: props.onClick, disabled: Boolean(props.disabled) });
    }
    if (node.type === "select" && props["aria-label"]) {
      selects.push({ label: props["aria-label"], onChange: props.onChange });
    }
    if (typeof props.onChange === "function" && props.placeholder) {
      inputs.push({ placeholder: props.placeholder, value: props.value, onChange: props.onChange });
    }
    for (const k of ["children", "title", "subtitle", "description", "confirmLabel", "right", "value"]) {
      walk(props[k], depth + 1, `${path}:${k}`);
    }
  }
  walk(pageContrib.render(), 0, "root");
  return { texts, clicks, inputs, checks, selects };
}

// Effects set state while rendering, so settle with one pass before reading.
function settle() { collect(); return collect(); }

const snapshots = {};
for (const [op, a, b] of JSON.parse(process.env.STEPS)) {
  const snap = settle();
  if (op === "click") {
    // Optional third element picks the nth button when several share a label.
    const target = snap.clicks.filter((c) => c.label === a)[b || 0];
    if (!target) throw new Error("Button not found: " + a + " in " + JSON.stringify(snap.clicks.map((c) => c.label)));
    if (target.disabled) throw new Error("Button disabled: " + a);
    target.onClick();
  } else if (op === "select") {
    const target = snap.selects.find((s) => s.label === a);
    if (!target) throw new Error("Select not found: " + a);
    target.onChange({ target: { value: b } });
  } else if (op === "type") {
    const target = snap.inputs.find((i) => i.placeholder === a);
    if (!target) throw new Error("Input not found: " + a + " in " + JSON.stringify(snap.inputs.map((i) => i.placeholder)));
    target.onChange({ target: { value: b } });
  } else if (op === "toggle") {
    const target = snap.checks.find((c) => c.label === a);
    if (!target) throw new Error("Checkbox not found: " + a + " in " + JSON.stringify(snap.checks.map((c) => c.label)));
    target.onCheckedChange(!target.checked);
  } else if (op === "snapshot") {
    snapshots[a] = {
      text: snap.texts.join(" | "),
      buttons: snap.clicks.map((c) => ({ label: c.label, disabled: c.disabled })),
      values: snap.inputs.map((i) => i.value),
      placeholders: snap.inputs.map((i) => i.placeholder),
      calls: [...globalThis.__CALLS__],
      opens: [...globalThis.__OPENS__],
      errors: [...globalThis.__ERRORS__],
      notices: [...globalThis.__NOTICES__],
      invalidated: [...globalThis.__INVALIDATED__],
    };
  }
}

process.stdout.write(JSON.stringify(snapshots));
"""


def _drive(fixtures: dict, steps: list) -> dict:
    """Render the page, apply click/type steps and return the named snapshots."""
    if shutil.which("node") is None:
        pytest.skip("node binary unavailable")
    env = dict(os.environ, PLUGIN_PATH=str(PLUGIN_JS), FIXTURES=json.dumps(fixtures), STEPS=json.dumps(steps))
    proc = subprocess.run(["node", "--input-type=module", "-e", _INTERACTIVE_RENDER_SCRIPT], env=env, capture_output=True, text=True, check=False)
    assert proc.returncode == 0, proc.stderr + proc.stdout
    return json.loads(proc.stdout)


def test_v2_delivery_monitor_and_interactive_dialogs():
    fixtures = {
        "overview": {
            "dispatcher_active": True,
            "decision_requests_count": 0,
            "current_board": "demo",
            "sandboxes": {"available": True, "runtime": "runsc", "active_count": 0, "max_concurrent": 3},
            "budgets": {"enabled": True, "halted_count": 0, "warn_count": 0},
            "service_links": {"kanban": "/kanban"},
            "metrics": {"dora_sec": {}},
        },
        "attention": {"board": "demo", "needs_you": [], "parked_queue": [], "factory_defects": [], "line_health": {"window_days": 30}},
        "delivery": {
            "environments": {"staging": {"applications": []}, "production": {"applications": []}, "platform": {"applications": []}},
            "namespaces": {"products": {"pods": [{"name": "api-1", "phase": "Running", "restarts": 0}], "events": []}},
            "tracked_repos": ["acme/api"],
            "forge_provider": "forgejo",
            "forge_configured": True,
            "woodpecker_configured": True,
            "argocd": {},
        },
        "governance": {"effective_digest": "deadbeef1234", "drift": {"drifted_count": 0, "items": []}, "execution": {"sandbox_mode": "docker-gvisor"}},
        "monitor": {
            "sources": {
                "victoriametrics": {"available": True},
                "argocd": {"available": True},
                "events": {"available": True},
                "renovate_jobs": {"available": True},
                "github": {"available": True},
            },
            "findings": [
                {"kind": "warning_event", "summary": "products OOMKilled: api-1", "fingerprint": "fp_oom_1"},
            ],
        },
        "flow": {
            "selected_board": "demo",
            "current_board": "demo",
            "boards": [{"slug": "demo"}],
            "dispatcher": {"dispatch_in_gateway": True, "dispatch_profiles": ["engineer"]},
            "templates": [{"id": "routine-fix", "risk_class": "routine"}],
            "tracked_repos": ["acme/api"],
            "devsecops": {"by_stage": {"plan": 1}, "ci_pending": 0},
            "tasks": [
                {"id": "t_1", "title": "Rate limit middleware", "status": "triage", "assignee": "engineer", "devsecops": {"stage": "plan", "ci_fix_attempts": 0, "ci_fix_max": 3, "review_rounds": 0, "review_rounds_max": 3}},
            ],
        },
        "sandboxes": {"available": True, "runtime": "runsc", "max_concurrent": 3, "active_count": 0, "sandboxes": []},
        "card-detail": {
            "board": "demo",
            "current_board": "demo",
            "task_id": "t_1",
            "pr_repo": "acme/api",
            "pr_number": 21,
            "card": {
                "id": "t_1",
                "title": "Implementar rate limit",
                "status": "review",
                "assignee": "reviewer",
                "body": "Detalhe completo do cartão com spec aprovada.",
                "pr_url": "https://forge.internal.acme.test/acme/api/pulls/21",
                "devsecops": {"track": "feature-slice", "stage": "test", "goal_mode": True, "goal_max_turns": 12, "ci_fix_attempts": 1, "ci_fix_max": 3, "review_rounds": 1, "review_rounds_max": 3},
            },
            "comments": [{"id": 1, "author": "engineer", "body": "PR pronto para review", "created_at": 1700000000}],
            "runs": [{"id": 2, "profile": "engineer", "status": "completed", "outcome": "success", "model": "claude-sonnet-5-5", "total_tokens": 25000, "cost_usd": 0.12, "started_at": 1700000000}],
            "events": [{"id": 3, "kind": "status", "created_at": 1700000000}],
            "budget": {"risk": "feature", "total_tokens": 25000, "limit_tokens": 500000, "cost_usd": 0.12, "limit_usd": 5.0, "pct_tokens": 5.0, "halted": False},
            "ci": {"repo": "acme/api", "all_green": True},
        },
    }
    opened = [
        ("Entrega", "delivery"),
        ("Monitor", "monitor"),
        ("Fluxo & Sandboxes", "flow"),
        ("+ Board", "createBoard"),
        ("Cancelar", None),
        ("+ Cartão", "createCard"),
        ("Cancelar", None),
        ("Detalhes", "cardDetail"),
        ("Fechar", None),
        ("Reatribuir", "reassignInput"),
        ("Cancelar", None),
        ("Arquivar", "confirmArchive"),
    ]
    steps = []
    for label, name in opened:
        steps.append(["click", label])
        if name:
            steps.append(["snapshot", name])
    snaps = {name: snap["text"] for name, snap in _drive(fixtures, steps).items()}

    assert "Monitor → Plan (" not in snaps["delivery"]
    assert "Rodar triagem" not in snaps["delivery"]
    assert "products OOMKilled: api-1" not in snaps["delivery"]
    assert "CI no head SHA exato" in snaps["delivery"]
    assert "Monitor → Plan (1 sinal(is))" in snaps["monitor"]
    assert "products OOMKilled: api-1" in snaps["monitor"]
    assert "CI no head SHA exato" not in snaps["monitor"]
    assert "Namespaces K3s Spoke (1)" in snaps["delivery"]
    assert "1/1 Running" in snaps["delivery"]
    assert "Woodpecker conectado" in snaps["delivery"]

    assert "Criar novo board Kanban" in snaps["createBoard"]
    assert "Slug do board *" in snaps["createBoard"]
    assert "Novo cartão ad-hoc" in snaps["createCard"]
    assert "Descrição / critérios de aceite" in snaps["createCard"]
    assert "Implementar rate limit" in snaps["cardDetail"]
    assert "Abrir PR 21" in snaps["cardDetail"]
    assert "Orçamento do cartão (risco feature)" in snaps["cardDetail"]
    assert "Checks verdes" in snaps["cardDetail"]
    assert "Detalhe completo do cartão com spec aprovada." in snaps["cardDetail"]
    assert "Comentários (1)" in snaps["cardDetail"]
    assert "Execuções (1)" in snaps["cardDetail"]
    assert "Arquivar cartão t_1?" in snaps["confirmArchive"]
    assert "Reatribuir cartão t_1" in snaps["reassignInput"]
    assert "engineer (implementação)" in snaps["reassignInput"]


_SOURCE_URL = "https://github.com/owner/project"
_MIGRATE_INPUT = "https://github.com/owner/repo"


def _flow_fixtures(provider: str = "forgejo") -> dict:
    return {
        "overview": {"current_board": "demo"},
        "attention": {"needs_you": []},
        "flow": {
            "selected_board": "demo",
            "current_board": "demo",
            "boards": [{"slug": "demo"}],
            "forge_provider": provider,
            "templates": [{"id": "routine-fix"}, {"id": "repo-onboarding"}],
            "tracked_repos": ["acme/api"],
            "tasks": [],
        },
        "__responses__": {
            "/workflows/migrate": {
                "repo": "riseon/project",
                "source": _SOURCE_URL + ".git",
                "url": "https://forge.internal.acme.test/riseon/project",
                "imported": True,
            },
        },
    }


def test_migration_is_standalone_and_onboarding_needs_an_explicit_launch():
    snaps = _drive(
        _flow_fixtures(),
        [
            ["click", "Fluxo & Sandboxes"],
            ["snapshot", "initial"],
            ["type", _MIGRATE_INPUT, f"  {_SOURCE_URL}  "],
            ["click", "Migrar repositório"],
            ["snapshot", "migrated"],
            ["click", "Preparar onboarding"],
            ["snapshot", "prepared"],
            ["click", "Lançar trilha"],
            ["snapshot", "launched"],
        ],
    )
    migrate_call = {"path": "/workflows/migrate", "method": "POST", "body": {"source_url": _SOURCE_URL, "source_auth": "none", "clean": True}}

    assert "Migrar repositório externo" in snaps["initial"]["text"]
    assert {"label": "Migrar repositório", "disabled": True} in snaps["initial"]["buttons"]

    assert snaps["migrated"]["calls"] == [migrate_call]
    for needle in ("Migrado agora", "riseon/project", "destino: https://forge.internal.acme.test/riseon/project", "Nenhum cartão foi criado"):
        assert needle in snaps["migrated"]["text"], needle
    assert "riseon/project" not in snaps["migrated"]["values"]

    assert snaps["prepared"]["calls"] == [migrate_call]
    assert "riseon/project" in snaps["prepared"]["values"]
    assert "Formulário preenchido para riseon/project" in snaps["prepared"]["text"]

    launch = snaps["launched"]["calls"][-1]
    assert launch["path"] == "/workflows/launch"
    assert launch["body"]["template_id"] == "repo-onboarding"
    assert launch["body"]["repo"] == "riseon/project"


def test_migration_clean_can_be_toggled_off_and_recreation_is_badged():
    fixtures = _flow_fixtures()
    fixtures["__responses__"]["/workflows/migrate"]["recreated"] = True
    snaps = _drive(
        fixtures,
        [
            ["click", "Fluxo & Sandboxes"],
            ["toggle", "Recriar limpo no Forgejo se já existir (remove destino anterior antes de migrar)"],
            ["type", _MIGRATE_INPUT, _SOURCE_URL],
            ["click", "Migrar repositório"],
            ["snapshot", "migrated"],
        ],
    )
    assert snaps["migrated"]["calls"][0]["body"] == {"source_url": _SOURCE_URL, "source_auth": "none", "clean": False}
    assert "Recriado limpo" in snaps["migrated"]["text"]


def test_migration_source_auth_defaults_to_public_and_has_no_credential_field():
    snaps = _drive(
        _flow_fixtures(),
        [
            ["click", "Fluxo & Sandboxes"],
            ["snapshot", "initial"],
            ["click", "GitHub privado"],
            ["snapshot", "private"],
        ],
    )
    initial, private = snaps["initial"], snaps["private"]
    assert {"label": "Repositório público", "disabled": False} in initial["buttons"]
    assert {"label": "GitHub privado", "disabled": False} in initial["buttons"]
    assert "O GitHub App deve estar instalado" not in initial["text"]
    assert "O GitHub App deve estar instalado" in private["text"]
    assert "Nenhuma chave ou token é digitado" in private["text"]
    # Only the repository URL (and onboarding form fields) are inputs: no token/auth input.
    for state in (initial, private):
        placeholders = " ".join(str(v) for v in state["values"]).lower()
        assert "token" not in placeholders and "senha" not in placeholders


def test_migration_public_mode_rejects_non_https_and_credentials():
    steps = [
        ["click", "Fluxo & Sandboxes"],
        ["type", _MIGRATE_INPUT, "https://token@github.com/owner/repo"],
        ["snapshot", "userinfo"],
        ["type", _MIGRATE_INPUT, "http://github.com/owner/repo"],
        ["snapshot", "http"],
        ["type", _MIGRATE_INPUT, "https://gitlab.com/owner/repo"],
        ["snapshot", "public_other_host"],
    ]
    snaps = _drive(_flow_fixtures(), steps)
    disabled = {"label": "Migrar repositório", "disabled": True}
    for name in ("userinfo", "http"):
        assert disabled in snaps[name]["buttons"], name
        assert snaps[name]["calls"] == [], name
    assert "Não inclua credenciais na URL" in snaps["userinfo"]["text"]
    assert "Use uma URL HTTPS" in snaps["http"]["text"]
    # Public mode keeps allowing any HTTPS host.
    assert {"label": "Migrar repositório", "disabled": False} in snaps["public_other_host"]["buttons"]


# ---------------------------------------------------------------------------
# Integrações tab + private GitHub migration picker (GitHub App catalog)
# ---------------------------------------------------------------------------

_SOURCE_NAME = "plugin:aitown-governance"
_REFRESH_PATH = "/integrations/github/refresh"
_SETUP_COMMAND = "aitown configure integrations github"
_FIXED_INSTALLATIONS_URL = "https://github.com/settings/installations"
_ORG_SETTINGS_URL = "https://github.com/organizations/acme-org/settings/installations/4242"


def _iso_ago(minutes: int) -> str:
    return (datetime.now(timezone.utc) - timedelta(minutes=minutes)).isoformat()


def _repo(full_name: str, **over) -> dict:
    name = full_name.split("/", 1)[1]
    base = {
        "id": abs(hash(full_name)) % 10_000,
        "full_name": full_name,
        "name": name,
        "private": True,
        "default_branch": "main",
        "archived": False,
        "clone_url": f"https://github.com/{full_name}.git",
        "blocked": False,
        "block_reason": "",
    }
    base.update(over)
    return base


def _github_state(**over) -> dict:
    repos = [
        _repo("acme-org/api"),
        _repo("acme-org/web", private=False),
        _repo("acme-org/legacy", archived=True),
        _repo("acme-org/vault", blocked=True, block_reason="Bloqueado pela política do operador"),
    ]
    base = {
        "status": "connected",
        "app": {"id": 7, "name": "AI Town Factory", "slug": "ai-town-factory", "url": "https://github.com/apps/ai-town-factory"},
        "installation": {
            "id": 4242,
            "account": "acme-org",
            "repository_selection": "selected",
            "settings_url": _ORG_SETTINGS_URL,
        },
        "repositories": repos,
        "repository_count": len(repos),
        "last_checked_at": _iso_ago(1),
    }
    base.update(over)
    return base


def _integrations_fixtures(state: dict | None, *, provider: str = "forgejo", query: dict | None = None, responses: dict | None = None) -> dict:
    fixtures = _flow_fixtures(provider)
    if state is not None:
        fixtures["integrations"] = state
    if query:
        fixtures["__query__"] = {"integrations": query}
    fixtures["__responses__"] = {**fixtures["__responses__"], **(responses or {})}
    return fixtures


def _labels(snapshot: dict) -> list[str]:
    return [b["label"] for b in snapshot["buttons"]]


def test_integrations_tab_shows_github_app_status_and_accessible_repositories():
    snap = _drive(_integrations_fixtures(_github_state()), [["click", "Integrações"], ["snapshot", "tab"]])["tab"]
    text = snap["text"]
    for needle in (
        "GitHub App",
        "Conectado",
        "AI Town Factory",
        "ai-town-factory",
        "acme-org",
        "#4242",
        "Repositórios selecionados",
        "Repositórios permitidos",
        "Última verificação",
        "Repositórios acessíveis (4)",
        "acme-org/api",
        "acme-org/web",
        "Privado",
        "Público",
        "Arquivado",
        "Bloqueado pela política do operador",
    ):
        assert needle in text, needle
    assert "Verificação desatualizada" not in text
    assert "Configuração inicial" not in text
    labels = _labels(snap)
    assert "Atualizar" in labels
    assert {"label": "Gerenciar acesso no GitHub", "disabled": False} in snap["buttons"]
    # Archived and blocked repositories can be inspected but never handed to the migration.
    assert {"label": "Usar acme-org/api na migração", "disabled": False} in snap["buttons"]
    assert {"label": "Usar acme-org/legacy na migração", "disabled": True} in snap["buttons"]
    assert {"label": "Usar acme-org/vault na migração", "disabled": True} in snap["buttons"]
    assert snap["calls"] == []
    assert snap["placeholders"] == ["Buscar repositório do GitHub App"]


@pytest.mark.parametrize(
    ("state", "needles", "manage_disabled"),
    [
        (
            {"status": "not_configured", "repositories": [], "repository_count": 0, "last_checked_at": None},
            ["Não configurado", "Configuração inicial", _SETUP_COMMAND, "Nenhuma chave ou token é digitado ou exibido aqui"],
            True,
        ),
        (
            {"status": "unavailable", "error": "GitHub respondeu 502.\x00\x1b[31m"},
            ["Indisponível", "Não foi possível consultar o GitHub agora", "Erro: GitHub respondeu 502."],
            False,
        ),
        (
            {"status": "suspended"},
            ["Instalação suspensa", "Reative-a no GitHub"],
            False,
        ),
        (
            {"status": "permissions_missing", "error": "Metadata: read ausente"},
            ["Permissões insuficientes", "Ajuste-as no GitHub", "Erro: Metadata: read ausente"],
            False,
        ),
        (
            {"status": "something_new"},
            ["Indisponível"],
            False,
        ),
    ],
)
def test_integrations_tab_renders_each_backend_status(state, needles, manage_disabled):
    snap = _drive(_integrations_fixtures(_github_state(**state)), [["click", "Integrações"], ["snapshot", "tab"]])["tab"]
    for needle in needles:
        assert needle in snap["text"], needle
    assert "\x00" not in snap["text"] and "\x1b" not in snap["text"]
    assert {"label": "Gerenciar acesso no GitHub", "disabled": manage_disabled} in snap["buttons"]
    assert "Atualizar" in _labels(snap)
    # The setup command is only offered as guidance, never as a credential form.
    for placeholder in snap["placeholders"]:
        assert not re.search(r"token|chave|senha|secret|password|key", placeholder, re.I)


def test_integrations_tab_handles_loading_error_empty_and_missing_data():
    steps = [["click", "Integrações"], ["snapshot", "tab"]]

    loading = _drive(_integrations_fixtures(None, query={"isLoading": True}), steps)["tab"]
    assert "Consultando o GitHub App..." in loading["text"]
    assert "Repositórios acessíveis" not in loading["text"]
    assert "Atualizar" in _labels(loading)

    failed = _drive(
        _integrations_fixtures(None, query={"isError": True, "error": {"message": '502: {"detail": "gateway indisponível"}'}}),
        steps,
    )["tab"]
    assert "Não foi possível consultar a integração com o GitHub: gateway indisponível" in failed["text"]
    # Backend routes are an implementation detail the operator should not need.
    assert "/api/plugins" not in failed["text"]
    assert "Erro ao consultar backend" not in failed["text"]
    assert "Atualizar" in _labels(failed)

    missing = _drive(_integrations_fixtures(None), steps)["tab"]
    assert "Sem dados da integração. Use Atualizar para consultar o GitHub." in missing["text"]

    refetch_failed = _drive(_integrations_fixtures(_github_state(), query={"isError": True, "error": {"message": "boom"}}), steps)["tab"]
    assert "exibindo o último estado conhecido" in refetch_failed["text"]
    assert "acme-org/api" in refetch_failed["text"]

    empty = _drive(_integrations_fixtures(_github_state(repositories=[], repository_count=0)), steps)["tab"]
    assert "Repositórios acessíveis (0)" in empty["text"]
    assert "O GitHub App não tem acesso a nenhum repositório" in empty["text"]


def test_integrations_tab_flags_stale_checks_and_truncated_catalogs():
    steps = [["click", "Integrações"], ["snapshot", "tab"]]
    stale = _drive(_integrations_fixtures(_github_state(last_checked_at=_iso_ago(180))), steps)["tab"]
    assert "Verificação desatualizada" in stale["text"]
    assert "Desatualizado: use Atualizar." in stale["text"]

    never = _drive(_integrations_fixtures(_github_state(last_checked_at=None)), steps)["tab"]
    assert "Verificação desatualizada" in never["text"]

    truncated = _drive(_integrations_fixtures(_github_state(repository_count=900)), steps)["tab"]
    assert "O catálogo lista 4 de 900 repositório(s) permitidos." in truncated["text"]


def test_integrations_refresh_posts_without_auth_fields_and_shows_the_fresh_object():
    fresh = _github_state(
        installation={"id": 9, "account": "acme-fresh", "repository_selection": "all", "settings_url": ""},
        repositories=[_repo("acme-fresh/service")],
        repository_count=1,
    )
    snaps = _drive(
        _integrations_fixtures(_github_state(last_checked_at=_iso_ago(180)), responses={_REFRESH_PATH: fresh}),
        [
            ["click", "Integrações"],
            ["snapshot", "before"],
            # Header "Atualizar" re-reads the cache; the card's "Atualizar" re-checks GitHub.
            ["click", "Atualizar", 1],
            ["snapshot", "after"],
        ],
    )
    assert snaps["before"]["calls"] == []
    after = snaps["after"]
    assert after["calls"] == [{"path": _REFRESH_PATH, "method": "POST", "body": {}}]
    assert "acme-fresh" in after["text"] and "Todos os repositórios" in after["text"]
    assert "acme-org/api" not in after["text"]
    assert "acme-fresh/service" in after["text"]
    # The shared integrations cache is invalidated so the migration picker also re-reads it.
    assert [_SOURCE_NAME, "integrations"] in after["invalidated"]
    assert any(n["kind"] == "success" and "1 repositório(s)" in n["message"] for n in after["notices"])


def test_integrations_refresh_failure_is_reported_without_losing_the_last_state():
    snaps = _drive(
        _integrations_fixtures(_github_state(), responses={_REFRESH_PATH: {"__throw__": '502: {"detail": "GitHub indisponível"}'}}),
        [["click", "Integrações"], ["click", "Atualizar", 1], ["snapshot", "after"]],
    )
    after = snaps["after"]
    assert after["errors"] and after["errors"][0]["shown"] == "GitHub indisponível"
    assert "acme-org/api" in after["text"]


def test_integrations_manage_button_only_opens_a_validated_github_url():
    fixtures = _github_state()
    fixtures["installation"]["upstream_url"] = "https://evil.example/steal"
    opened = _drive(
        _integrations_fixtures(fixtures),
        [["click", "Integrações"], ["click", "Gerenciar acesso no GitHub"], ["snapshot", "valid"]],
    )["valid"]
    assert opened["opens"] == [_ORG_SETTINGS_URL]

    personal = "https://github.com/settings/installations/77"
    state = _github_state()
    state["installation"]["settings_url"] = personal
    assert _drive(_integrations_fixtures(state), [["click", "Integrações"], ["click", "Gerenciar acesso no GitHub"], ["snapshot", "s"]])["s"]["opens"] == [personal]

    for bad in (
        "https://evil.example/settings/installations/1",
        "http://github.com/settings/installations/1",
        "https://github.com.evil.test/settings/installations/1",
        "https://evilgithub.com/settings/installations/1",
        "https://user@github.com/settings/installations/1",
        "https://github.com:8443/settings/installations/1",
        "https://github.com/settings/installations/1?next=https://evil.example",
        "https://github.com/settings/installations/1#frag",
        "https://github.com/evil/path",
        "https://github.com/settings/installations/abc",
        "javascript:alert(1)",
        "",
        None,
    ):
        state = _github_state()
        state["installation"]["settings_url"] = bad
        snap = _drive(_integrations_fixtures(state), [["click", "Integrações"], ["click", "Gerenciar acesso no GitHub"], ["snapshot", "s"]])["s"]
        assert snap["opens"] == [_FIXED_INSTALLATIONS_URL], bad
    # The app page link from the backend is never an outbound target.
    assert "https://github.com/apps/ai-town-factory" not in opened["opens"]


def test_private_migration_uses_a_searchable_catalog_selector_and_sends_canonical_clone_url():
    steps = [
        ["click", "Fluxo & Sandboxes"],
        ["click", "GitHub privado"],
        ["snapshot", "picker"],
        ["type", "Buscar repositório do GitHub App", "WEB"],
        ["snapshot", "searched"],
        ["type", "Buscar repositório do GitHub App", ""],
        ["click", "acme-org/api"],
        ["snapshot", "selected"],
        ["click", "Migrar repositório"],
        ["snapshot", "migrated"],
    ]
    snaps = _drive(_integrations_fixtures(_github_state()), steps)

    picker = snaps["picker"]
    assert "O GitHub App deve estar instalado" in picker["text"]
    assert "Nenhuma chave ou token é digitado" in picker["text"]
    # No free-form URL, token or per-repository allowlist field in private mode.
    assert _MIGRATE_INPUT not in picker["placeholders"]
    assert "Buscar repositório do GitHub App" in picker["placeholders"]
    assert {"label": "Migrar repositório", "disabled": True} in picker["buttons"]
    assert {"label": "acme-org/api", "disabled": False} in picker["buttons"]
    assert {"label": "acme-org/web", "disabled": False} in picker["buttons"]
    assert {"label": "acme-org/legacy", "disabled": True} in picker["buttons"]
    assert {"label": "acme-org/vault", "disabled": True} in picker["buttons"]
    assert "Bloqueado pela política do operador" in picker["text"]

    searched = _labels(snaps["searched"])
    assert "acme-org/web" in searched and "acme-org/api" not in searched

    selected = snaps["selected"]
    assert "origem: https://github.com/acme-org/api.git" in selected["text"]
    assert {"label": "Migrar repositório", "disabled": False} in selected["buttons"]
    assert selected["calls"] == []

    migrated = snaps["migrated"]
    assert migrated["calls"] == [
        {
            "path": "/workflows/migrate",
            "method": "POST",
            "body": {"source_url": "https://github.com/acme-org/api.git", "source_auth": "github", "clean": True},
        }
    ]
    assert "Nenhum cartão foi criado" in migrated["text"]
    assert all(call["path"] != "/workflows/launch" for call in migrated["calls"])


def test_private_migration_blocks_unsafe_catalog_entries_and_unready_catalogs():
    odd = _github_state(repositories=[_repo("acme-org/odd", clone_url="https://evil.example/acme-org/odd.git"), _repo("acme-org/ok")])
    snap = _drive(_integrations_fixtures(odd), [["click", "Fluxo & Sandboxes"], ["click", "GitHub privado"], ["snapshot", "s"]])["s"]
    assert {"label": "acme-org/odd", "disabled": True} in snap["buttons"]
    assert {"label": "acme-org/ok", "disabled": False} in snap["buttons"]
    assert "URL de clone indisponível." in snap["text"]

    steps = [["click", "Fluxo & Sandboxes"], ["click", "GitHub privado"], ["snapshot", "s"]]
    cases = [
        (_integrations_fixtures(None, query={"isLoading": True}), "Carregando catálogo do GitHub App..."),
        (
            _integrations_fixtures(None, query={"isError": True, "error": {"message": '503: {"detail": "sem catálogo"}'}}),
            "Não foi possível carregar o catálogo do GitHub App: sem catálogo",
        ),
        (_integrations_fixtures(None), "Catálogo do GitHub App ainda não carregado."),
        (_integrations_fixtures(_github_state(status="not_configured", repositories=[])), _SETUP_COMMAND),
        (_integrations_fixtures(_github_state(status="suspended")), "A instalação do GitHub App está suspensa"),
        (_integrations_fixtures(_github_state(repositories=[], repository_count=0)), "O GitHub App não tem acesso a nenhum repositório"),
        (_integrations_fixtures(_github_state(last_checked_at=_iso_ago(240))), "Catálogo desatualizado"),
    ]
    for fixtures, needle in cases:
        got = _drive(fixtures, steps)["s"]
        assert needle in got["text"], needle
        assert "Atualizar catálogo" in _labels(got)
        if "desatualizado" not in needle:
            assert {"label": "Migrar repositório", "disabled": True} in got["buttons"], needle


def test_use_button_only_fills_the_migration_selection_and_never_starts_anything():
    snaps = _drive(
        _integrations_fixtures(_github_state()),
        [
            ["click", "Integrações"],
            ["click", "Usar acme-org/api na migração"],
            ["snapshot", "prefilled"],
        ],
    )
    pre = snaps["prefilled"]
    assert "Migrar repositório externo" in pre["text"]
    assert "origem: https://github.com/acme-org/api.git" in pre["text"]
    assert {"label": "Migrar repositório", "disabled": False} in pre["buttons"]
    assert {"label": "acme-org/api", "disabled": False} in pre["buttons"]
    # Neither migration nor onboarding started: the operator still has to confirm.
    assert pre["calls"] == []
    assert any("selecionado" in n["message"] for n in pre["notices"])


def test_selected_repository_missing_after_catalog_refresh_cannot_be_migrated():
    shrunk = _github_state(repositories=[_repo("acme-org/web")], repository_count=1)
    snaps = _drive(
        _integrations_fixtures(_github_state(), responses={_REFRESH_PATH: shrunk}),
        [
            ["click", "Integrações"],
            ["click", "Usar acme-org/api na migração"],
            ["click", "Atualizar catálogo"],
            ["snapshot", "dropped"],
        ],
    )
    dropped = snaps["dropped"]
    assert "acme-org/api não está no catálogo atual do GitHub App" in dropped["text"]
    assert {"label": "Migrar repositório", "disabled": True} in dropped["buttons"]
    assert dropped["calls"] == [{"path": _REFRESH_PATH, "method": "POST", "body": {}}]
    assert [_SOURCE_NAME, "integrations"] in dropped["invalidated"]
    assert all(call["path"] not in ("/workflows/migrate", "/workflows/launch") for call in dropped["calls"])


def test_integrations_and_migration_never_render_secret_inputs():
    src = PLUGIN_JS.read_text(encoding="utf-8")
    assert '"password"' not in src
    assert "type: \"password\"" not in src
    assert "upstream_url" not in src
    assert "allowlist" not in src.lower()
    assert 'ctx.rest("/integrations/github")' in src
    assert f'"{_REFRESH_PATH}"' in src
    assert src.count(_SETUP_COMMAND) == 1

    steps = [
        ["click", "Integrações"],
        ["snapshot", "tab"],
        ["click", "Fluxo & Sandboxes"],
        ["click", "GitHub privado"],
        ["snapshot", "migration"],
    ]
    for state in (_github_state(), _github_state(status="not_configured", repositories=[])):
        snaps = _drive(_integrations_fixtures(state), steps)
        for name in ("tab", "migration"):
            for placeholder in snaps[name]["placeholders"]:
                assert not re.search(r"token|chave|senha|secret|password|private key|pem", placeholder, re.I), placeholder


def test_launcher_rejects_external_urls_and_hides_migration_without_forgejo():
    steps = [
        ["click", "Fluxo & Sandboxes"],
        ["type", "acme/api", _SOURCE_URL],
        ["type", "Ex.: Expor /healthz", "Onboard"],
        ["snapshot", "url"],
    ]
    snap = _drive(_flow_fixtures(), steps)["url"]
    assert {"label": "Lançar trilha", "disabled": True} in snap["buttons"]
    assert "migre-o primeiro" in snap["text"]

    github = _drive(_flow_fixtures("github"), steps)["url"]
    assert "Migrar repositório externo" not in github["text"]
    assert "Use owner/repo de um repositório existente." in github["text"]


def test_monitor_tab_source_health_grouping_and_triage_operations():
    warnings = [{"kind": "warning_event", "summary": f"warning-{i}", "fingerprint": f"fp_w{i}", "namespace": "products"} for i in range(7)]
    drift = {"kind": "argocd_drift", "summary": "Argo api-staging: OutOfSync/Healthy", "fingerprint": "fp_a", "environment": "staging"}
    signals = {
        "sources": {
            "victoriametrics": {"available": False, "error": "connection refused"},
            "argocd": {"available": True, "applications": [{}, {}], "anomalies": [{}]},
            "events": {"available": True, "events": [{}] * 7},
            "renovate_jobs": {"available": True, "jobs": {"cronjobs": [{}], "active": 1, "succeeded": 4, "failed": []}},
            "github": {"available": True, "pull_requests": []},
        },
        "findings": [drift, *warnings],
    }
    run = {
        "dry_run": True,
        "active_anomalies": [drift, *warnings],
        "routine_dispatches": [],
        "informational_prs": [],
        "planned_actions": [{"action": "consolidated_triage", "fingerprint": "d1", "count": 8}],
    }
    snaps = _drive(
        {"overview": {}, "attention": {"needs_you": []}, "monitor": signals, "__responses__": {"/monitor/run": run}},
        [
            ["click", "Monitor"],
            ["snapshot", "initial"],
            ["click", "Mostrar mais 2"],
            ["snapshot", "expanded"],
            ["click", "Dry-run Monitor"],
            ["snapshot", "dry"],
            ["click", "Rodar triagem"],
            ["snapshot", "real"],
        ],
    )
    text = snaps["initial"]["text"]
    for needle in (
        "Monitor → Plan (8 sinal(is))",
        "4/5",
        "1 indisponível(is)",
        "connection refused",
        "2 aplicação(ões) · 1 com anomalia",
        "1 CronJob(s) · 1 ativo(s) · 4 ok · 0 falha(s)",
        "Eventos Warning K8s",
        "Drift / saúde Argo CD",
        "warning-4",
    ):
        assert needle in text, needle
    # Largest group first, capped until expanded; an offline source has no count.
    assert text.index("Eventos Warning K8s") < text.index("Drift / saúde Argo CD")
    assert "warning-5" not in text
    assert "warning-6" in snaps["expanded"]["text"]
    assert "VictoriaMetrics | indisponível | — |" in text

    assert "• Criar cartão de triagem consolidado (8 sinal(is))" in snaps["dry"]["text"]
    assert [(c["path"], c["body"]) for c in snaps["real"]["calls"]] == [
        ("/monitor/run", {"dry_run": True}),
        ("/monitor/run", {"dry_run": False}),
    ]


def test_monitor_without_findings_reports_incomplete_coverage_and_keeps_triage():
    base = {"overview": {}, "attention": {"needs_you": []}}
    steps = [["click", "Monitor"], ["snapshot", "monitor"]]

    partial = _drive({**base, "monitor": {"sources": {"events": {"available": False, "error": "no kubeconfig"}}, "findings": []}}, steps)
    assert "o resultado está incompleto" in partial["monitor"]["text"]
    assert "Nenhuma anomalia ativa" not in partial["monitor"]["text"]

    missing = _drive(base, steps)["monitor"]
    assert "Nenhuma anomalia ativa" not in missing["text"]
    assert {"label": "Rodar triagem", "disabled": False} in missing["buttons"]


def test_monitor_distinguishes_unconfigured_empty_and_partial_sources():
    fixtures = {"overview": {}, "attention": {"needs_you": []}, "monitor": {
        "sources": {
            "victoriametrics": {"available": True, "status": "no_data"},
            "argocd": {"available": False, "status": "not_configured", "error": "observer not configured"},
            "events": {"available": True, "status": "degraded", "events": []},
            "renovate_jobs": {"available": True, "status": "no_data", "jobs": {}},
            "github": {"available": True, "status": "ok", "pull_requests": []},
        }, "findings": [],
    }}
    text = _drive(fixtures, [["click", "Monitor"], ["snapshot", "monitor"]])["monitor"]["text"]
    assert "VictoriaMetrics | sem dados | — |" in text
    assert "Argo CD | não configurado | — |" in text
    assert "K8s Events | parcial |" in text
    assert "o resultado está incompleto" in text
    assert "Nenhuma anomalia ativa" not in text


def test_global_board_selector_scopes_tabs_and_sets_default():
    overview = {"current_board": "demo", "selected_board": "demo", "boards": [{"slug": "demo"}, {"slug": "sampleapp"}]}
    fixtures = {
        "overview": overview,
        "attention": {"needs_you": []},
        "metrics": {},
        "__record_queries__": True,
    }
    steps = [
        ["snapshot", "initial"],
        ["select", "Selecionar board", "sampleapp"],
        ["snapshot", "selected"],
        ["click", "Métricas DORA+Sec"],
        ["snapshot", "metrics"],
        ["click", "Definir como default"],
        ["snapshot", "saved"],
    ]
    snaps = _drive(fixtures, steps)
    assert "demo (default)" in snaps["initial"]["text"]
    assert "Atenção & Decisões" in snaps["initial"]["text"]
    assert "Board default" in snaps["initial"]["text"]
    assert not [b for b in snaps["initial"]["buttons"] if b["label"] == "Definir como default"]
    assert "Default: demo" in snaps["selected"]["text"]
    paths = [c["path"] for c in snaps["metrics"]["calls"]]
    for path in ("/overview?board=sampleapp", "/attention?board=sampleapp", "/metrics?board=sampleapp"):
        assert path in paths, path
    assert snaps["saved"]["calls"].count({"path": "/workflows/boards/switch", "method": "POST", "body": {"slug": "sampleapp"}}) == 1
    assert any("sampleapp" in n["message"] for n in snaps["saved"]["notices"])


def test_attention_renders_instruction_write_approval_actions():
    fixtures = {
        "overview": {"current_board": "demo", "selected_board": "demo", "boards": [{"slug": "demo"}]},
        "attention": {
            "board": "demo",
            "needs_you": [
                {
                    "task_id": "t_inst",
                    "board": "demo",
                    "title": "Onboarding: App",
                    "status": "blocked",
                    "category": "needs_decision",
                    "decision_kind": "instruction_write_approval",
                    "question": "Solicito autorização para editar AGENTS.md.",
                    "requested_instruction_targets": ["AGENTS.md"],
                    "recommendation": {
                        "action": "unblock",
                        "label": "Autorizar AGENTS.md & retomar",
                        "allow_instruction_write": ["AGENTS.md"],
                    },
                }
            ],
            "parked_queue": [],
            "factory_defects": [],
            "line_health": {},
        },
    }
    res = _run_node(fixtures)
    joined = "\n".join(res["texts"])
    assert "Autorizar instrução" in joined
    assert "Autorizar AGENTS.md & retomar" in joined
    assert "Destravar sem autorizar" in joined
