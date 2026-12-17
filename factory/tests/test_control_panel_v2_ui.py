"""Unit and Node ESM render tests for the Entrega 2 Control Panel v2 UI (`desktop/plugin.js`)."""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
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
            "overview": base_overview,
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
        "Definir como ativo",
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
export const host = { navigate: () => {}, notify: () => {}, notifyError: () => {} };
export const useMutation = ({ mutationFn, onSuccess }) => {
  const run = (vars) => {
    const res = mutationFn(vars);
    if (onSuccess) onSuccess(res, vars);
    return res;
  };
  return { mutate: run, mutateAsync: (vars) => Promise.resolve(run(vars)), isPending: false };
};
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

const regs = [];
mod.default.register({
  source: "plugin:aitown-governance",
  registerMany: (arr) => regs.push(...arr),
  rest: (path, options) => {
    globalThis.__CALLS__.push({ path, method: (options && options.method) || "GET", body: (options && options.body) || null });
    return (globalThis.__FIX__.__responses__ || {})[path] || {};
  },
});
const pageContrib = regs.find((r) => r.id === "page");

function collect() {
  const texts = [];
  const clicks = [];
  const inputs = [];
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
    if (typeof props.onClick === "function") {
      const lbl = typeof props.children === "string" ? props.children : (Array.isArray(props.children) ? props.children.filter((x) => typeof x === "string").join(" ") : "");
      clicks.push({ label: lbl, onClick: props.onClick, disabled: Boolean(props.disabled) });
    }
    if (typeof props.onChange === "function" && props.placeholder) {
      inputs.push({ placeholder: props.placeholder, value: props.value, onChange: props.onChange });
    }
    for (const k of ["children", "title", "subtitle", "description", "confirmLabel", "right", "value"]) {
      walk(props[k], depth + 1, `${path}:${k}`);
    }
  }
  walk(pageContrib.render(), 0, "root");
  return { texts, clicks, inputs };
}

// Effects set state while rendering, so settle with one pass before reading.
function settle() { collect(); return collect(); }

const snapshots = {};
for (const [op, a, b] of JSON.parse(process.env.STEPS)) {
  const snap = settle();
  if (op === "click") {
    const target = snap.clicks.find((c) => c.label === a);
    if (!target) throw new Error("Button not found: " + a + " in " + JSON.stringify(snap.clicks.map((c) => c.label)));
    if (target.disabled) throw new Error("Button disabled: " + a);
    target.onClick();
  } else if (op === "type") {
    const target = snap.inputs.find((i) => i.placeholder === a);
    if (!target) throw new Error("Input not found: " + a + " in " + JSON.stringify(snap.inputs.map((i) => i.placeholder)));
    target.onChange({ target: { value: b } });
  } else if (op === "snapshot") {
    snapshots[a] = {
      text: snap.texts.join(" | "),
      buttons: snap.clicks.map((c) => ({ label: c.label, disabled: c.disabled })),
      values: snap.inputs.map((i) => i.value),
      calls: [...globalThis.__CALLS__],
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
    migrate_call = {"path": "/workflows/migrate", "method": "POST", "body": {"source_url": _SOURCE_URL, "source_auth": "none"}}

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


def test_migration_sends_private_github_mode_and_never_launches_onboarding():
    snaps = _drive(
        _flow_fixtures(),
        [
            ["click", "Fluxo & Sandboxes"],
            ["click", "GitHub privado"],
            ["type", _MIGRATE_INPUT, f" {_SOURCE_URL} "],
            ["click", "Migrar repositório"],
            ["snapshot", "migrated"],
        ],
    )
    migrated = snaps["migrated"]
    assert migrated["calls"] == [
        {"path": "/workflows/migrate", "method": "POST", "body": {"source_url": _SOURCE_URL, "source_auth": "github"}}
    ]
    assert all(call["path"] != "/workflows/launch" for call in migrated["calls"])
    assert "Nenhum cartão foi criado" in migrated["text"]


def test_migration_private_github_rejects_wrong_host_and_credentials():
    steps = [
        ["click", "Fluxo & Sandboxes"],
        ["click", "GitHub privado"],
        ["type", _MIGRATE_INPUT, "https://gitlab.com/owner/repo"],
        ["snapshot", "wrong_host"],
        ["type", _MIGRATE_INPUT, "https://token@github.com/owner/repo"],
        ["snapshot", "userinfo"],
        ["type", _MIGRATE_INPUT, "http://github.com/owner/repo"],
        ["snapshot", "http"],
        ["click", "Repositório público"],
        ["type", _MIGRATE_INPUT, "https://gitlab.com/owner/repo"],
        ["snapshot", "public_other_host"],
    ]
    snaps = _drive(_flow_fixtures(), steps)
    disabled = {"label": "Migrar repositório", "disabled": True}
    for name in ("wrong_host", "userinfo", "http"):
        assert disabled in snaps[name]["buttons"], name
        assert snaps[name]["calls"] == [], name
    assert "aceita apenas URLs HTTPS de github.com" in snaps["wrong_host"]["text"]
    assert "Não inclua credenciais na URL" in snaps["userinfo"]["text"]
    assert "Use uma URL HTTPS" in snaps["http"]["text"]
    # Public mode keeps allowing any HTTPS host.
    assert {"label": "Migrar repositório", "disabled": False} in snaps["public_other_host"]["buttons"]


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
