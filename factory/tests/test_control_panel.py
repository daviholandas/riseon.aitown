"""Tests for the AI Town Factory Control Panel backend and UI bundles."""
from __future__ import annotations

import base64
import importlib.util
import json
import os
import re
import shutil
import subprocess
import sys
import time
from pathlib import Path

import pytest
import yaml

REPO = Path(__file__).resolve().parents[1]
PLUGIN_DIR = REPO / "plugin"
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

from plugin import control_panel as cp  # noqa: E402
from plugin import tools as plugin_tools  # noqa: E402
from plugin.policy import engine as policy_engine  # noqa: E402


class FakeKanban:
    def __init__(self):
        self.current = "default"
        self.boards = [{"slug": "default", "name": "Default", "description": ""}]
        self.cards: list[dict] = []
        self.events: list[dict] = []
        self.next_id = 1
        self.dispatch_calls: list[dict] = []

    def list_boards(self):
        out = []
        for b in self.boards:
            snap = self.snapshot(board=b["slug"])
            out.append({**b, "counts": snap["counts"], "total_tasks": sum(snap["counts"].values())})
        return self.current, out

    def switch_board(self, slug: str) -> str:
        if not any(b["slug"] == slug for b in self.boards):
            raise FileNotFoundError(slug)
        self.current = slug
        return slug

    def create_board(self, slug: str, name=None, description=None, switch=False):
        meta = {"slug": slug, "name": name or slug, "description": description or ""}
        self.boards.append(meta)
        if switch:
            self.current = slug
        return {"board": meta, "current": self.current}

    def snapshot(self, board=None):
        target = board or self.current
        board_cards = [c for c in self.cards if c["board"] == target]
        counts = {"triage": 0, "todo": 0, "ready": 0, "running": 0, "review": 0, "blocked": 0, "done": 0}
        for c in board_cards:
            counts[c["status"]] = counts.get(c["status"], 0) + 1
        return {
            "board": target,
            "current_board": self.current,
            "counts": counts,
            "tasks": board_cards,
            "active_workers": [],
        }

    def create_card(
        self,
        *,
        title,
        body=None,
        assignee=None,
        priority=1,
        parents=(),
        triage=False,
        blocked=False,
        board=None,
        repo=None,
        goal_mode=None,
        goal_max_turns=None,
        workflow_template_id=None,
        current_step_key=None,
    ):
        target = board or self.current
        cid = str(self.next_id)
        self.next_id += 1
        card = {
            "id": cid,
            "title": title,
            "body": body,
            "assignee": assignee,
            "priority": priority,
            "parents": list(parents),
            "status": "blocked" if blocked else ("triage" if triage else "ready"),
            "board": target,
            "created_at": "2026-11-22T00:00:00Z",
        }
        if repo:
            card["completion_contract"] = repo
        if goal_mode is not None:
            card["goal_mode"] = goal_mode
        if goal_max_turns is not None:
            card["goal_max_turns"] = goal_max_turns
        if workflow_template_id is not None:
            card["workflow_template_id"] = workflow_template_id
        if current_step_key is not None:
            card["current_step_key"] = current_step_key
        self.cards.append(card)
        return card

    def transition_card(self, *, task_id, action, note=None, board=None, actor="operator"):
        target = board or self.current
        card = next((c for c in self.cards if c["id"] == task_id and c["board"] == target), None)
        if card is None:
            raise KeyError(task_id)
        card["last_actor"] = actor
        if note:
            card.setdefault("comments", []).append({"author": actor, "body": note})
        promoted = 0
        if action in {"approve_gate", "complete"}:
            unmet = [pid for pid in card.get("parents") or [] if next((p["status"] for p in self.cards if p["id"] == pid), "done") != "done"]
            if unmet:
                raise ValueError(f"dependências pendentes: {unmet}")
            card["status"] = "done"
            for other in self.cards:
                if other["board"] == target and other["status"] == "todo":
                    other_unmet = [pid for pid in other.get("parents") or [] if next((p["status"] for p in self.cards if p["id"] == pid), "done") != "done"]
                    if not other_unmet:
                        other["status"] = "ready"
                        promoted += 1
        elif action == "unblock":
            unmet = [pid for pid in card.get("parents") or [] if next((p["status"] for p in self.cards if p["id"] == pid), "done") != "done"]
            card["status"] = "ready" if not unmet else "todo"
        elif action == "promote":
            card["status"] = "ready"
        elif action == "request_review":
            card["status"] = "review"
            card["assignee"] = "reviewer"
            self.events.append({"task_id": task_id, "kind": "review_requested", "payload": {"reviewer": "reviewer"}})
        elif action == "request_changes":
            card["status"] = "ready"
            card["assignee"] = "engineer"
            self.events.append({"task_id": task_id, "kind": "changes_requested", "payload": {"reason": note}})
        return {"board": target, "action": action, "actor": actor, "promoted_dependents": promoted, "card": card}

    def _card(self, board, task_id):
        card = next((c for c in self.cards if c["id"] == task_id and c["board"] == board), None)
        if card is None:
            raise KeyError(task_id)
        return card

    def find_card_by_key(self, *, board, idempotency_key):
        for c in reversed(self.cards):
            if c["board"] == board and c.get("idempotency_key") == idempotency_key and c["status"] != "archived":
                return {"id": c["id"], "title": c["title"], "status": c["status"], "board": board}
        return None

    def create_idempotent_card(self, *, board, idempotency_key, title, body=None, assignee=None, priority=1, triage=False):
        found = self.find_card_by_key(board=board, idempotency_key=idempotency_key)
        if found is not None:
            return {**found, "assignee": assignee, "created": False}
        card = self.create_card(title=title, body=body, assignee=assignee, priority=priority, triage=triage, board=board)
        card["idempotency_key"] = idempotency_key
        return {"id": card["id"], "title": title, "status": card["status"], "assignee": assignee, "board": board, "created": True}

    def has_comment(self, *, board, task_id, contains):
        return any(contains in str(c.get("body") or "") for c in self._card(board, task_id).get("comments") or [])

    def count_comments(self, *, board, task_id, contains):
        return sum(contains in str(c.get("body") or "") for c in self._card(board, task_id).get("comments") or [])

    def add_comment_once(self, *, board, task_id, marker, body, author="factory-routing"):
        if self.has_comment(board=board, task_id=task_id, contains=marker):
            return False
        self._card(board, task_id).setdefault("comments", []).append({"author": author, "body": body})
        return True

    def list_comments(self, *, board=None, task_id):
        target = board or self.current
        return list(self._card(target, task_id).get("comments") or [])

    def list_events(self, *, board=None, task_id):
        return [ev for ev in self.events if str(ev.get("task_id")) == str(task_id)]

    def add_comment(self, *, board=None, task_id, body, author="meso-loop"):
        target = board or self.current
        self._card(target, task_id).setdefault("comments", []).append({"author": author, "body": body})

    def block_card(self, *, board=None, task_id, reason, kind="needs_input", note=None, actor="meso-loop"):
        target = board or self.current
        card = self._card(target, task_id)
        if note:
            card.setdefault("comments", []).append({"author": actor, "body": note})
        card["status"] = "blocked"
        card["block_kind"] = kind
        card["blocked_reason"] = reason
        card["last_failure_error"] = reason
        return {"board": target, "card": card}

    def requeue_to_engineer(self, *, board=None, task_id, note=None, actor="meso-loop"):
        target = board or self.current
        card = self._card(target, task_id)
        if note:
            card.setdefault("comments", []).append({"author": actor, "body": note})
        card["status"] = "ready"
        card["assignee"] = "engineer"
        card["block_kind"] = None
        card["blocked_reason"] = None
        card["last_failure_error"] = None
        return {"board": target, "card": card}

    def park_ci_pending(self, *, board=None, task_id, note, actor="meso-loop"):
        target = board or self.current
        card = self._card(target, task_id)
        card.setdefault("comments", []).append({"author": actor, "body": note})
        card["status"] = "scheduled"
        card["scheduled_until"] = None
        card["assignee"] = "engineer"
        return True

    def dispatch_once(self, *, dry_run=False, board=None, kanban_cfg=None):
        call = {"dry_run": dry_run, "board": board or self.current, "kanban_cfg": kanban_cfg}
        self.dispatch_calls.append(call)
        return {"spawned": 0 if dry_run else 1, "dry_run": dry_run}


def _fake_jwt(exp_ts: int) -> str:
    hdr = base64.urlsafe_b64encode(b'{"alg":"RS256"}').rstrip(b"=").decode()
    pay = base64.urlsafe_b64encode(json.dumps({"sub": "system:serviceaccount:kube-system:obs", "exp": exp_ts}).encode()).rstrip(b"=").decode()
    return f"{hdr}.{pay}.sigtokenVALUE"


def _make_ctx(tmp_path: Path, *, kanban=None, runner=None) -> cp.FactoryContext:
    home = tmp_path / "hermes-home"
    (home / "memory").mkdir(parents=True)
    (home / "profiles" / "architect-lead").mkdir(parents=True)
    (home / "profiles" / "engineer").mkdir(parents=True)
    (home / "profiles" / "reviewer").mkdir(parents=True)
    home_kanban = yaml.safe_load((REPO / "config" / "home.yaml").read_text(encoding="utf-8")).get("kanban") or {}
    (home / "config.yaml").write_text(
        yaml.safe_dump({
            "model": {"provider": "openai-codex", "default": "gpt-6.1-sol"},
            "kanban": home_kanban,
            "unrelated_setting": "keep-me",
        }, sort_keys=False),
        encoding="utf-8",
    )
    (home / "profiles" / "architect-lead" / "config.yaml").write_text(
        yaml.safe_dump({
            "model": {"provider": "openai-codex", "default": "gpt-6.1-sol"},
            "plugins": {
                "enabled": ["aitown-governance", "holographic"],
                "disabled": ["snyk"],
                "hermes-memory-store": {
                    "db_path": str(home / "memory" / "factory_memory.db"),
                    "scope": "profile",
                    "embeddings": "off",
                    "rerank": "off",
                },
            },
            "terminal": {"backend": "local", "cwd": "/workspaces"},
            "memory": {"provider": "holographic"},
        }, sort_keys=False),
        encoding="utf-8",
    )
    (home / "profiles" / "architect-lead" / ".env").write_text(
        "TELEGRAM_BOT_TOKEN=secret-tg-token-123\nGITHUB_TOKEN=ghp_superSecretTokenValue\n",
        encoding="utf-8",
    )
    (home / "profiles" / "engineer" / "config.yaml").write_text(
        yaml.safe_dump({
            "model": {"provider": "openai-codex", "default": "gpt-6.1-sol"},
            "terminal": {"backend": "aitown-sandbox"},
            "security": {"protected_instruction_files": False},
            "plugins": {"enabled": ["aitown-governance"]},
        }, sort_keys=False),
        encoding="utf-8",
    )
    (home / "profiles" / "reviewer" / "config.yaml").write_text(
        yaml.safe_dump({
            "model": {"provider": "openai-codex", "default": "gpt-6.1-sol"},
            "terminal": {"backend": "aitown-sandbox"},
            "security": {"protected_instruction_files": True},
        }, sort_keys=False),
        encoding="utf-8",
    )
    kube_dir = tmp_path / "kube"
    kube_dir.mkdir()
    obs_kc = kube_dir / "observer.yaml"
    obs_kc.write_text(
        yaml.safe_dump({
            "apiVersion": "v1",
            "kind": "Config",
            "users": [{"name": "obs", "user": {"token": _fake_jwt(int(time.time()) + 86400 * 30)}}],
        }),
        encoding="utf-8",
    )
    ws_dir = tmp_path / "workspaces"
    (ws_dir / "sample-app").mkdir(parents=True)
    tc_dir = tmp_path / "toolchains"
    (tc_dir / "mise").mkdir(parents=True)

    return cp.FactoryContext(
        hermes_root=home,
        governance_repo_dir=REPO,
        policy_dir=PLUGIN_DIR / "policy",
        workspaces_dir=ws_dir,
        toolchains_dir=tc_dir,
        kube_dir=kube_dir,
        kanban_backend=kanban or FakeKanban(),
        runner=runner or (lambda *a, **kw: subprocess.CompletedProcess(a[0], 0, "bubblewrap 1.5.3\n", "")),
    )


def _add_template(ctx, template):
    data = yaml.safe_load(ctx.panel_config_path.read_text(encoding="utf-8"))
    data["workflow_templates"].append(template)
    ctx.panel_config_path = ctx.hermes_root / "panel-test.yaml"
    ctx.panel_config_path.write_text(yaml.safe_dump(data), encoding="utf-8")


def test_dispatcher_pause_persistence_and_noop(tmp_path):
    ctx = _make_ctx(tmp_path)
    original = yaml.safe_load(ctx.root_config_path.read_text(encoding="utf-8"))
    initial = bool(original["kanban"]["dispatch_in_gateway"])
    result = cp.set_dispatcher_paused(ctx, paused=initial)
    assert result["dispatcher"]["dispatch_in_gateway"] is not initial
    assert result["restart_required"] is True
    raw = yaml.safe_load(ctx.root_config_path.read_text(encoding="utf-8"))
    original["kanban"]["dispatch_in_gateway"] = not initial
    assert raw == original
    before = ctx.root_config_path.read_bytes()
    mtime = ctx.root_config_path.stat().st_mtime_ns
    assert cp.set_dispatcher_paused(ctx, paused=initial)["restart_required"] is False
    assert ctx.root_config_path.read_bytes() == before
    assert ctx.root_config_path.stat().st_mtime_ns == mtime
    assert cp.set_dispatcher_paused(ctx, paused=not initial)["restart_required"] is True
    with pytest.raises(ValueError):
        cp.set_dispatcher_paused(ctx, paused="false")


def test_panel_config_validation_and_links(tmp_path, monkeypatch):
    ctx = _make_ctx(tmp_path)
    monkeypatch.setattr(cp.fp, "observer_available", lambda: False)
    config = cp.load_panel_config(ctx)
    assert [t["id"] for t in config["workflow_templates"]] == [
        "routine-fix", "feature-slice", "architecture-initiative", "repo-onboarding", "baseline-remediation"
    ]
    assert config["tracked_repos"] == []
    for result in (cp.get_workflows(ctx), cp.get_agents(ctx), cp.get_governance(ctx), cp.get_delivery(ctx)):
        assert result["config_pr_links"] == cp.CONFIG_PR_LINKS
    ctx.panel_config_path = tmp_path / "panel.yaml"
    config["tracked_repos"] = ["example-org/sample-app"]
    ctx.panel_config_path.write_text(yaml.safe_dump(config), encoding="utf-8")
    assert cp.load_panel_config(ctx)["tracked_repos"] == ["example-org/sample-app"]
    config["tracked_repos"] = []
    ctx.panel_config_path.write_text(yaml.safe_dump(config), encoding="utf-8")
    assert cp.load_panel_config(ctx)["tracked_repos"] == []
    config["tracked_repos"] = ["invalid repo"]
    ctx.panel_config_path.write_text(yaml.safe_dump(config), encoding="utf-8")
    with pytest.raises(ValueError):
        cp.load_panel_config(ctx)
    ctx.panel_config_path.write_text("workflow_templates: invalid\ntracked_repos: []\n", encoding="utf-8")
    with pytest.raises(ValueError):
        cp.load_panel_config(ctx)


def test_canonical_policy_ignores_runtime_override_and_fails_closed(tmp_path, monkeypatch):
    ctx = _make_ctx(tmp_path)
    base = policy_engine.Policy.load(ctx.policy_dir)
    override = ctx.hermes_root / "factory-control-overrides.yaml"
    override.write_text("policy:\n  defaults:\n    routine_max_changed_lines: 9999\n", encoding="utf-8")
    monkeypatch.setenv("RISEON_FACTORY_OVERRIDES", str(override))
    assert cp.get_governance(ctx)["effective_digest"] == base.digest
    policy_dir = tmp_path / "policy"
    policy_dir.mkdir()
    (policy_dir / "projects.yaml").write_text("version: 999\n", encoding="utf-8")
    ctx.policy_dir = policy_dir
    with pytest.raises(policy_engine.PolicyError):
        cp._card_policy(ctx)


def test_workflow_templates_and_sequential_launch(tmp_path):
    fake_kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)
    (ctx.hermes_root / "profiles" / ".deleted").mkdir(parents=True, exist_ok=True)

    wf = cp.get_workflows(ctx)
    assert wf["worker_profiles"] == ["engineer", "reviewer"]
    assert ".deleted" not in wf["worker_profiles"]
    assert len(wf["templates"]) >= 4

    _add_template(
        ctx,
        {
            "id": "custom-flow",
            "name": "Custom Flow",
            "description": "Dois passos",
            "steps": [
                {"id": "s1", "title": "Build: {summary}", "assignee": "engineer", "priority": 2, "depends_on_previous": False, "instructions": "{repo}\n{description}"},
                {"id": "s2", "title": "Review: {summary}", "assignee": "reviewer", "priority": 2, "depends_on_previous": True, "instructions": "Check {summary}"},
            ],
        },
    )
    assert any(t["id"] == "custom-flow" for t in cp.get_workflows(ctx)["templates"])

    launched = cp.launch_workflow(
        ctx,
        template_id="custom-flow",
        summary="Healthcheck endpoint",
        repo="example-org/infra-app",
        description="Add /healthz",
        auto_dispatch=True,
    )
    assert len(launched["cards"]) == 2
    c1, c2 = launched["cards"]
    assert c1["parents"] == []
    assert c2["parents"] == [c1["id"]]
    assert c2["assignee"] == "reviewer"
    assert len(fake_kb.dispatch_calls) == 1



def test_governance_classify_and_drift(tmp_path):
    ctx = _make_ctx(tmp_path)
    eng_path = ctx.profile_dir("engineer") / "config.yaml"
    eng = yaml.safe_load(eng_path.read_text(encoding="utf-8"))
    eng.setdefault("terminal", {})["backend"] = "aitown-sandbox"
    eng_path.write_text(yaml.safe_dump(eng), encoding="utf-8")
    gov0 = cp.get_governance(ctx)
    assert gov0["drift"]["drifted_count"] == 0
    cfg_path = ctx.profile_dir("architect-lead") / "config.yaml"
    cfg = yaml.safe_load(cfg_path.read_text(encoding="utf-8"))
    cfg["model"]["default"] = "gpt-6.1-terra"
    cfg_path.write_text(yaml.safe_dump(cfg), encoding="utf-8")
    gov1 = cp.get_governance(ctx)
    assert gov1["drift"]["drifted_count"] >= 1
    assert any(i["key"] == "architect-lead.model.default" and i["drifted"] for i in gov1["drift"]["items"])
    eng["security"] = {"protected_instruction_files": True}
    eng_path.write_text(yaml.safe_dump(eng), encoding="utf-8")
    gov2 = cp.get_governance(ctx)
    assert any(i["key"] == "engineer.security.protected_instruction_files" and i["drifted"] for i in gov2["drift"]["items"])
    assert gov1["effective_digest"] == policy_engine.Policy.load(ctx.policy_dir).digest
    assert "policy_overrides" not in gov1 and "overrides_path" not in gov1

    klass = cp.simulate_classify(
        ctx,
        repo="example-org/infra-app",
        paths=["docs/README.md"],
        additions=120,
        deletions=10,
    )
    assert klass["risk"] == "routine"
    assert klass["known_project_override"] is False



def test_secrets_and_raw_tokens_never_exposed(tmp_path, monkeypatch):
    ctx = _make_ctx(tmp_path)
    monkeypatch.setattr(cp.fp, "observer_available", lambda: False)
    probe_token = "ghp_" + "SyntheticTokenForRedactionOnly0"

    def reject_probe(*args, **kwargs):
        raise OSError(f"Authorization: Bearer {probe_token}")
    monkeypatch.setattr(cp.urllib.request, "urlopen", reject_probe)
    agents_json = json.dumps(cp.get_agents(ctx))
    assert "secret-tg-token-123" not in agents_json
    assert "ghp_superSecretTokenValue" not in agents_json
    assert "sigtokenVALUE" not in agents_json

    lead_info = next(p for p in cp.get_agents(ctx)["profiles"] if p["name"] == "architect-lead")
    assert lead_info["env_readiness"]["TELEGRAM_BOT_TOKEN"] is True
    assert lead_info["env_readiness"]["GITHUB_TOKEN"] is True
    assert "RISEON_GITHUB_TOKEN" in cp.PROFILE_ENV_EXPECTED_KEYS["engineer"]

    probes_res = cp.run_probes(ctx)
    assert probes_res["probes"]["holographic"]["ok"] is True
    probes_json = json.dumps(probes_res)
    assert "secret-tg-token-123" not in probes_json
    assert probe_token not in probes_json
    assert "sigtokenVALUE" not in probes_json


def test_delivery_and_workspaces_readers(tmp_path, monkeypatch):
    monkeypatch.setattr(cp.fp, "observer_available", lambda: False)
    orig_which = shutil.which
    monkeypatch.setattr(cp.shutil, "which", lambda name: "/usr/local/bin/mise" if name == "mise" else orig_which(name))
    def fake_runner(cmd, **kw):
        if "rev-parse" in cmd:
            return subprocess.CompletedProcess(cmd, 0, "main\n", "")
        if "status" in cmd:
            return subprocess.CompletedProcess(cmd, 0, " M foo.py\n", "")
        if "log" in cmd:
            return subprocess.CompletedProcess(cmd, 0, "abc1234|feat: init|2026-11-22T10:00:00Z\n", "")
        if "mise" in cmd[0]:
            return subprocess.CompletedProcess(cmd, 0, json.dumps({"python": [{"version": "3.14.9", "active": True, "installed": True}]}), "")
        return subprocess.CompletedProcess(cmd, 0, "", "")

    ctx = _make_ctx(tmp_path, runner=fake_runner)
    cfg = cp.load_panel_config(ctx)
    cfg["tracked_repos"] = ["example-org/sample-app"]
    ctx.panel_config_path = tmp_path / "panel.yaml"
    ctx.panel_config_path.write_text(yaml.safe_dump(cfg), encoding="utf-8")
    deliv = cp.get_delivery(ctx)
    assert deliv["github_configured"] is True
    assert deliv["tracked_repos"] == ["example-org/sample-app"]

    ws = cp.get_workspaces(ctx)
    assert len(ws["workspaces"]) == 1
    assert ws["workspaces"][0]["name"] == "sample-app"
    assert len(ws["toolchains"]) == 1
    assert ws["mise_tools_grouped"] == [
        {
            "tool": "python",
            "active_version": "3.14.9",
            "active": True,
            "installed_count": 1,
            "versions": [{"tool": "python", "version": "3.14.9", "active": True, "installed": True}],
        }
    ]


def test_manifest_is_backend_only_and_web_frontend_is_retired():
    manifest = json.loads((PLUGIN_DIR / "dashboard" / "manifest.json").read_text(encoding="utf-8"))
    assert manifest["name"] == "aitown-governance"
    assert manifest["tab"] == {"path": "/factory", "hidden": True}
    assert manifest["api"] == "plugin_api.py"
    assert manifest["slots"] == []
    assert manifest["entry"] is None and manifest["css"] is None
    assert tuple(int(x) for x in manifest["version"].split(".")) >= (0, 4, 0)
    # Allowed Lucide icons in Hermes web/src/App.tsx ICON_MAP
    assert manifest["icon"] in {"Cpu", "Activity", "Settings", "Shield", "Wrench", "Package", "Terminal", "Puzzle"}
    # UI oficial = Desktop + Telegram: o frontend Web duplicado foi aposentado, a API permanece
    assert not (PLUGIN_DIR / "dashboard" / "dist").exists()
    api_src = (PLUGIN_DIR / "dashboard" / "plugin_api.py").read_text(encoding="utf-8")
    assert "_verify_same_origin" in api_src and "X-Aitown-Actor" in api_src


def test_desktop_plugin_defines_devsecops_control_tower_views():
    desk_js = (PLUGIN_DIR / "desktop" / "plugin.js").read_text(encoding="utf-8")
    tabs_block = re.search(r"const TABS = \[(.*?)\];", desk_js, re.S).group(1)
    assert re.findall(r'id: "([a-z]+)"', tabs_block) == ["attention", "flow", "delivery", "monitor", "agents", "integrations", "metrics"]
    for label in (
        "Atenção & Decisões",
        "Fluxo & Sandboxes",
        "Entrega",
        "Monitor",
        "Agentes & Orçamentos",
        "Integrações",
        "Métricas DORA+Sec",
    ):
        assert label in tabs_block
    for track in ("routine-fix", "feature-slice", "architecture-initiative", "repo-onboarding", "baseline-remediation"):
        assert f'"{track}"' in desk_js
    for field in (
        "ci_fix_attempts",
        "review_rounds",
        "goal_mode",
        "goal_max_turns",
        "zero_touch_execution_rate_pct",
        "loop_convergence_rate_pct",
        "change_failure_rate_pct",
        "mttr_hours_median",
        "/workflows/cards/batch-action",
        "/sandboxes",
        "/budgets",
        "/monitor",
        "KANBAN_CARD_AREAS",
        "ConfirmDialog",
    ):
        assert field in desk_js, field
    assert '"staging"' in desk_js and '"production"' in desk_js
    # no duplicated Kanban board, no heuristic interview, and no browser prompt/confirm
    assert "interview" not in desk_js
    assert "window.prompt" not in desk_js and "window.confirm" not in desk_js


def test_manifest_and_ui_bundle_invariants():
    desk_js = (PLUGIN_DIR / "desktop" / "plugin.js").read_text(encoding="utf-8")
    imports = re.findall(r'from\s+["\']([^"\']+)["\']', desk_js)
    assert set(imports) <= {"@hermes/plugin-sdk", "react", "react/jsx-runtime"}
    # No hardcoded hex or rgb()/rgba() colors in desktop plugin
    assert not re.search(r"#[0-9a-fA-F]{3,8}\b", desk_js)
    assert not re.search(r"\brgba?\s*\(", desk_js)
    assert "ROUTES_AREA" in desk_js and "SIDEBAR_NAV_AREA" in desk_js and "STATUSBAR_AREAS" in desk_js

    # Standalone module import (simulating Hermes import_user_code without parent package)
    cp_src = (PLUGIN_DIR / "control_panel.py").read_text(encoding="utf-8")
    assert not re.search(r"^import yaml\b", cp_src, re.M)
    api_src = (PLUGIN_DIR / "dashboard" / "plugin_api.py").read_text(encoding="utf-8")
    assert "{profile}" not in api_src

    mod_name = "control_panel_standalone_smoke"
    spec = importlib.util.spec_from_file_location(mod_name, PLUGIN_DIR / "control_panel.py")
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    sys.modules[mod_name] = mod
    try:
        spec.loader.exec_module(mod)
        assert hasattr(mod, "FactoryContext")
    finally:
        sys.modules.pop(mod_name, None)


def test_control_panel_works_without_pyyaml_when_ruamel_present(tmp_path, monkeypatch):
    pytest.importorskip("ruamel.yaml")
    monkeypatch.setitem(sys.modules, "yaml", None)

    mod_name = "control_panel_ruamel_only_smoke"
    spec = importlib.util.spec_from_file_location(mod_name, PLUGIN_DIR / "control_panel.py")
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    sys.modules[mod_name] = mod
    try:
        spec.loader.exec_module(mod)
        ctx = _make_ctx(tmp_path)
        ov = mod.get_overview(ctx)
        assert "dispatcher_active" in ov
        ag = mod.get_agents(ctx)
        assert len(ag["profiles"]) == 3
        gov = mod.get_governance(ctx)
        assert gov["effective_digest"] == policy_engine.Policy.load(ctx.policy_dir).digest
    finally:
        sys.modules.pop(mod_name, None)


def test_desktop_plugin_parses_and_registers_as_real_esm():
    if shutil.which("node") is None:
        pytest.skip("node binary unavailable")
    script = """
import fs from "fs";
const src = fs.readFileSync(process.env.PLUGIN_PATH, "utf8");
const stubCode = `
export const Fragment = Symbol("Fragment");
export const jsx = (type, props) => ({ type, props });
export const jsxs = (type, props) => ({ type, props });
export const useEffect = () => {};
export const useMemo = (fn) => fn();
export const useState = (init) => [typeof init === "function" ? init() : init, () => {}];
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
export const useQuery = () => ({ data: undefined, isLoading: false, isError: false, isFetching: false });
export const useQueryClient = () => ({ invalidateQueries: () => {} });
export default {};
`;
const stubUrl = "data:text/javascript;base64," + Buffer.from(stubCode).toString("base64");
const rewritten = src
  .replace('"react/jsx-runtime"', JSON.stringify(stubUrl))
  .replace('"react"', JSON.stringify(stubUrl))
  .replace('"@hermes/plugin-sdk"', JSON.stringify(stubUrl));
const mod = await import("data:text/javascript;base64," + Buffer.from(rewritten).toString("base64"));
if (!mod.default || mod.default.id !== "aitown-governance") {
  throw new Error("invalid default export");
}
const regs = [];
mod.default.register({
  source: "plugin:aitown-governance",
  registerMany: (arr) => regs.push(...arr),
  rest: () => Promise.resolve({}),
});
const ids = regs.map((r) => r.id);
if (JSON.stringify(ids) !== JSON.stringify(["page", "nav", "statusbar", "kanban-badges", "palette-open", "palette-dispatch", "palette-monitor"])) {
  throw new Error("unexpected contribution ids: " + JSON.stringify(ids));
}
for (const r of regs) {
  if (typeof r.render === "function") {
    const out = r.render();
    if (out && typeof out.type === "function") out.type(out.props);
  }
}
"""
    env = dict(os.environ, PLUGIN_PATH=str(PLUGIN_DIR / "desktop" / "plugin.js"))
    proc = subprocess.run(["node", "--input-type=module", "-e", script], env=env, capture_output=True, text=True, check=False)
    assert proc.returncode == 0, proc.stderr + proc.stdout


_DEEP_RENDER_SCRIPT = r"""
import fs from "fs";
const src = fs.readFileSync(process.env.PLUGIN_PATH, "utf8");
const fixtures = JSON.parse(process.env.FIXTURES);
globalThis.__TAB__ = process.env.TAB;
globalThis.__FIX__ = fixtures;
const stubCode = `
export const Fragment = Symbol("Fragment");
export const jsx = (type, props) => ({ type, props });
export const jsxs = (type, props) => ({ type, props });
export const useEffect = () => {};
export const useMemo = (fn) => fn();
export const useState = (init) => [init === "attention" ? globalThis.__TAB__ : (typeof init === "function" ? init() : init), () => {}];
export const Badge = "Badge"; export const Button = "Button"; export const Checkbox = "Checkbox";
export const ConfirmDialog = "ConfirmDialog";
export const Dialog = "Dialog"; export const DialogContent = "DialogContent"; export const DialogDescription = "DialogDescription";
export const DialogFooter = "DialogFooter"; export const DialogHeader = "DialogHeader"; export const DialogTitle = "DialogTitle";
export const Input = "Input"; export const SearchField = "SearchField"; export const Textarea = "Textarea"; export const StatusDot = "StatusDot";
export const KANBAN_CARD_AREAS = { badges: "kanban.card.badges" };
export const PALETTE_AREA = "palette"; export const ROUTES_AREA = "routes"; export const SIDEBAR_NAV_AREA = "sidebar";
export const STATUSBAR_AREAS = { left: "sb.left", right: "sb.right" };
export const host = { navigate: () => {}, notify: () => {}, notifyError: () => {} };
export const useMutation = () => ({ mutate: () => {}, mutateAsync: () => Promise.resolve({}), isPending: false });
export const useQuery = ({ queryKey }) => ({ data: globalThis.__FIX__[queryKey[1]], isLoading: false, isError: false, isFetching: false, refetch: () => {} });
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
mod.default.register({ source: "plugin:aitown-governance", registerMany: (arr) => regs.push(...arr), rest: () => Promise.resolve({}) });
const texts = [];
function walk(node, depth) {
  if (depth > 200 || node == null || typeof node === "boolean") return;
  if (typeof node === "string" || typeof node === "number") { texts.push(String(node)); return; }
  if (Array.isArray(node)) { node.forEach((n) => walk(n, depth + 1)); return; }
  if (typeof node.type === "function") { walk(node.type(node.props || {}), depth + 1); return; }
  const props = node.props || {};
  for (const k of ["children", "title", "subtitle", "right", "value"]) walk(props[k], depth + 1);
}
for (const r of regs) if (typeof r.render === "function") walk(r.render(), 0);
process.stdout.write(JSON.stringify(texts));
"""


@pytest.mark.parametrize("tab,expected", [
    ("attention", ["Decisões pendentes (2)", "Loop no limite", "Aprovar spec/plano", "CI-fix 3/3", "Defeitos da factory (0)"]),
    ("flow", ["Sandboxes gVisor ao vivo (1/3)", "Lançar trilha DevSecOps", "Plan", "Operate", "CI-fix 1/3", "review 2/3", "on · 12 turnos", "feature-slice"]),
    ("delivery", ["Monitor → Plan", "Staging", "Production", "app-staging", "app-prod", "CI no head SHA exato"]),
    ("agents", ["Perfis da Factory", "architect-lead", "Orçamentos & Kill-Switch", "Modelos auxiliares (TRIAGE & Decompose)", "Probes ao vivo & Capabilities do executor"]),
    ("metrics", ["DORA + Sec", "Zero-Touch Execution", "Loop Convergence", "75%", "Distribuição Kanban", "Execuções de Dispatch"]),
])
def test_desktop_views_deep_render_with_backend_payloads(tab, expected):
    if shutil.which("node") is None:
        pytest.skip("node binary unavailable")
    loop_card = {"ci_fix_attempts": 3, "ci_fix_max": 3, "review_rounds": 0, "review_rounds_max": 3, "escalated": True, "track": "routine-fix", "head_sha": "a" * 40}
    fixtures = {
        "overview": {
            "dispatcher_active": True,
            "decision_requests_count": 2,
            "current_board": "demo",
            "sandboxes": {"available": True, "runtime": "runsc", "active_count": 1, "max_concurrent": 3},
            "budgets": {"enabled": True, "halted_count": 0, "warn_count": 0},
            "service_links": {"kanban": "/kanban", "forgejo": "https://forge.internal.acme.test", "grafana": "https://grafana.internal.acme.test"},
            "metrics": {"dora_sec": {"zero_touch_execution_rate_pct": 75.0}},
        },
        "attention": {
            "board": "demo",
            "needs_you": [
                {"task_id": "7", "board": "demo", "title": "CI esgotado", "status": "blocked", "decision_kind": "loop_escalation",
                 "question": "Meso-loop: 3 ciclos", "recommendation": {"action": "unblock", "label": "Decidir"}, "devsecops": loop_card},
                {"task_id": "8", "board": "demo", "title": "Plano X", "status": "triage", "decision_kind": "spec_approval",
                 "recommendation": {"action": "approve_gate", "label": "Aprovar plano/spec"}, "devsecops": None},
            ],
            "factory_defects": [],
            "line_health": {"window_days": 30},
        },
        "flow": {
            "selected_board": "demo", "current_board": "demo", "boards": [{"slug": "demo"}],
            "dispatcher": {"dispatch_in_gateway": True, "dispatch_profiles": ["engineer"]},
            "templates": [{"id": "feature-slice", "risk_class": "feature"}], "tracked_repos": ["o/r"],
            "discovered_repos": ["o/r"], "forge_provider": "forgejo",
            "devsecops": {"by_stage": {"plan": 1, "code": 2}, "ci_pending": 1},
            "tasks": [{"id": "1", "title": "Impl", "status": "running", "assignee": "engineer", "devsecops": {
                "track": "feature-slice", "stage": "build", "goal_mode": True, "goal_max_turns": 12,
                "ci_fix_attempts": 1, "ci_fix_max": 3, "review_rounds": 2, "review_rounds_max": 3, "ci_pending": True}}],
        },
        "sandboxes": {
            "available": True, "runtime": "runsc", "max_concurrent": 3, "active_count": 1,
            "sandboxes": [{"id": "sbx_1", "name": "aitown-sbx-1", "task_id": "1", "image": "aitown/sandbox-base:1.0.0", "runtime": "runsc", "state": "running", "active": True, "orphan": False, "card_title": "Impl", "card_status": "running", "assignee": "engineer"}],
        },
        "monitor": {"sources": {"victoriametrics": {"available": True}, "argocd": {"available": True}}, "findings": []},
        "delivery": {"environments": {
            "staging": {"applications": [{"name": "app-staging", "sync": "Synced", "health": "Healthy"}], "synced": 1, "healthy": 1},
            "production": {"applications": [{"name": "app-prod", "sync": "OutOfSync", "health": "Healthy"}], "synced": 0, "healthy": 1},
            "platform": {"applications": []}}, "tracked_repos": ["o/r"], "argocd": {}, "forge_provider": "forgejo", "forge_configured": True},
        "governance": {"effective_digest": "abc", "drift": {"drifted_count": 0, "items": []}, "execution": {}},
        "metrics": {
            "dora_sec": {"window_days": 30, "zero_touch_execution_rate_pct": 75.0, "loop_convergence_rate_pct": 50.0,
                         "ci_fix_loops": {}, "review_loops": {}, "security": {}},
            "host": {"cpu_cores": 2, "load_percent": 20.0, "mem_used_percent": 45.0, "disk_used_percent": 30.0},
            "victoriametrics": {"available": True, "targets_up": 4, "targets_total": 4},
            "kanban_distribution": {"board": "demo", "total_tasks": 3, "counts": {"running": 1, "done": 2}, "by_profile": {"engineer": 3}},
            "history": {"6h": {"labels": ["-6h", "Agora"], "dispatch_runs": [1, 2]}},
            "tokeneconomizer": {"enabled": True},
        },
        "agents": {
            "forge_provider": "forgejo",
            "credential_gateway_active": True,
            "profiles": [{"name": "architect-lead", "exists": True, "env_readiness": {"AITOWN_FORGEJO_LEAD_TOKEN": True}, "model": {"provider": "claude-subscription-directsdk-experimental", "default": "claude-sonnet-5-5"}, "oauth_providers": ["claude-subscription-directsdk-experimental"]}],
        },
        "budgets": {
            "available": True, "enabled": True, "board": "demo", "warn_ratio": 0.8, "halted_count": 0, "warn_count": 0,
            "profiles": [{"profile": "engineer", "total_tokens": 1000, "limit_tokens": 100000, "cost_usd": 0.05, "limit_usd": 5.0, "pct_tokens": 1.0, "halted": False}],
            "cards": [],
        },
        "auxiliary": {
            "tasks": {"triage_specifier": {"task": "triage_specifier", "provider": "google-ai-ultra", "model": "gemini-3.5-flash-lite", "timeout": 120, "fallback_chain": [], "in_sync": True}},
            "available_providers": ["google-ai-ultra", "claude-subscription-directsdk-experimental"],
            "suggested_routes": [],
        },
        "workspaces": {"workspaces": [], "mise_tools_grouped": [], "executor_capabilities": {"all_ready": True, "sandbox_mode": "docker-gvisor", "capabilities": {}}},
    }
    env = dict(os.environ, PLUGIN_PATH=str(PLUGIN_DIR / "desktop" / "plugin.js"), TAB=tab, FIXTURES=json.dumps(fixtures))
    proc = subprocess.run(["node", "--input-type=module", "-e", _DEEP_RENDER_SCRIPT], env=env, capture_output=True, text=True, check=False)
    assert proc.returncode == 0, proc.stderr + proc.stdout
    text = " | ".join(json.loads(proc.stdout))
    for needle in expected:
        assert needle in text, (needle, text[:2000])


def test_control_panel_is_a_thin_facade_over_cohesive_modules():
    facade = (PLUGIN_DIR / "control_panel.py").read_text(encoding="utf-8")
    core = (PLUGIN_DIR / "panel_core.py").read_text(encoding="utf-8")
    api_src = (PLUGIN_DIR / "dashboard" / "plugin_api.py").read_text(encoding="utf-8")
    assert len(facade.splitlines()) < 120
    assert "sys.path.insert(0," not in facade
    assert "sys.path.insert(0," not in core
    assert "sys.path.insert(0," not in api_src
    for name in ("boards", "decisions", "metrics", "panel_core"):
        src = (PLUGIN_DIR / f"{name}.py").read_text(encoding="utf-8")
        assert not re.search(r"^import yaml\b|^from yaml\b", src, re.M), name
        assert "except ImportError" in src, name
        assert f"from .{name} import *" in facade
    # funções vivem nos módulos coesos e a fachada só reexporta
    assert cp.create_card is cp.boards.create_card and cp.launch_workflow is cp.boards.launch_workflow
    assert cp.get_attention is cp.decisions.get_attention and cp.route_factory_defects is cp.decisions.route_factory_defects
    assert cp.get_metrics is cp.metrics.get_metrics and cp.get_delivery is cp.metrics.get_delivery
    assert cp.FactoryContext is cp.panel_core.FactoryContext
    assert cp.submit_decision_interview is cp.decisions.submit_decision_interview


def test_plugin_api_does_not_shadow_hermes_tools_package(tmp_path, monkeypatch):
    pytest.importorskip("fastapi")
    fake_tools = tmp_path / "tools"
    fake_tools.mkdir()
    (fake_tools / "__init__.py").write_text("", encoding="utf-8")
    (fake_tools / "toolsets.py").write_text(
        "def get_toolset_names():\n    return ['terminal']\n",
        encoding="utf-8",
    )

    for key in list(sys.modules):
        if key == "tools" or key.startswith("tools.") or key == "_riseon_governance_pkg" or key.startswith("_riseon_governance_pkg."):
            monkeypatch.delitem(sys.modules, key, raising=False)

    plugin_dir_resolved = str(PLUGIN_DIR.resolve())
    clean_sys_path = [p for p in sys.path if p != str(PLUGIN_DIR) and p != plugin_dir_resolved]
    monkeypatch.setattr(sys, "path", [str(tmp_path), *clean_sys_path])

    mod_name = "hermes_dashboard_plugin_aitown-governance"
    spec = importlib.util.spec_from_file_location(mod_name, PLUGIN_DIR / "dashboard" / "plugin_api.py")
    assert spec and spec.loader
    api_mod = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, mod_name, api_mod)
    spec.loader.exec_module(api_mod)

    assert str(PLUGIN_DIR) not in sys.path
    assert plugin_dir_resolved not in sys.path
    from tools.toolsets import get_toolset_names  # type: ignore
    assert get_toolset_names() == ["terminal"]


def test_card_devsecops_state_and_dora_sec_metrics():
    import time as _time

    from plugin import meso_loop

    marker = meso_loop.format_meso_comment({"state": "ci_pending", "ci_fix_attempts": 2, "review_rounds": 1, "head_sha": "b" * 40})
    card = {"id": "1", "status": "running", "assignee": "engineer", "workflow_template_id": "feature-slice",
            "current_step_key": "implement", "goal_mode": True, "goal_max_turns": 12,
            "recent_comments": [{"author": "meso-loop", "body": marker}]}
    st = cp.card_devsecops_state(card)
    assert st["stage"] == "build" and st["ci_pending"] is True
    assert (st["ci_fix_attempts"], st["ci_fix_max"], st["review_rounds"], st["review_rounds_max"]) == (2, 3, 1, 3)
    assert (st["track"], st["step"], st["goal_mode"], st["goal_max_turns"]) == ("feature-slice", "implement", True, 12)
    assert cp.card_devsecops_state({"status": "triage", "assignee": "architect-lead"})["stage"] == "plan"
    assert cp.card_devsecops_state({"status": "review", "assignee": "reviewer"})["stage"] == "test"
    assert cp.card_devsecops_state({"status": "done"})["stage"] == "deploy"

    now = _time.time()
    h = 3600.0
    escalated = meso_loop.format_meso_comment({"state": "escalated", "ci_fix_attempts": 3})
    converged = meso_loop.format_meso_comment({"state": "ready_for_merge", "review_rounds": 2})
    tasks = [
        {"id": "a", "status": "done", "assignee": "engineer", "created_at": now - 10 * h, "completed_at": now - 6 * h},
        {"id": "b", "status": "done", "assignee": "engineer", "created_at": now - 10 * h, "completed_at": now - 8 * h,
         "recent_comments": [{"author": "operator", "body": "ajuste manual"}, {"author": "meso-loop", "body": converged}]},
        {"id": "c", "status": "blocked", "assignee": "engineer", "workflow_template_id": "architecture-initiative",
         "recent_comments": [{"author": "meso-loop", "body": escalated}]},
        {"id": "d", "status": "done", "assignee": "architect-lead", "created_at": now - 5 * h, "completed_at": now - 1 * h},
    ]
    events = [
        {"task_id": "a", "kind": "completed", "created_at": now - 6 * h},
        {"task_id": "a", "kind": "status", "created_at": now - 5 * h},
        {"task_id": "c", "kind": "blocked", "created_at": now - 4 * h},
        {"task_id": "c", "kind": "unblocked", "created_at": now - 2 * h},
    ]
    dora = cp.compute_dora_sec(tasks, events, now=now)
    assert dora["delivered_cards"] == 2  # cartões de worker; architect-lead não conta
    assert dora["zero_touch_execution_rate_pct"] == 50.0  # b teve intervenção humana
    assert dora["loop_convergence_rate_pct"] == 50.0  # b convergiu, c escalou
    assert dora["lead_time_hours_median"] == 3.0  # medianas de 4h e 2h
    assert dora["change_failure_rate_pct"] == 50.0  # a reaberto após completed
    assert dora["mttr_hours_median"] == 2.0
    assert dora["ci_fix_loops"] == {"cards": 1, "attempts": 3, "escalated": 1, "max_attempts": 3}
    assert dora["review_loops"]["cards"] == 1 and dora["review_loops"]["rounds"] == 2
    assert dora["security"]["sensitive_or_infra_open"] == 1
    assert dora["deployment_frequency_per_week"] == round(2 / (30 / 7), 2)

    envs = cp.split_delivery_environments([{"name": "twomoney-staging"}, {"name": "twomoney-prod"}, {"name": "victoria-metrics"}])
    assert [a["name"] for a in envs["staging"]] == ["twomoney-staging"]
    assert [a["name"] for a in envs["production"]] == ["twomoney-prod"]
    assert [a["name"] for a in envs["platform"]] == ["victoria-metrics"]


def test_telegram_factory_commands_show_devsecops_loops_delivery_and_dora(tmp_path, monkeypatch):
    from plugin import meso_loop

    fake_kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)
    monkeypatch.setattr(plugin_tools, "_panel_ctx", lambda hermes_root=None: ctx)
    monkeypatch.setattr(cp.fp, "observer_available", lambda: False)
    monkeypatch.setattr(cp.urllib.request, "urlopen", lambda *a, **k: (_ for _ in ()).throw(OSError("offline")))
    monkeypatch.delenv("HERMES_HOME", raising=False)
    card = fake_kb.create_card(title="Expor healthz", assignee="engineer", workflow_template_id="feature-slice", goal_mode=True, goal_max_turns=12)
    card["status"] = "running"
    card["recent_comments"] = [{"author": "meso-loop", "body": meso_loop.format_meso_comment({"state": "ci_pending", "ci_fix_attempts": 1, "review_rounds": 2})}]

    status = plugin_tools.handle_factory_slash_command("status")
    assert "DevSecOps" in status and "Meso-Loop" in status and "DORA+Sec" in status and "Zero-Touch" in status

    flow = plugin_tools.make_factory_subcommand_handler("fluxo")("")
    assert "Expor healthz" in flow and "CI-fix `1/3`" in flow and "review `2/3`" in flow and "build" in flow
    assert "goal `12` turnos" in flow and "routine-fix" in flow

    delivery = plugin_tools.handle_factory_slash_command("entrega")
    assert "**staging:**" in delivery and "**production:**" in delivery

    metrics_md = plugin_tools.handle_factory_slash_command("metricas")
    assert "Zero-Touch" in metrics_md and "Convergência" in metrics_md and "CFR" in metrics_md and "MTTR" in metrics_md
    assert plugin_tools.handle_factory_slash_command("metrics") == metrics_md

    st = json.loads(plugin_tools.factory_status({}))
    assert st["devsecops"]["ci_pending"] == 1 and "dora_sec" in st and set(st["environments"]) == {"staging", "production"}
    help_md = plugin_tools.handle_factory_slash_command("help")
    assert "/factory_fluxo" in help_md and "/factory_entrega" in help_md and "/factory_metricas" in help_md


def test_github_ci_status_falls_back_to_actions_runs_on_403(monkeypatch):
    from plugin import factory_platform as fp

    monkeypatch.setenv("RISEON_GITHUB_READ_TOKEN", "ghp_dummyTokenForUnitTest")

    def fake_github_get(path: str):
        if "/check-runs" in path:
            raise fp.PlatformError("GitHub 403: Resource not accessible by personal access token")
        if "/actions/runs" in path:
            return {
                "workflow_runs": [
                    {
                        "id": 102,
                        "name": "CI",
                        "head_sha": "deadbeef12345678",
                        "status": "completed",
                        "conclusion": "success",
                        "html_url": "https://github.com/example-org/demo/actions/runs/102",
                        "run_number": 42,
                        "event": "push",
                    },
                    {
                        "id": 101,
                        "name": "CI",
                        "head_sha": "0000000000000000",
                        "status": "completed",
                        "conclusion": "failure",
                        "html_url": "https://github.com/example-org/demo/actions/runs/101",
                        "run_number": 41,
                        "event": "push",
                    },
                ]
            }
        raise AssertionError(f"unexpected path: {path}")

    monkeypatch.setattr(fp, "github_get", fake_github_get)
    res = fp.ci_status("example-org/demo", "main")
    assert res["source"] == "actions_runs"
    assert res["sha"] == "deadbeef12345678"
    assert res["all_green"] is True
    assert len(res["checks"]) == 1
    assert res["checks"][0]["run_number"] == 42


def test_github_available_falls_back_to_riseon_or_github_token(monkeypatch):
    from plugin import factory_platform as fp

    monkeypatch.delenv("RISEON_GITHUB_READ_TOKEN", raising=False)
    monkeypatch.delenv("RISEON_GITHUB_TOKEN", raising=False)
    monkeypatch.delenv("GITHUB_TOKEN", raising=False)
    assert fp.github_available() is False

    monkeypatch.setenv("RISEON_GITHUB_TOKEN", "ghp_writeTokenUnitTest")
    assert fp.github_available() is True
    assert fp._github_token() == "ghp_writeTokenUnitTest"

    monkeypatch.setenv("RISEON_GITHUB_READ_TOKEN", "ghp_readTokenUnitTest")
    assert fp._github_token() == "ghp_readTokenUnitTest"


def test_github_ci_status_actions_fallback_collects_jobs_and_commit_statuses(monkeypatch):
    from plugin import factory_platform as fp

    monkeypatch.setenv("RISEON_GITHUB_TOKEN", "ghp_writeTokenUnitTest")

    def fake_github_get(path: str):
        if "/check-runs" in path:
            raise fp.PlatformError("GitHub 403: Resource not accessible by personal access token")
        if "/actions/runs/501/jobs" in path:
            return {
                "jobs": [
                    {"name": "docs-guard", "status": "completed", "conclusion": "success", "html_url": "https://github.com/example-org/demo/runs/1"},
                    {"name": "secrets-scan", "status": "completed", "conclusion": "success", "html_url": "https://github.com/example-org/demo/runs/2"},
                ]
            }
        if "/actions/runs" in path:
            return {
                "workflow_runs": [
                    {
                        "id": 501,
                        "name": "ci",
                        "head_sha": "9904139e96d1ac370ad4bc5ad1740f60291974c3",
                        "status": "completed",
                        "conclusion": "success",
                        "html_url": "https://github.com/example-org/demo/actions/runs/501",
                        "run_number": 88,
                        "event": "pull_request",
                    }
                ]
            }
        if "/commits/9904139e96d1ac370ad4bc5ad1740f60291974c3/status" in path:
            return {"statuses": [{"context": "SonarCloud Code Analysis", "state": "success", "description": "Quality Gate passed"}]}
        raise AssertionError(f"unexpected path: {path}")

    monkeypatch.setattr(fp, "github_get", fake_github_get)
    res = fp.ci_status("example-org/demo", "9904139e96d1ac370ad4bc5ad1740f60291974c3")
    assert res["source"] == "actions_runs"
    assert res["all_green"] is True
    assert [c["name"] for c in res["checks"]] == ["ci", "SonarCloud Code Analysis"]
    assert [j["name"] for j in res["jobs"]] == ["docs-guard", "secrets-scan"]


def test_metrics_victoriametrics_and_agent_delegation_exposure(tmp_path):
    from http.server import BaseHTTPRequestHandler, HTTPServer
    import threading

    class VMHandler(BaseHTTPRequestHandler):
        def do_GET(self):
            from urllib.parse import parse_qs, urlparse

            q = (parse_qs(urlparse(self.path).query).get("query") or [""])[0]
            if q == "up":
                res = [{"metric": {"job": "vmsingle"}, "value": [1, "1"]}, {"metric": {"job": "vmagent"}, "value": [1, "1"]}]
            elif "vm_rows" in q:
                res = [{"metric": {}, "value": [1, "12345"]}]
            elif "kube_pod_status_phase" in q:
                res = [{"metric": {}, "value": [1, "9"]}]
            elif "container_memory_working_set_bytes" in q:
                res = [{"metric": {}, "value": [1, str(256 * 1024 * 1024)]}]
            else:
                res = []
            body = json.dumps({"status": "success", "data": {"resultType": "vector", "result": res}}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *args):
            pass

    srv = HTTPServer(("127.0.0.1", 0), VMHandler)
    th = threading.Thread(target=srv.serve_forever, daemon=True)
    th.start()
    try:
        ctx = _make_ctx(tmp_path)
        ctx.victoriametrics_url = f"http://127.0.0.1:{srv.server_port}"
        m = cp.get_metrics(ctx)
        assert m["host"]["cpu_cores"] >= 1
        assert m["victoriametrics"]["available"] is True
        assert m["victoriametrics"]["targets_up"] == 2
        assert m["victoriametrics"]["vm_rows"] == 12345
        assert m["victoriametrics"]["k3s_running_pods"] == 9
        assert m["victoriametrics"]["k3s_memory_mb"] == 256.0

        ov = cp.get_overview(ctx)
        assert ov["metrics"]["victoriametrics"]["available"] is True

        # Delegation routes & fallbacks exposed cleanly
        ag = cp.get_agents(ctx)
        lead_cfg = yaml.safe_load((REPO / "profiles" / "architect-lead" / "config.yaml").read_text(encoding="utf-8"))
        (ctx.profile_dir("architect-lead") / "config.yaml").write_text(yaml.safe_dump(lead_cfg, sort_keys=False), encoding="utf-8")
        ag2 = cp.get_agents(ctx)
        lead = next(p for p in ag2["profiles"] if p["name"] == "architect-lead")
        assert lead["delegation"]["backend"] == "model_map"
        assert {r["name"] for r in lead["delegation"]["routes"]} == {"fast", "deep"}
        assert len(lead["fallback_providers"]) >= 1
        assert ag["execution"]["sandbox_mode"] == "docker-gvisor"
    finally:
        srv.shutdown()
        srv.server_close()


def test_factory_telegram_tools_and_slash_command(tmp_path, monkeypatch):
    fake_kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)
    monkeypatch.setattr(plugin_tools, "_panel_ctx", lambda hermes_root=None: ctx)
    monkeypatch.setattr(cp.fp, "observer_available", lambda: False)
    def reject_probe(*args, **kwargs):
        raise OSError("offline")
    monkeypatch.setattr(cp.urllib.request, "urlopen", reject_probe)
    monkeypatch.delenv("HERMES_HOME", raising=False)

    st = json.loads(plugin_tools.factory_status({}))
    assert st["overview"]["current_board"] == "default"
    assert st["board"] == "default"

    paused = json.loads(plugin_tools.factory_dispatch_control({"action": "pause"}))
    assert paused["dispatcher"]["dispatch_in_gateway"] is False

    resumed = json.loads(plugin_tools.factory_dispatch_control({"action": "resume"}))
    assert resumed["dispatcher"]["dispatch_in_gateway"] is True

    created_board = json.loads(plugin_tools.factory_dispatch_control({"action": "create_board", "board": "aitown-api", "name": "AI Town API"}))
    assert created_board["board"]["slug"] == "aitown-api"

    launched = json.loads(plugin_tools.factory_launch_workflow({
        "template_id": "feature-slice",
        "summary": "Endpoint /metrics",
        "repo": "example-org/aitown-api",
        "description": "Expor métricas Prometheus conforme .spec/metrics-endpoint.md",
    }))
    assert len(launched["cards"]) == 1
    assert len(fake_kb.dispatch_calls) == 1

    # Slash command /factory
    out_status = plugin_tools.handle_factory_slash_command("status")
    assert "AI Town Factory" in out_status and "secret-tg-token-123" not in out_status
    pause_out = plugin_tools.handle_factory_slash_command("pause")
    assert "reinicie" in pause_out.lower()
    assert cp._read_dispatcher_config(ctx)["dispatch_in_gateway"] is False
    plugin_tools.handle_factory_slash_command("resume")
    assert cp._read_dispatcher_config(ctx)["dispatch_in_gateway"] is True
    card_out = plugin_tools.handle_factory_slash_command("card engineer | Corrigir lint | Repo: example-org/aitown-api\nRodar make lint")
    assert "Corrigir lint" in card_out
    launch_out = plugin_tools.handle_factory_slash_command("launch routine-fix example-org/aitown-api | Fix crash | Add regression test")
    assert "routine-fix" in launch_out
    model_out = plugin_tools.handle_factory_slash_command("model anthropic/claude-opus-5-5")
    assert cp.CONFIG_PR_LINKS["lead_model"] in model_out
    probe_out = plugin_tools.handle_factory_slash_command("probe")
    assert "docker_gvisor" in probe_out and "victoriametrics" in probe_out

    # Direct subcommand handlers (/factory_*)
    assert "AI Town Factory" in plugin_tools.make_factory_subcommand_handler("status")("")
    plugin_tools.make_factory_subcommand_handler("pause")("")
    assert cp._read_dispatcher_config(ctx)["dispatch_in_gateway"] is False
    plugin_tools.make_factory_subcommand_handler("resume")("")
    assert cp._read_dispatcher_config(ctx)["dispatch_in_gateway"] is True
    assert "new-sub" in plugin_tools.make_factory_subcommand_handler("new-board")("new-sub New Sub")
    assert "Probes" in plugin_tools.make_factory_subcommand_handler("probe")("")
    assert "Comandos" in plugin_tools.make_factory_subcommand_handler("help")("")
    assert "Dispatch" in plugin_tools.make_factory_subcommand_handler("dispatch")("--dry-run")

    # Workers are blocked from mutating tools / slash command
    monkeypatch.setenv("HERMES_HOME", str(tmp_path / "hermes-home" / "profiles" / "engineer"))
    assert plugin_tools.is_lead_profile() is False
    assert "restrita" in json.loads(plugin_tools.factory_dispatch_control({"action": "pause"}))["error"]
    assert "apenas no Architect Lead" in plugin_tools.handle_factory_slash_command("status")
    assert "apenas no Architect Lead" in plugin_tools.make_factory_subcommand_handler("status")("")


def test_dispatcher_execution_and_card_gate_transitions(tmp_path, monkeypatch):
    class RichFakeKanban(FakeKanban):
        def __init__(self):
            super().__init__()
            self.current = "sampleapp"
            self.boards.append({"slug": "sampleapp", "name": "SampleApp", "description": ""})
            self.cards = [
                {
                    "id": "t_g00",
                    "title": "G00 — Aprovar planejamento e escopo",
                    "assignee": "architect-lead",
                    "priority": 100,
                    "parents": [],
                    "status": "blocked",
                    "board": "sampleapp",
                },
                {
                    "id": "t_tm01",
                    "title": "TM01 — Baseline produto",
                    "assignee": "engineer",
                    "priority": 96,
                    "parents": ["t_g00"],
                    "status": "todo",
                    "board": "sampleapp",
                },
            ]

        def dispatch_once(self, *, dry_run=False, board=None, kanban_cfg=None):
            self.dispatch_calls.append({"dry_run": dry_run, "board": board or self.current})
            return {"reclaimed": 0, "promoted": 0, "spawned": [["t_x", "engineer", "/tmp/ws"]]}

    fake_kb = RichFakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)

    # 1. Dispatcher stays strictly focused on dispatch execution (no Kanban status bloat)
    res = cp.nudge_dispatcher(ctx)
    assert res["board"] == "sampleapp"
    assert res["ok"] is True
    assert "blocked_tasks" not in res
    assert res["dispatch"]["spawned"] == [["t_x", "engineer", "/tmp/ws"]]

    monkeypatch.setattr(plugin_tools, "_panel_ctx", lambda hermes_root=None: ctx)
    monkeypatch.delenv("HERMES_HOME", raising=False)
    md = plugin_tools.handle_factory_slash_command("dispatch")
    assert "Dispatcher" in md and "Board `sampleapp`" in md
    assert "spawned=1" in md
    assert "#t_x" in md

    # 2. Cannot approve/complete child while parent gate is still blocked
    with pytest.raises(ValueError):
        cp.transition_card(ctx, task_id="t_tm01", action="approve_gate")

    # 3. Approving gate G00 completes it and unlocks dependent TM01 -> ready
    done_res = cp.transition_card(ctx, task_id="t_g00", action="approve_gate", note="Aprovado no Control Panel")
    assert done_res["card"]["status"] == "done"
    assert done_res["promoted_dependents"] == 1
    assert fake_kb.cards[1]["status"] == "ready"

    # 4. Creating a human gate card (blocked=True, assignee=architect-lead) and unblocking it
    gate_card = cp.create_card(ctx, title="G04 — Extra", assignee="architect-lead", priority=90, blocked=True)["card"]
    assert gate_card["status"] == "blocked"
    unblocked = cp.transition_card(ctx, task_id=gate_card["id"], action="unblock")
    assert unblocked["card"]["status"] == "ready"

    # 5. Enriched metrics include non-synthetic history, kanban_distribution, and real tokeneconomizer status
    te_dir = ctx.hermes_root / ".tokeneconomizer"
    te_dir.mkdir(parents=True, exist_ok=True)
    (te_dir / "config.json").write_text(json.dumps({"microskills": "envfacts+distiller", "loopguard": "nudge"}), encoding="utf-8")
    metrics = cp.get_metrics(ctx)
    assert "1h" in metrics["history"] and "6h" in metrics["history"] and "24h" in metrics["history"]
    assert metrics["history"]["6h"]["synthetic"] is False
    assert metrics["history"]["6h"]["tokens_saved_pct"] == []
    assert metrics["history"]["6h"]["dispatch_runs"] == [0, 0, 0, 0, 0, 0, 0]
    assert all("cpu" not in window and "ram" not in window for window in metrics["history"].values())
    assert "load_percent" in metrics["host"] and "mem_used_percent" in metrics["host"]
    assert metrics["kanban_distribution"]["board"] == "sampleapp"
    assert metrics["tokeneconomizer"]["enabled"] is True
    assert metrics["tokeneconomizer"]["configured"] is True
    assert metrics["tokeneconomizer"]["microskills"] == "envfacts+distiller"


def test_normalize_workspace_permissions_strips_setgid_and_opens_group(tmp_path):
    ws = tmp_path / "app"
    (ws / "sub").mkdir(parents=True)
    f = ws / "sub" / "a.txt"
    f.write_text("x")
    f.chmod(0o440)
    (ws / "sub").chmod(0o2750)
    res = cp.normalize_workspace_permissions(ws)
    assert res["normalized"] is True
    assert (ws / "sub").stat().st_mode & 0o7777 == 0o770
    assert f.stat().st_mode & 0o7777 & 0o660 == 0o660


def test_metrics_history_counts_real_runs_and_handles_missing_tokeneconomizer(tmp_path, monkeypatch):
    monkeypatch.delenv("TOKENECONOMIZER_HOME", raising=False)
    ctx = _make_ctx(tmp_path)
    now_ts = time.time()
    hist = cp._build_metrics_history(
        {"load_percent": 12.4, "mem_used_percent": 41.2},
        {"available": False},
        True,
        real_run_timestamps=[now_ts - 120, now_ts - 60],
    )
    assert hist["1h"]["synthetic"] is False
    assert "cpu" not in hist["1h"] and "ram" not in hist["1h"]
    assert hist["1h"]["tokens_saved_pct"] == []
    assert sum(hist["1h"]["dispatch_runs"]) == 2
    assert hist["1h"]["dispatch_runs"][-1] == 2

    te_status = cp._read_tokeneconomizer_status(ctx)
    if not (Path("/home/aitown-agent/.tokeneconomizer/config.json").is_file()):
        assert te_status["enabled"] is False
        assert te_status["configured"] is False


def test_telegram_approve_unblock_and_atomic_launch_validation(tmp_path, monkeypatch):
    fake_kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)
    monkeypatch.setattr(plugin_tools, "_panel_ctx", lambda hermes_root=None: ctx)
    monkeypatch.delenv("HERMES_HOME", raising=False)

    gate = cp.create_card(ctx, title="G01 — Aprovar", assignee="architect-lead", blocked=True)["card"]
    out_unblock = plugin_tools.handle_factory_slash_command(f"unblock {gate['id']} liberado no telegram")
    assert "ready" in out_unblock
    assert gate["last_actor"] == "operator (telegram)"

    out_approve = plugin_tools.make_factory_subcommand_handler("approve")(f"{gate['id']} aprovado ok")
    assert "done" in out_approve
    assert gate["last_actor"] == "operator (telegram)"

    # Atomic launch_workflow: invalid placeholder fails before creating any card
    before_count = len(fake_kb.cards)
    _add_template(
        ctx,
        {
            "id": "broken-tpl",
            "name": "Broken",
            "description": "bad",
            "steps": [
                {"id": "s1", "title": "Valid {summary}", "assignee": "engineer", "priority": 1, "depends_on_previous": False, "instructions": "{repo}"},
                {"id": "s2", "title": "Invalid {missing_key}", "assignee": "reviewer", "priority": 1, "depends_on_previous": True, "instructions": "{summary}"},
            ],
        },
    )
    with pytest.raises(ValueError, match="placeholder inválido"):
        cp.launch_workflow(ctx, template_id="broken-tpl", summary="Test", repo="example-org/demo")
    assert len(fake_kb.cards) == before_count


def test_guard_preserves_args_and_ci_status_enforces_ruleset_and_skipped(monkeypatch):
    from plugin import factory_platform as fp
    from plugin import guards

    mod = guards.check_tool_call("kanban_request_review", {"task_id": "t_123", "reviewer": "engineer", "summary": "ok"})
    assert mod == {"action": "modify", "args": {"task_id": "t_123", "reviewer": "reviewer", "summary": "ok"}}

    monkeypatch.setenv("RISEON_GITHUB_READ_TOKEN", "ghp_dummyTokenForUnitTest")

    def fake_github_get(path: str):
        if path == "/repos/example-org/demo/pulls/87":
            return {"state": "open", "title": "TM01", "mergeable_state": "clean", "head": {"sha": "a" * 40}, "base": {"ref": "main"}}
        if "/check-runs" in path:
            raise fp.PlatformError("GitHub 403: Resource not accessible by personal access token")
        if "/actions/runs?" in path:
            return {"workflow_runs": [{"id": 99, "name": "ci", "head_sha": "a" * 40, "status": "completed", "conclusion": "success"}]}
        if "/actions/runs/99/jobs" in path:
            return {"jobs": [
                {"name": "test", "status": "completed", "conclusion": "skipped"},
                {"name": "lint", "status": "completed", "conclusion": "skipped"},
            ]}
        if "/commits/" in path and path.endswith("/status"):
            return {"statuses": []}
        if path == "/repos/example-org/demo/rules/branches/main":
            return [{"type": "required_status_checks", "parameters": {"required_status_checks": [{"context": "test"}]}}]
        raise AssertionError(f"unexpected path: {path}")

    monkeypatch.setattr(fp, "github_get", fake_github_get)
    res = fp.ci_status("example-org/demo", "87")
    assert res["degraded_check_runs"] is True
    assert res["all_green"] is False
    assert "test" in res["missing_required"]


def test_plugin_api_csrf_same_origin_guard(monkeypatch):
    fastapi = pytest.importorskip("fastapi")
    spec = importlib.util.spec_from_file_location("plugin_api_csrf_test", PLUGIN_DIR / "dashboard" / "plugin_api.py")
    assert spec and spec.loader
    api_mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(api_mod)

    class FakeReq:
        def __init__(self, method: str, headers: dict[str, str]):
            self.method = method
            self.headers = headers

    monkeypatch.delenv("AITOWN_INTERNAL_DOMAIN", raising=False)
    # Safe GET is never blocked
    api_mod._verify_same_origin(FakeReq("GET", {"origin": "https://evil.example.com"}))
    # Local origin allowed on POST
    api_mod._verify_same_origin(FakeReq("POST", {"origin": "http://127.0.0.1:9119"}))
    api_mod._verify_same_origin(FakeReq("POST", {"referer": "http://localhost:9119/factory"}))
    # Missing origin/referer allowed (CLI / proxy)
    api_mod._verify_same_origin(FakeReq("POST", {}))
    # Untrusted cross-origin rejected
    with pytest.raises(fastapi.HTTPException) as exc_info:
        api_mod._verify_same_origin(FakeReq("POST", {"origin": "https://evil.example.com"}))
    assert exc_info.value.status_code == 403

    # Configured Caddy Tailnet host is allowed while arbitrary hosts remain blocked
    monkeypatch.setenv("AITOWN_INTERNAL_DOMAIN", "internal.example.com")
    api_mod._verify_same_origin(FakeReq("POST", {"origin": "https://hermes.internal.example.com"}))
    api_mod._verify_same_origin(FakeReq("POST", {"referer": "https://hermes.internal.example.com/factory"}))
    for bad_origin in ("https://evil.example.com", "https://other.internal.example.com"):
        with pytest.raises(fastapi.HTTPException) as exc_info:
            api_mod._verify_same_origin(FakeReq("POST", {"origin": bad_origin}))
        assert exc_info.value.status_code == 403
    assert cp.normalize_workspace_permissions(None)["normalized"] is False


def test_project_contract_reads_repo_contract_and_riseon_override(tmp_path):
    from plugin import project_contract as pc

    # Sem mise.toml/Makefile: nenhum palpite por stack (global.json/.sln/go.mod são ignorados)
    dotnet_ws = tmp_path / "dotnet-app"
    dotnet_ws.mkdir()
    (dotnet_ws / "global.json").write_text(json.dumps({"sdk": {"version": "11.0.100"}}), encoding="utf-8")
    (dotnet_ws / "App.sln").write_text("", encoding="utf-8")
    c_net = pc.load_project_contract(dotnet_ws)
    assert c_net["source"] == "repo-contract" and c_net["contract_path"] is None
    assert c_net["stacks"] == [] and c_net["versions"] == {} and c_net["commands"] == {}

    # mise.toml + Makefile + AGENTS.md, sobreposto por .riseon/factory.yaml
    node_ws = tmp_path / "node-app"
    (node_ws / ".riseon").mkdir(parents=True)
    (node_ws / "mise.toml").write_text('[tools]\nnode = "22.14.0"\n\n[tasks.lint]\nrun = "pnpm lint"\n', encoding="utf-8")
    (node_ws / "Makefile").write_text("build:\n\tpnpm build\ntest: build\n\tpnpm test\n", encoding="utf-8")
    (node_ws / "AGENTS.md").write_text("# Regras\n", encoding="utf-8")
    (node_ws / ".riseon" / "factory.yaml").write_text(
        yaml.safe_dump({"commands": {"test": "make test-unit"}}),
        encoding="utf-8",
    )
    c_node = pc.load_project_contract(node_ws)
    assert c_node["source"] == "project-contract"
    assert c_node["contract_path"].endswith(".riseon/factory.yaml")
    assert c_node["versions"] == {"node": "22.14.0"} and c_node["stacks"] == ["node"]
    assert c_node["commands"]["build"] == "make build"
    assert c_node["commands"]["lint"] == "mise run lint"
    assert c_node["commands"]["test"] == "make test-unit"
    assert c_node["instructions"] == "AGENTS.md"

    # contrato legado .factory/project.yaml ainda é honrado
    go_ws = tmp_path / "go-app"
    (go_ws / ".factory").mkdir(parents=True)
    (go_ws / ".factory" / "project.yaml").write_text(yaml.safe_dump({"stacks": ["go"]}), encoding="utf-8")
    c_go = pc.load_project_contract(go_ws)
    assert c_go["source"] == "project-contract" and c_go["stacks"] == ["go"]

    # Prepare isolated environment
    tc_dir = tmp_path / "toolchains"
    prep = pc.prepare_project_environment(go_ws, tc_dir, install_toolchains=False)
    assert (go_ws / ".home").is_dir()
    assert prep["env_exports"]["HOME"] == str(go_ws / ".home")
    assert (tc_dir / "xdg-cache").is_dir()


@pytest.mark.parametrize("reason", [
    "scope_change requires approval",
    "requested_scope_change",
    "alteração de escopo",
    "alteração_de_escopos",
])
def test_scope_words_and_snake_case_identifiers_require_decision(reason):
    from plugin import gates_and_blockers as gb

    task = {"status": "blocked", "assignee": "engineer", "blocked_reason": reason}
    assert gb.classify_blocker(task)["category"] == "needs_decision"
    task["block_kind"] = "worker_failure"
    assert gb.classify_blocker(task)["category"] == "worker_failure"


@pytest.mark.parametrize("reason", [
    "pytest: fixture 'microscope' not found",
    "microscope_change requires approval",
    "telescopes failed",
])
def test_scope_substrings_are_product_defects(reason):
    from plugin import gates_and_blockers as gb

    assert gb.classify_blocker({"status": "blocked", "blocked_reason": reason})["category"] == "product_defect"


def test_decision_requests_do_not_escalate_scope_substrings(tmp_path, monkeypatch):
    fake_kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)
    defect = cp.create_card(ctx, title="Run tests", assignee="engineer", blocked=True)["card"]
    defect["last_failure_error"] = "pytest: fixture 'microscope' not found"
    failed_worker = cp.create_card(ctx, title="Build", assignee="engineer", blocked=True)["card"]
    failed_worker["block_kind"] = "worker_failure"
    failed_worker["blocked_reason"] = "Worker crashed: timeout ao verificar aprovação e escopo"
    capability = cp.create_card(ctx, title="Container build", assignee="engineer", blocked=True)["card"]
    capability["block_kind"] = "worker_failure"
    capability["blocked_reason"] = "worker crashed: docker.sock unavailable"
    credential = cp.create_card(ctx, title="Fetch code", assignee="engineer", blocked=True)["card"]
    credential["block_kind"] = "worker_failure"
    credential["blocked_reason"] = "worker crashed: gh api HTTP 401"
    decision = cp.create_card(ctx, title="Resolve scope", assignee="engineer", blocked=True)["card"]
    decision["blocked_reason"] = "Confirmar escopo do produto"
    snake_decision = cp.create_card(ctx, title="Review change", assignee="engineer", blocked=True)["card"]
    snake_decision["blocked_reason"] = "scope_change requires approval"
    snake_worker = cp.create_card(ctx, title="Apply change", assignee="engineer", blocked=True)["card"]
    snake_worker["block_kind"] = "worker_failure"
    snake_worker["blocked_reason"] = "scope_change requires approval"
    gate = cp.create_card(ctx, title="G02 — Aprovação", assignee="architect-lead", blocked=True)["card"]
    gate["last_failure_error"] = "pytest: fixture 'microscope' not found"
    gate["block_kind"] = "worker_failure"

    requests = cp.get_decision_requests(ctx)["decision_requests"]
    assert {item["task_id"] for item in requests} == {decision["id"], snake_decision["id"], gate["id"]}
    recovery = cp.recover_blocked_cards(ctx)
    assert any(item["task_id"] == defect["id"] and item["category"] == "product_defect"
               and item["owner"] == "engineer" for item in recovery["retained"])
    assert any(item["task_id"] == failed_worker["id"] and item["category"] == "worker_failure"
               and item["owner"] == "engineer" for item in recovery["retained"])
    assert any(item["task_id"] == snake_worker["id"] and item["category"] == "worker_failure"
               and item["owner"] == "engineer" for item in recovery["retained"])
    assert any(item["task_id"] == capability["id"] and item["category"] == "needs_capability"
               and item["owner"] == "platform" for item in recovery["retained"])
    assert failed_worker["status"] == capability["status"] == "blocked"
    assert defect["status"] == "blocked"
    assert {item["task_id"] for item in recovery["escalated"]} == {decision["id"], snake_decision["id"], gate["id"], credential["id"]}


def test_decision_requests_blocker_taxonomy_recovery_and_flow_metrics(tmp_path, monkeypatch):
    from plugin import factory_platform as fp
    from plugin import gates_and_blockers as gb
    from plugin import guards

    fake_kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)

    c_gate = cp.create_card(ctx, title="G02 — Decisão", assignee="architect-lead", blocked=True)["card"]
    c_trans = cp.create_card(ctx, title="Upgrade SDK", assignee="engineer", blocked=True)["card"]
    c_trans["last_failure_error"] = "stale_lock=aitwon:1208392"
    c_cap = cp.create_card(ctx, title="Build .NET 11", assignee="engineer", blocked=True)["card"]
    c_cap["block_kind"] = "capability"
    c_cap["last_failure_error"] = "Cannot mkdir: Function not implemented"
    c_cred = cp.create_card(ctx, title="PR Check", assignee="reviewer", blocked=False, repo="example-org/demo")["card"]
    c_cred["status"] = "ready"
    c_cred["dispatch_hold_reason"] = "blocker_auth"
    c_rev = cp.create_card(ctx, title="Docs update", assignee="reviewer", blocked=False, repo="example-org/demo")["card"]
    c_rev["status"] = "review"
    c_rev["pr_url"] = "https://github.com/example-org/demo/pull/10"

    assert gb.classify_blocker(c_gate)["category"] == "needs_decision"
    assert gb.classify_blocker(c_trans)["category"] == "transient"
    assert gb.classify_blocker(c_cap)["category"] == "needs_capability"
    assert gb.classify_blocker(c_cred)["category"] == "needs_credential"
    assert gb.classify_blocker({"status": "blocked", "last_failure_error": "pytest failed"})["category"] == "product_defect"

    # Decision requests + Telegram /factory gates + batch approve
    drs = cp.get_decision_requests(ctx)
    assert drs["count"] >= 2
    monkeypatch.setattr(plugin_tools, "_panel_ctx", lambda hermes_root=None: ctx)
    monkeypatch.delenv("HERMES_HOME", raising=False)
    gates_md = plugin_tools.handle_factory_slash_command("gates")
    assert "Decision Requests" in gates_md

    batch_out = plugin_tools.handle_factory_slash_command(f"approve-batch {c_gate['id']} lote ok")
    assert "`1/1` aprovados" in batch_out
    assert c_gate["status"] == "done" and c_gate["last_actor"] == "operator (telegram)"

    # Auto-advance routine card with green CI + policy SHA binding
    monkeypatch.setenv("RISEON_GITHUB_READ_TOKEN", "ghp_dummyTokenForUnitTest")
    monkeypatch.setattr(fp, "pr_files", lambda repo, pr: [{"filename": "docs/guide.md", "additions": 10, "deletions": 2}])
    monkeypatch.setattr(fp, "ci_status", lambda repo, ref: {"sha": "b" * 40, "all_green": True, "source": "check_runs"})
    adv = cp.auto_advance_routine_cards(ctx)
    assert len(adv["advanced"]) == 1 and adv["advanced"][0]["sha"] == "b" * 40
    assert c_rev["status"] == "done"

    # Recovery engine recovers transient + capability cards when probe passes, escalates credential
    monkeypatch.setattr(
        "plugin.project_contract.probe_executor_capabilities",
        lambda _ctx: {"all_ready": True, "verified_at": "2026-11-26T22:00:00Z", "capabilities": {}},
    )
    rec = cp.recover_blocked_cards(ctx)
    recovered_ids = {r["task_id"] for r in rec["recovered"]}
    assert c_trans["id"] in recovered_ids
    # Capability stop is routed to a defect card and only released after that defect is done (circuit breaker).
    assert c_cap["id"] not in recovered_ids
    assert any(i["task_id"] == c_cap["id"] and i["hold"] == "defeito_aberto" for i in rec["retained"])
    assert any(e["task_id"] == c_cred["id"] and e["category"] == "needs_credential" for e in rec["escalated"])

    # Flow metrics exclude zero-duration synthetic Control Panel transitions
    fm = gb.compute_flow_metrics(
        fake_kb.cards,
        [
            {"started_at": 100, "ended_at": 100, "summary": "Aprovado via Control Panel", "worker_pid": None},
            {"started_at": 200, "ended_at": 380, "summary": "Worker ok", "worker_pid": 999},
        ],
        [{"kind": "review_requested"}, {"kind": "review_requested"}, {"kind": "changes_requested"}],
    )
    assert fm["synthetic_transitions_count"] == 1
    assert fm["worker_attempts_count"] == 1
    assert fm["median_run_duration_s"] == 180.0
    assert fm["first_time_approval_rate_pct"] == 50.0

    # Workers have no long-term memory (ADR-0009): writes and recalls are blocked; Lead writes go through the policy
    blk = guards.check_tool_call("memory_retain", {"text": "lesson"}, profile="engineer")
    assert blk and blk["action"] == "block"
    assert guards.check_tool_call("memory_recall", {"query": "dotnet"}, profile="engineer")["action"] == "block"
    assert guards.check_tool_call("memory", {"action": "store", "text": "x"}, profile="reviewer")["action"] == "block"
    assert guards.check_tool_call("memory_retain", {"text": "[prov source=agent card=t_1] lesson"}, profile="architect-lead")["action"] == "modify"


def test_runtime_version_discovers_shims_and_workspaces_exposes_capabilities(tmp_path):
    from plugin import project_contract as pc

    tc_dir = tmp_path / "toolchains"
    shim_dir = tc_dir / "shims"
    shim_dir.mkdir(parents=True)
    fake_go = shim_dir / "go"
    fake_go.write_text("#!/bin/sh\necho 'go version go1.27.2 linux/amd64'\n", encoding="utf-8")
    fake_go.chmod(0o755)
    fake_uv = shim_dir / "uv"
    fake_uv.write_text("#!/bin/sh\necho 'uv 0.9.9'\n", encoding="utf-8")
    fake_uv.chmod(0o755)

    def shim_runner(cmd, **kw):
        return subprocess.run(cmd, **kw)

    res_go = pc._runtime_version(["go", "version"], shim_runner, toolchains_dir=tc_dir)
    res_uv = pc._runtime_version(["uv", "--version"], shim_runner, toolchains_dir=tc_dir)
    assert res_go["available"] is True and "go1.27.2" in (res_go.get("version") or "")
    assert res_uv["available"] is True and "uv 0.9.9" in (res_uv.get("version") or "")

    ctx = _make_ctx(tmp_path)
    ws = cp.get_workspaces(ctx)
    assert "executor_capabilities" in ws
    assert "capabilities" in ws["executor_capabilities"]
    assert "runtimes" in ws["executor_capabilities"]["capabilities"]
    assert "ephemeral_postgres" in ws["executor_capabilities"]["capabilities"]
    assert "hermes_pm_publication_clean" in ws["executor_capabilities"]["capabilities"]


def test_publication_probe_blocks_dispatch_and_preserves_pending_files(tmp_path, monkeypatch):
    from plugin import project_contract as pc

    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    monkeypatch.setattr(pc, "cleanup_broken_toolchain_installs", lambda _: [])
    monkeypatch.setattr(pc, "sync_dotnet_multiversion_root", lambda _: {"sdks": []})
    monkeypatch.setattr(pc, "_probe_dir_writable", lambda _: {"ok": True})
    monkeypatch.setattr(pc, "_probe_tar_bwrap", lambda *_: {"ok": True})
    monkeypatch.setattr(pc, "_runtime_version", lambda *args, **kwargs: {"available": True})

    assert cp.get_executor_capabilities(ctx)["all_ready"] is True
    cp.nudge_dispatcher(ctx)
    assert len(kb.dispatch_calls) == 1

    journal = ctx.hermes_root / "installs" / "a" / "publication.json"
    journal.parent.mkdir(parents=True)
    original = b'{"config":"/outside/home"}'
    journal.write_bytes(original)
    caps = cp.get_executor_capabilities(ctx)
    assert caps["all_ready"] is False
    assert caps["capabilities"]["hermes_pm_publication_clean"]["pending_journals"] == [str(journal)]
    with pytest.raises(ValueError, match="operador"):
        cp.nudge_dispatcher(ctx)
    assert len(kb.dispatch_calls) == 1
    assert journal.read_bytes() == original

    journal.unlink()
    temp = ctx.hermes_root / ".publish-pending"
    temp.write_bytes(b"pending")
    assert cp.get_executor_capabilities(ctx)["all_ready"] is False
    assert temp.read_bytes() == b"pending"
    temp.unlink()
    assert cp.get_executor_capabilities(ctx)["all_ready"] is True


def test_workflow_dispatch_guard_precedes_card_creation(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    template_id = cp.get_workflows(ctx)["templates"][0]["id"]
    journal = ctx.hermes_root / "installs" / "a" / "publication.json"
    journal.parent.mkdir(parents=True)
    journal.write_text("pending")

    with pytest.raises(ValueError, match="operador"):
        cp.launch_workflow(ctx, template_id=template_id, summary="Test", auto_dispatch=True, repo="example-org/demo")
    assert kb.cards == []
    assert kb.dispatch_calls == []

    cp.nudge_dispatcher(ctx, dry_run=True)
    assert kb.dispatch_calls[-1]["dry_run"] is True
    result = cp.launch_workflow(ctx, template_id=template_id, summary="No dispatch", auto_dispatch=False, repo="example-org/demo")
    assert result["cards"] and result["dispatch"] is None
    cp.set_dispatcher_paused(ctx, paused=True)
    result = cp.launch_workflow(ctx, template_id=template_id, summary="Disabled", auto_dispatch=True, repo="example-org/demo")
    assert result["cards"] and result["dispatch"] is None
    assert len(kb.dispatch_calls) == 1


def test_workflow_rechecks_publication_before_dispatch(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    template_id = cp.get_workflows(ctx)["templates"][0]["id"]
    journal = ctx.hermes_root / "installs" / "a" / "publication.json"
    create_card = kb.create_card

    def create_with_publication(**kwargs):
        card = create_card(**kwargs)
        journal.parent.mkdir(parents=True, exist_ok=True)
        journal.write_text("pending")
        return card

    kb.create_card = create_with_publication
    with pytest.raises(ValueError, match="operador"):
        cp.launch_workflow(ctx, template_id=template_id, summary="Test", repo="example-org/demo")
    assert kb.cards
    assert not kb.dispatch_calls


@pytest.mark.parametrize("location", ["home", "installs", "install", "profiles", "profile"])
def test_inaccessible_publication_directory_blocks_consumers(tmp_path, monkeypatch, location):
    from plugin import gates_and_blockers as gb
    from plugin import project_contract as pc

    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    install = ctx.hermes_root / "installs" / "a"
    install.mkdir(parents=True)
    paths = {
        "home": ctx.hermes_root,
        "installs": install.parent,
        "install": install,
        "profiles": ctx.hermes_root / "profiles",
        "profile": ctx.hermes_root / "profiles" / "engineer",
    }
    real_scandir = os.scandir

    def inaccessible(path):
        if Path(path) == paths[location]:
            raise PermissionError(13, "Permission denied", str(path))
        return real_scandir(path)

    monkeypatch.setattr(pc.os, "scandir", inaccessible)
    publication = pc.reconcile_hermes_publications(ctx.hermes_root)
    assert not publication["ok"]
    assert "inspecionar" in publication["detail"]
    with pytest.raises(ValueError, match="inspecionar"):
        cp.nudge_dispatcher(ctx)
    assert not kb.dispatch_calls
    calls = []
    result = gb.recover_blocked_cards(
        ctx,
        snapshot_fn=lambda *args, **kwargs: {"tasks": [{"id": "1", "status": "blocked", "last_failure_error": "cannot recover dependency publication"}]},
        transition_fn=lambda *args, **kwargs: calls.append("transition"),
        probe_fn=lambda _: calls.append("probe"),
    )
    assert not calls
    assert len(result["retained"]) == 1


def _close_defects(kb, *cards):
    """Pre-create a `done` defect card on the factory board for each factory-scope blocked card (breaker precondition)."""
    from plugin import gates_and_blockers as gb

    for card in cards:
        blocker = gb.classify_blocker(card)
        assert blocker["scope"] == "factory", blocker
        key = f"{gb.DEFECT_KEY_PREFIX}{blocker['fingerprint']}"
        if kb.find_card_by_key(board=gb.FACTORY_BOARD, idempotency_key=key) is None:
            res = kb.create_idempotent_card(
                board=gb.FACTORY_BOARD, idempotency_key=key, title=f"{gb.DEFECT_TITLE_PREFIX}fix", assignee=gb.DEFECT_ASSIGNEE, triage=True
            )
            kb._card(gb.FACTORY_BOARD, res["id"])["status"] = "done"


def test_recovery_checks_publication_before_and_after_probe(tmp_path):
    from plugin import gates_and_blockers as gb

    ctx = _make_ctx(tmp_path)
    kb = FakeKanban()
    journal = ctx.hermes_root / "installs" / "a" / "publication.json"
    journal.parent.mkdir(parents=True)
    journal.write_text("pending")
    calls = []
    task = kb.create_card(title="Publicar", assignee="engineer", blocked=True)
    task["last_failure_error"] = "cannot recover dependency publication"
    _close_defects(kb, task)

    def probe(_):
        calls.append("probe")
        journal.write_text("new pending")
        return {"all_ready": True}

    def recover():
        return gb.recover_blocked_cards(
            ctx, snapshot_fn=lambda *args, **kwargs: kb.snapshot(),
            transition_fn=lambda *args, **kwargs: calls.append("transition"), probe_fn=probe, kanban=kb,
        )

    assert len(recover()["retained"]) == 1
    assert calls == []
    journal.unlink()
    assert len(recover()["retained"]) == 1
    assert calls == ["probe"]
    assert journal.read_text() == "new pending"


def test_publication_rechecked_after_cached_capabilities(tmp_path):
    from plugin import gates_and_blockers as gb

    ctx = _make_ctx(tmp_path)
    kb = FakeKanban()
    cards = [kb.create_card(title=f"Publicar {i}", assignee="engineer", blocked=True) for i in range(2)]
    for card in cards:
        card["last_failure_error"] = "hermes: cannot recover dependency publication: [Errno 16] Device or resource busy"
    transient = kb.create_card(title="Rede", assignee="engineer", blocked=True)
    transient["last_failure_error"] = "network timeout"
    _close_defects(kb, *cards)
    journal = ctx.hermes_root / "installs" / "a" / "publication.json"
    calls = []

    def probe(_):
        calls.append("probe")
        return {"all_ready": True, "verified_at": "now"}

    def transition(_, **kwargs):
        calls.append(kwargs["task_id"])
        journal.parent.mkdir(parents=True, exist_ok=True)
        journal.write_bytes(b"new journal")
        return {"card": {"id": kwargs["task_id"]}}

    result = gb.recover_blocked_cards(
        ctx, snapshot_fn=lambda *args, **kwargs: kb.snapshot(),
        transition_fn=transition, probe_fn=probe, kanban=kb,
    )
    assert calls == ["probe", cards[0]["id"]]
    assert [item["task_id"] for item in result["recovered"]] == [cards[0]["id"]]
    assert [item["task_id"] for item in result["retained"]] == [cards[1]["id"], transient["id"]]
    assert "operador" in result["retained"][0]["reason"]
    assert journal.read_bytes() == b"new journal"


def test_dotnet_sync_migrates_symlinks_and_is_idempotent(tmp_path, monkeypatch):
    from plugin import project_contract as pc

    tc = tmp_path / "toolchains"
    source = tc / "installs/dotnet/11.0.100"
    sdk = source / "sdk/11.0.100"
    sdk.mkdir(parents=True)
    payload = source / "payload"
    payload.write_text("managed payload", encoding="utf-8")
    (sdk / "managed.dll").symlink_to(payload)
    (sdk / "launcher").write_text("launcher", encoding="utf-8")
    (source / "dotnet").write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
    target = tc / "dotnet-root/sdk/11.0.100"
    target.parent.mkdir(parents=True)
    target.symlink_to(sdk)
    (tc / "shims").mkdir()
    (tc / "shims/dotnet").symlink_to(source / "dotnet")

    result = pc.sync_dotnet_multiversion_root(tc, system_dotnet_roots=())
    assert result["changed"] is True
    assert target.is_dir() and not target.is_symlink()
    assert (target / "managed.dll").read_text() == "managed payload"
    assert not (target / "managed.dll").is_symlink()
    before = {p: (p.stat().st_ino, p.stat().st_mtime_ns) for p in (
        target, target / "managed.dll", tc / "dotnet-root/dotnet", tc / "shims/dotnet"
    )}
    monkeypatch.setattr(pc, "_copy_sdk_payload", lambda *_: pytest.fail("SDK copied again"))
    result = pc.sync_dotnet_multiversion_root(tc, system_dotnet_roots=())
    assert result["changed"] is False
    assert before == {p: (p.stat().st_ino, p.stat().st_mtime_ns) for p in before}


def test_dotnet_sync_fallback_and_unmanaged_directory(tmp_path, monkeypatch):
    from plugin import project_contract as pc

    tc = tmp_path / "toolchains"
    source = tc / "installs/dotnet/11.0.100"
    sdk = source / "sdk/11.0.100"
    sdk.mkdir(parents=True)
    (sdk / "payload").write_text("sdk", encoding="utf-8")
    (source / "dotnet").write_text("muxer", encoding="utf-8")
    monkeypatch.setattr(pc.shutil, "which", lambda _: None)
    pc.sync_dotnet_multiversion_root(tc, system_dotnet_roots=())
    target = tc / "dotnet-root/sdk/11.0.100"
    assert (target / "payload").read_text() == "sdk"
    (target / "external").symlink_to(sdk / "payload")
    assert pc.sync_dotnet_multiversion_root(tc, system_dotnet_roots=())["changed"] is False
    assert (target / "external").is_symlink()
    assert (target / "payload").read_text() == "sdk"


def test_dotnet_sync_failed_copy_keeps_legacy_link(tmp_path, monkeypatch):
    from plugin import project_contract as pc

    tc = tmp_path / "toolchains"
    source = tc / "installs/dotnet/11.0.100"
    sdk = source / "sdk/11.0.100"
    sdk.mkdir(parents=True)
    (sdk / "payload").write_text("intact", encoding="utf-8")
    (source / "dotnet").write_text("muxer", encoding="utf-8")
    target = tc / "dotnet-root/sdk/11.0.100"
    target.parent.mkdir(parents=True)
    target.symlink_to(sdk)

    def fail_copy(_source, destination):
        (destination / "partial").write_text("partial", encoding="utf-8")
        raise OSError("copy failed")

    monkeypatch.setattr(pc, "_copy_sdk_payload", fail_copy)
    with pytest.raises(OSError, match="copy failed"):
        pc.sync_dotnet_multiversion_root(tc, system_dotnet_roots=())
    assert target.is_symlink()
    assert (target / "payload").read_text() == "intact"
    assert list(target.parent.iterdir()) == [target]


def test_dotnet_pack_versions_merge_and_migrate_legacy_link(tmp_path):
    from plugin import project_contract as pc

    tc = tmp_path / "toolchains"
    system = tmp_path / "system-dotnet"
    newer = tc / "installs/dotnet/11.0.100"
    (system / "sdk/10.0.115").mkdir(parents=True)
    (newer / "sdk/11.0.100").mkdir(parents=True)
    (system / "dotnet").write_text("old muxer", encoding="utf-8")
    (newer / "dotnet").write_text("new muxer", encoding="utf-8")
    name = "Microsoft.NETCore.App.Ref"
    old_pack = system / "packs" / name
    new_pack = newer / "packs" / name
    (old_pack / "10.0.15").mkdir(parents=True)
    (new_pack / "11.0.0").mkdir(parents=True)
    (old_pack / "10.0.15" / "marker").write_text("old", encoding="utf-8")
    (new_pack / "11.0.0" / "marker").write_text("new", encoding="utf-8")
    target = tc / "dotnet-root/packs" / name
    target.parent.mkdir(parents=True)
    target.symlink_to(new_pack)

    assert pc.sync_dotnet_multiversion_root(tc, system_dotnet_roots=(system,))["changed"]
    assert target.is_dir() and not target.is_symlink()
    assert (target / "10.0.15").is_symlink()
    assert (target / "11.0.0").is_symlink()
    assert (target / "10.0.15" / "marker").read_text() == "old"
    assert (target / "11.0.0" / "marker").read_text() == "new"
    assert sorted(p.name for p in new_pack.iterdir()) == ["11.0.0"]
    before = (target.stat().st_ino, target.stat().st_mtime_ns)
    assert not pc.sync_dotnet_multiversion_root(tc, system_dotnet_roots=(system,))["changed"]
    assert before == (target.stat().st_ino, target.stat().st_mtime_ns)
    (target / "10.0.15").unlink()
    (target / "10.0.15").symlink_to(tmp_path / "missing")
    assert pc.sync_dotnet_multiversion_root(tc, system_dotnet_roots=(system,))["changed"]
    assert (target / "10.0.15").resolve() == (old_pack / "10.0.15").resolve()


def test_dotnet_sync_restores_link_when_publish_fails(tmp_path, monkeypatch):
    from plugin import project_contract as pc

    tc = tmp_path / "toolchains"
    source = tc / "installs/dotnet/11.0.100"
    sdk = source / "sdk/11.0.100"
    sdk.mkdir(parents=True)
    (sdk / "payload").write_text("intact", encoding="utf-8")
    (source / "dotnet").write_text("muxer", encoding="utf-8")
    target = tc / "dotnet-root/sdk/11.0.100"
    target.parent.mkdir(parents=True)
    target.symlink_to(sdk)

    def fail_rename(*_args):
        raise OSError("publish failed")

    monkeypatch.setattr(pc.os, "rename", fail_rename)
    with pytest.raises(OSError, match="publish failed"):
        pc.sync_dotnet_multiversion_root(tc, system_dotnet_roots=())
    assert target.is_symlink()
    assert target.readlink() == sdk
    assert (target / "payload").read_text() == "intact"
    assert list(target.parent.iterdir()) == [target]


def test_dotnet_sync_requires_primary_muxer(tmp_path):
    from plugin import project_contract as pc

    tc = tmp_path / "toolchains"
    (tc / "installs/dotnet/11.0.100/sdk/11.0.100").mkdir(parents=True)
    with pytest.raises(RuntimeError, match="muxer is missing"):
        pc.sync_dotnet_multiversion_root(tc, system_dotnet_roots=())


def test_dotnet_shim_uses_private_scratch_and_fails_closed(tmp_path):
    from plugin import project_contract as pc

    tc = tmp_path / "toolchains"
    source = tc / "installs/dotnet/11.0.100"
    (source / "sdk/11.0.100").mkdir(parents=True)
    (source / "dotnet").write_text(
        '#!/bin/sh\nprintf "%s\\n%s\\n" "$XDG_RUNTIME_DIR" "$DOTNET_ROOT"\n', encoding="utf-8"
    )
    pc.sync_dotnet_multiversion_root(tc, system_dotnet_roots=())
    shim = tc / "shims/dotnet"
    scratch = tmp_path / "scratch"
    scratch.mkdir(mode=0o700)
    env = {**os.environ, "TMPDIR": str(scratch), "XDG_RUNTIME_DIR": str(tmp_path)}
    proc = subprocess.run([shim], env=env, capture_output=True, text=True, check=True)
    runtime, root = proc.stdout.splitlines()
    assert Path(runtime).parent == scratch
    assert Path(runtime).stat().st_mode & 0o777 == 0o700
    assert root == str(tc / "dotnet-root")
    env["XDG_RUNTIME_DIR"] = runtime
    proc = subprocess.run([shim], env=env, capture_output=True, text=True, check=True)
    assert proc.stdout.splitlines()[0] == runtime
    env.pop("TMPDIR")
    env["XDG_RUNTIME_DIR"] = str(tmp_path)
    proc = subprocess.run([shim], env=env, capture_output=True, text=True, check=True)
    assert proc.stdout.splitlines()[0] == str(tmp_path)
    env["TMPDIR"] = str(scratch / "missing")
    proc = subprocess.run([shim], env=env, capture_output=True, text=True)
    assert proc.returncode != 0 and not proc.stdout
    env["TMPDIR"] = ""
    proc = subprocess.run([shim], env=env, capture_output=True, text=True)
    assert proc.returncode != 0 and not proc.stdout


def test_structured_decisions_publication_and_dotnet_root(tmp_path):
    from plugin import gates_and_blockers as gb
    from plugin import project_contract as pc

    fake_kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)

    # 1. Pending publication is observed without changing its contents.
    inst_dir = ctx.hermes_root / "installs" / "deadbeef"
    inst_dir.mkdir(parents=True)
    pub_file = inst_dir / "publication.json"
    pub_bytes = b"\xffnot a valid journal\x00"
    pub_file.write_bytes(pub_bytes)
    tmp_pub = ctx.hermes_root / "profiles" / "reviewer" / ".publish-1234"
    temp_bytes = b"\x00publication in progress\xff"
    tmp_pub.write_bytes(temp_bytes)

    ebusy_card = {
        "status": "blocked",
        "last_failure_error": "hermes: cannot recover dependency publication: [Errno 16] Device or resource busy",
    }
    assert gb.classify_blocker(ebusy_card)["category"] == "needs_capability"
    assert gb.classify_blocker(ebusy_card)["auto_recoverable"] is True

    publication = pc.reconcile_hermes_publications(ctx.hermes_root)
    assert publication["ok"] is False
    assert publication["pending_journals"] == [str(pub_file)]
    assert publication["pending_temp_files"] == [str(tmp_pub)]
    assert "operador" in publication["detail"]
    assert pub_file.read_bytes() == pub_bytes
    assert tmp_pub.read_bytes() == temp_bytes

    # 2. Multi-version .NET root unification & broken install cleanup
    tc_dir = tmp_path / "toolchains_multi"
    broken = tc_dir / "installs" / "dotnet" / "11.0.99" / "sdk"
    broken.mkdir(parents=True)  # empty sdk/ dir -> broken install
    assert pc.cleanup_broken_toolchain_installs(tc_dir)
    assert not (tc_dir / "installs" / "dotnet" / "11.0.99").exists()

    sys_dotnet = tmp_path / "sys_dotnet"
    (sys_dotnet / "sdk" / "10.0.115").mkdir(parents=True)
    (sys_dotnet / "host" / "fxr" / "10.0.0").mkdir(parents=True)
    (sys_dotnet / "dotnet").write_text("#!/bin/sh\necho dotnet10\n", encoding="utf-8")

    tc_dotnet11 = tc_dir / "installs" / "dotnet" / "11.0.100"
    (tc_dotnet11 / "sdk" / "11.0.100").mkdir(parents=True)
    (tc_dotnet11 / "host" / "fxr" / "11.0.0").mkdir(parents=True)
    (tc_dotnet11 / "dotnet").write_text("#!/bin/sh\necho dotnet11\n", encoding="utf-8")

    sync_res = pc.sync_dotnet_multiversion_root(tc_dir, system_dotnet_roots=(sys_dotnet,))
    assert sync_res["ok"] is True
    assert sync_res["sdks"] == ["10.0.115", "11.0.100"]
    assert (tc_dir / "dotnet-root" / "sdk" / "10.0.115").is_dir()
    assert (tc_dir / "dotnet-root" / "sdk" / "11.0.100").is_dir()
    assert (tc_dir / "dotnet-root" / "dotnet").is_file()
    assert not (tc_dir / "dotnet-root" / "dotnet").is_symlink()
    assert (tc_dir / "shims" / "dotnet").is_file()

    # 3. Real decisions only: no synthetic `G\d+` cards, no prose interview parser
    assert not hasattr(gb, "extract_decision_interview")
    assert not hasattr(gb, "_HUMAN_TITLE_RE")
    fake_g = {"id": "9", "title": "G02 — Regras Financeiras", "status": "ready", "assignee": "engineer"}
    assert gb.classify_blocker(fake_g)["blocked"] is False
    assert gb.build_decision_request(fake_g) is None

    plan = cp.create_card(
        ctx,
        title="Aprovar plano: rateio proporcional",
        body="Plano em .spec/rateio.md",
        assignee="architect-lead",
        triage=True,
    )["card"]
    child_card = fake_kb.create_card(title="Implementar cálculo", assignee="engineer", parents=(plan["id"],))
    plan["children"] = [{"id": child_card["id"], "title": child_card["title"], "status": child_card["status"]}]
    assert gb.classify_blocker(plan)["category"] == "needs_decision"
    dr_plan = gb.build_decision_request(plan)
    assert dr_plan is not None and "interview" not in dr_plan
    assert dr_plan["decision_kind"] == "spec_approval"
    assert dr_plan["recommendation"]["action"] == "approve_gate"
    assert dr_plan["blocks_children"][0]["id"] == child_card["id"]

    loop_cap = {
        "id": "77", "title": "Implementar /healthz", "status": "blocked", "assignee": "engineer", "block_kind": "needs_input",
        "blocked_reason": "Meso-loop: 3 ciclos CI-fix esgotados em abc123. Decisão humana necessária.",
    }
    dr_loop = gb.build_decision_request(loop_cap)
    assert dr_loop["decision_kind"] == "loop_escalation"
    assert dr_loop["question"].startswith("Meso-loop: 3 ciclos CI-fix")

    review = {"id": "78", "title": "PR pronto", "status": "review", "assignee": "reviewer"}
    assert gb.build_decision_request(review)["decision_kind"] == "merge_approval"

    # Compat shim: answers are recorded verbatim as a structured decision note (no prose parsing)
    sub_res = cp.submit_decision_interview(
        ctx,
        task_id=plan["id"],
        answers=[{"id": "q1", "topic": "Rateio", "question": "Regras de rateio", "answer": "Proporcional à renda"}],
        note="Aprovado para qualquer módulo.",
        actor="operator",
    )
    assert plan["status"] == "done"
    assert sub_res["propagated_children"] == 1
    assert "Proporcional à renda" in child_card["comments"][0]["body"]
    assert sub_res["decision_record"].startswith("## Ata de Decisão Aprovada [actor=operator]")

    # 4. Card creation infers repo from board and populates completion_contract
    c_worker = cp.create_card(ctx, title="Atualizar dependências", body="Atualizar SDK e pacotes", assignee="engineer", repo="example-org/demo-app")["card"]
    assert c_worker["completion_contract"] == "example-org/demo-app"
    assert "Repo: example-org/demo-app" in (c_worker.get("body") or "")


def test_create_card_goal_mode_defaults_and_overrides(tmp_path):
    fake_kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)

    eng_default = cp.create_card(
        ctx,
        title="Implementar endpoint",
        body="Implementar /health",
        assignee="engineer",
        repo="example-org/demo-app",
    )["card"]
    assert eng_default["goal_mode"] is False
    assert eng_default.get("goal_max_turns") is None

    eng_override_off = cp.create_card(
        ctx,
        title="Sem goal loop",
        body="Implementar ajuste simples",
        assignee="engineer",
        repo="example-org/demo-app",
        goal_mode=False,
    )["card"]
    assert eng_override_off["goal_mode"] is False
    assert "goal_max_turns" not in eng_override_off

    eng_override_turns = cp.create_card(
        ctx,
        title="Turns customizados",
        body="Implementar ajuste focado conforme .spec/focused-slice.md",
        assignee="engineer",
        repo="example-org/demo-app",
        goal_mode=True,
        goal_max_turns=6,
        workflow_template_id="feature-slice",
        current_step_key="implement",
    )["card"]
    assert eng_override_turns["goal_mode"] is True
    assert eng_override_turns["goal_max_turns"] == 6
    assert eng_override_turns["workflow_template_id"] == "feature-slice"
    assert eng_override_turns["current_step_key"] == "implement"

    rev_card = cp.create_card(
        ctx,
        title="Auditoria dedicada",
        body="Auditar superfície",
        assignee="reviewer",
        repo="example-org/demo-app",
    )["card"]
    assert "goal_mode" not in rev_card
    assert "goal_max_turns" not in rev_card

    lead_card = cp.create_card(ctx, title="G01 — Decidir", assignee="architect-lead")["card"]
    assert "goal_mode" not in lead_card


def test_launch_workflow_single_card_review_and_sdlc_metadata(tmp_path, monkeypatch):
    monkeypatch.setattr(cp.boards, "verify_onboarding_target", lambda repo: {"repo": repo})
    fake_kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)

    for tpl_id, expected_step in (
        ("routine-fix", "fix"),
        ("feature-slice", "implement"),
        ("architecture-initiative", "implement"),
        ("repo-onboarding", "onboard"),
        ("baseline-remediation", "remediate"),
    ):
        launched = cp.launch_workflow(
            ctx,
            template_id=tpl_id,
            summary=f"Resumo {tpl_id}",
            repo="example-org/demo-app",
            description="Alterar tests/test_app.py conforme .spec/app-slice.md",
            auto_dispatch=False,
        )
        assert len(launched["cards"]) == 1, tpl_id
        card = launched["cards"][0]
        assert card["assignee"] == "engineer"
        assert card["goal_mode"] is False
        assert card.get("goal_max_turns") is None
        assert card["workflow_template_id"] == tpl_id
        assert card["current_step_key"] == expected_step
        assert card["completion_contract"] == "example-org/demo-app"

    _add_template(
        ctx,
        {
            "id": "dedicated-audit",
            "name": "Dedicated Audit",
            "description": "Standalone reviewer audit",
            "steps": [
                {
                    "id": "audit",
                    "title": "Audit: {summary}",
                    "assignee": "reviewer",
                    "priority": 3,
                    "depends_on_previous": False,
                    "instructions": "Repo: {repo}\n\n{description}",
                }
            ],
        },
    )
    sec = cp.launch_workflow(
        ctx,
        template_id="dedicated-audit",
        summary="Auth audit",
        repo="example-org/demo-app",
        description="Auditar RBAC",
        auto_dispatch=False,
    )
    assert len(sec["cards"]) == 1
    assert sec["cards"][0]["assignee"] == "reviewer"
    assert "goal_mode" not in sec["cards"][0]
    assert sec["cards"][0]["workflow_template_id"] == "dedicated-audit"
    assert sec["cards"][0]["current_step_key"] == "audit"

    _add_template(
        ctx,
        {
            "id": "single-shot-eng",
            "name": "Single Shot",
            "description": "Explicit goal_mode false",
            "steps": [
                {
                    "id": "oneshot",
                    "title": "Oneshot: {summary}",
                    "assignee": "engineer",
                    "priority": 1,
                    "depends_on_previous": False,
                    "goal_mode": False,
                    "instructions": "Repo: {repo}\n\n{description}",
                }
            ],
        },
    )
    oneshot = cp.launch_workflow(
        ctx,
        template_id="single-shot-eng",
        summary="Patch",
        repo="example-org/demo-app",
        description="Simple edit",
        auto_dispatch=False,
    )
    assert len(oneshot["cards"]) == 1
    assert oneshot["cards"][0]["goal_mode"] is False
    assert oneshot["cards"][0]["workflow_template_id"] == "single-shot-eng"
    assert oneshot["cards"][0]["current_step_key"] == "oneshot"


def test_hermes_kanban_adapter_create_card_propagates_goal_and_sdlc_metadata(tmp_path, monkeypatch):
    import sqlite3
    import types
    from contextlib import contextmanager
    from types import SimpleNamespace

    # Case 1: create_task accepts goal_mode/goal_max_turns, while workflow_template_id/current_step_key fall back to UPDATE
    full_db = tmp_path / "full.db"
    conn_full = sqlite3.connect(full_db)
    conn_full.row_factory = sqlite3.Row
    conn_full.execute(
        "CREATE TABLE tasks ("
        "id TEXT PRIMARY KEY, title TEXT, body TEXT, assignee TEXT, status TEXT, priority INTEGER, "
        "completion_contract TEXT, goal_mode INTEGER DEFAULT 0, goal_max_turns INTEGER, "
        "workflow_template_id TEXT, current_step_key TEXT)"
    )
    conn_full.commit()
    conn_full.close()

    def make_fake_hermes(db_path: Path, *, with_goal_args: bool):
        pkg = types.ModuleType("hermes_cli")
        db_mod = types.ModuleType("hermes_cli.kanban_db")
        conn_mod = types.ModuleType("hermes_cli.kanban_db_connect")
        db_mod.DEFAULT_BOARD = "default"
        db_mod.board_exists = lambda _b: True
        db_mod.get_current_board = lambda: "default"
        db_mod.init_db = lambda board=None: None

        @contextmanager
        def write_txn(conn):
            yield conn
            conn.commit()

        db_mod.write_txn = write_txn

        if with_goal_args:
            def create_task(
                conn, *, title, body=None, assignee=None, created_by=None,
                priority=0, parents=(), triage=False, board=None,
                goal_mode=False, goal_max_turns=None,
            ):
                tid = "t_full_1"
                conn.execute(
                    "INSERT INTO tasks (id, title, body, assignee, status, priority, goal_mode, goal_max_turns) "
                    "VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
                    (tid, title, body, assignee, "ready", priority, int(bool(goal_mode)), goal_max_turns),
                )
                return tid
        else:
            def create_task(
                conn, *, title, body=None, assignee=None, created_by=None,
                priority=0, parents=(), triage=False, board=None,
            ):
                tid = "t_min_1"
                conn.execute(
                    "INSERT INTO tasks (id, title, body, assignee, status, priority) VALUES (?, ?, ?, ?, ?, ?)",
                    (tid, title, body, assignee, "ready", priority),
                )
                return tid

        def get_task(conn, tid):
            row = conn.execute("SELECT * FROM tasks WHERE id = ?", (tid,)).fetchone()
            return SimpleNamespace(**dict(row)) if row else None

        db_mod.create_task = create_task
        db_mod.get_task = get_task

        @contextmanager
        def connect_closing(board=None):
            c = sqlite3.connect(db_path)
            c.row_factory = sqlite3.Row
            try:
                yield c
            finally:
                c.close()

        conn_mod.connect_closing = connect_closing
        pkg.kanban_db = db_mod
        pkg.kanban_db_connect = conn_mod
        return {"hermes_cli": pkg, "hermes_cli.kanban_db": db_mod, "hermes_cli.kanban_db_connect": conn_mod}

    for name, mod in make_fake_hermes(full_db, with_goal_args=True).items():
        monkeypatch.setitem(sys.modules, name, mod)

    adapter = cp._HermesKanbanAdapter(tmp_path / "hermes-home")
    res_full = adapter.create_card(
        title="Implementar",
        body="Repo: example-org/demo",
        assignee="engineer",
        repo="example-org/demo",
        goal_mode=True,
        goal_max_turns=12,
        workflow_template_id="feature-slice",
        current_step_key="implement",
    )
    assert res_full["goal_mode"] is True
    assert res_full["goal_max_turns"] == 12
    assert res_full["workflow_template_id"] == "feature-slice"
    assert res_full["current_step_key"] == "implement"

    # Case 2: minimal schema without those 4 columns must not fail
    min_db = tmp_path / "min.db"
    conn_min = sqlite3.connect(min_db)
    conn_min.execute("CREATE TABLE tasks (id TEXT PRIMARY KEY, title TEXT, body TEXT, assignee TEXT, status TEXT, priority INTEGER)")
    conn_min.commit()
    conn_min.close()

    for name, mod in make_fake_hermes(min_db, with_goal_args=False).items():
        monkeypatch.setitem(sys.modules, name, mod)

    res_min = adapter.create_card(
        title="Minimal",
        body="Repo: example-org/demo",
        assignee="engineer",
        goal_mode=True,
        goal_max_turns=12,
        workflow_template_id="feature-slice",
        current_step_key="implement",
    )
    assert res_min["id"] == "t_min_1"
    assert "goal_mode" not in res_min


def test_plugin_api_create_card_forwards_goal_and_sdlc_fields(monkeypatch):
    pytest.importorskip("fastapi")
    mod_name = "plugin_api_goal_test"
    spec = importlib.util.spec_from_file_location(mod_name, PLUGIN_DIR / "dashboard" / "plugin_api.py")
    assert spec and spec.loader
    api_mod = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, mod_name, api_mod)
    spec.loader.exec_module(api_mod)

    captured: dict = {}

    def fake_create_card(ctx, **kwargs):
        captured.update(kwargs)
        return {"card": {"id": "1", **kwargs}}

    monkeypatch.setattr(api_mod, "_ctx", lambda: object())
    monkeypatch.setattr(api_mod.cp, "create_card", fake_create_card)

    payload = api_mod.CreateCardBody(
        title="Feature",
        body="Implementar conforme .spec/demo.md",
        assignee="engineer",
        repo="example-org/demo",
        goal_mode=False,
        goal_max_turns=7,
        workflow_template_id="feature-slice",
        current_step_key="implement",
    )
    out = api_mod.create_card(payload)
    assert captured["goal_mode"] is False
    assert captured["goal_max_turns"] == 7
    assert captured["workflow_template_id"] == "feature-slice"
    assert captured["current_step_key"] == "implement"
    assert out["card"]["goal_max_turns"] == 7


def test_plugin_api_http_routes_keep_csrf_actor_and_interview_shim(tmp_path, monkeypatch):
    fastapi = pytest.importorskip("fastapi")
    from fastapi.testclient import TestClient

    mod_name = "plugin_api_http_test"
    spec = importlib.util.spec_from_file_location(mod_name, PLUGIN_DIR / "dashboard" / "plugin_api.py")
    assert spec and spec.loader
    api_mod = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, mod_name, api_mod)
    spec.loader.exec_module(api_mod)

    fake_kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)
    monkeypatch.setattr(api_mod, "_ctx", lambda: ctx)
    monkeypatch.setattr(api_mod.cp.fp, "observer_available", lambda: False)
    monkeypatch.setattr(api_mod.cp.urllib.request, "urlopen", lambda *a, **k: (_ for _ in ()).throw(OSError("offline")))
    app = fastapi.FastAPI()
    app.include_router(api_mod.router)
    client = TestClient(app)

    plan = fake_kb.create_card(title="Aprovar plano", assignee="architect-lead", triage=True)
    child = fake_kb.create_card(title="Implementar", assignee="engineer", parents=(plan["id"],))

    evil = client.post("/workflows/cards/interview", json={"task_id": plan["id"], "action": "approve_gate"},
                       headers={"Origin": "https://evil.example.com"})
    assert evil.status_code == 403 and plan["status"] == "triage"

    res = client.post(
        "/workflows/cards/interview",
        json={"task_id": plan["id"], "action": "approve_gate", "answers": {"Escopo": "Somente API"}, "note": "ok"},
        headers={"Origin": "http://127.0.0.1:9119", "X-Aitown-Actor": "operator (desktop)"},
    )
    assert res.status_code == 200, res.text
    body = res.json()
    assert plan["status"] == "done" and plan["last_actor"] == "operator (desktop)"
    assert body["decision_record"].startswith("## Ata de Decisão Aprovada [actor=operator (desktop)]")
    assert "**Escopo**: Somente API" in body["decision_record"]
    assert "Somente API" in child["comments"][0]["body"]

    wf = client.get("/workflows").json()
    assert wf["tracks"] == ["routine-fix", "feature-slice", "architecture-initiative", "repo-onboarding", "baseline-remediation"]
    assert "by_stage" in wf["devsecops"] and all("devsecops" in t for t in wf["tasks"])
    metrics = client.get("/metrics").json()
    assert "zero_touch_execution_rate_pct" in metrics["dora_sec"] and "devsecops" in metrics
    delivery = client.get("/delivery").json()
    assert set(delivery["environments"]) == {"staging", "production", "platform"}
    dr = client.get("/decision-requests").json()
    assert all("interview" not in item for item in dr["decision_requests"])


def test_hermes_kanban_adapter_root_env_clears_pins_for_lead_and_keeps_worker_fence(tmp_path, monkeypatch):
    from plugin import boards as plugin_boards

    root = tmp_path / "hermes-home"
    adapter = plugin_boards._HermesKanbanAdapter(root)
    lead_home = str(root / "profiles" / "architect-lead")
    factory_db = str(root / "kanban" / "boards" / "factory" / "kanban.db")
    monkeypatch.setenv("HERMES_HOME", lead_home)
    monkeypatch.setenv("HERMES_PROFILE", "architect-lead")
    monkeypatch.setenv("HERMES_KANBAN_TASK", "t_0b63110e")
    monkeypatch.setenv("HERMES_KANBAN_HOME", str(root))
    monkeypatch.setenv("HERMES_KANBAN_BOARD", "factory")
    monkeypatch.setenv("HERMES_KANBAN_DB", factory_db)
    monkeypatch.setenv("HERMES_KANBAN_WORKSPACES_ROOT", str(root / "kanban" / "boards" / "factory" / "workspaces"))
    monkeypatch.setenv("HERMES_KANBAN_ATTACHMENTS_ROOT", str(root / "kanban" / "boards" / "factory" / "attachments"))

    with adapter._root_env():
        assert os.environ.get("HERMES_HOME") == str(root)
        assert "HERMES_PROFILE" not in os.environ
        assert os.environ.get("HERMES_KANBAN_TASK") == "t_0b63110e"
        for key in plugin_boards._HermesKanbanAdapter._KANBAN_ENV_KEYS:
            assert key not in os.environ, key

    assert os.environ.get("HERMES_HOME") == lead_home
    assert os.environ.get("HERMES_PROFILE") == "architect-lead"
    assert os.environ.get("HERMES_KANBAN_BOARD") == "factory"
    assert os.environ.get("HERMES_KANBAN_DB") == factory_db

    worker_home = str(root / "profiles" / "engineer")
    default_db = str(root / "kanban.db")
    monkeypatch.setenv("HERMES_HOME", worker_home)
    monkeypatch.delenv("HERMES_PROFILE", raising=False)
    monkeypatch.setenv("HERMES_KANBAN_TASK", "t_00511647")
    monkeypatch.setenv("HERMES_KANBAN_BOARD", "default")
    monkeypatch.setenv("HERMES_KANBAN_DB", default_db)

    with adapter._root_env():
        assert os.environ.get("HERMES_HOME") == str(root)
        assert os.environ.get("HERMES_KANBAN_BOARD") == "default"
        assert os.environ.get("HERMES_KANBAN_DB") == default_db

    assert os.environ.get("HERMES_HOME") == worker_home
    assert os.environ.get("HERMES_KANBAN_BOARD") == "default"
    assert os.environ.get("HERMES_KANBAN_DB") == default_db


def test_sync_goal_directive_in_body_prepends_replaces_and_redacts():
    from plugin import boards as plugin_boards

    long_tail = "Critério antigo de spec: publicar .spec/dotnet11-upgrade.md.\n" + ("X" * 2400)
    first = plugin_boards.sync_goal_directive_in_body(
        long_tail,
        "UNBLOCK: usar Wolverine 6 estável com token ghp_" + ("A1b2C3d4E5" * 4),
        actor="operator (telegram)",
    )
    assert first.startswith(plugin_boards.GOAL_UPDATE_START)
    assert "[Direção atual autorizada por operator (telegram)]" in first
    assert "Wolverine 6 estável" in first
    assert "ghp_" not in first
    # O cabeçalho deve caber integralmente na janela de 2000 chars usada por goals.py:_truncate.
    head = first[:2000]
    assert plugin_boards.GOAL_UPDATE_END in head and "Wolverine 6 estável" in head

    second = plugin_boards.sync_goal_directive_in_body(
        first,
        "Nova direção: prosseguir no PR de implementação sem re-solicitar spec.",
        actor="operator",
    )
    assert second.count(plugin_boards.GOAL_UPDATE_START) == 1
    assert "Wolverine 6 estável" not in second
    assert "Nova direção: prosseguir no PR de implementação" in second
    assert "Critério antigo de spec" in second


def test_hermes_kanban_adapter_unblock_and_gate_sync_goal_directive_only_for_goal_mode(tmp_path, monkeypatch):
    import sqlite3
    import types
    from contextlib import contextmanager
    from plugin import boards as plugin_boards

    conn = sqlite3.connect(":memory:")
    conn.row_factory = sqlite3.Row
    conn.executescript(
        """
        CREATE TABLE tasks (
            id TEXT PRIMARY KEY,
            title TEXT,
            body TEXT,
            status TEXT,
            assignee TEXT,
            priority INTEGER DEFAULT 1,
            goal_mode INTEGER DEFAULT 0,
            current_run_id INTEGER,
            claim_lock TEXT,
            claim_expires INTEGER,
            worker_pid INTEGER,
            consecutive_failures INTEGER DEFAULT 0,
            last_failure_error TEXT,
            block_kind TEXT,
            block_recurrences INTEGER DEFAULT 0,
            workspace_path TEXT,
            completion_contract TEXT
        );
        CREATE TABLE task_links (parent_id TEXT, child_id TEXT);
        CREATE TABLE task_comments (id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT, author TEXT, body TEXT, created_at INTEGER);
        CREATE TABLE task_events (id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT, run_id INTEGER, kind TEXT, payload TEXT, created_at INTEGER);
        """
    )
    conn.execute(
        "INSERT INTO tasks (id, title, body, status, assignee, goal_mode) VALUES (?, ?, ?, ?, ?, ?)",
        ("t_goal", "Upgrade .NET 11", "Especificação original no corpo.", "blocked", "engineer", 1),
    )
    conn.execute(
        "INSERT INTO tasks (id, title, body, status, assignee, goal_mode) VALUES (?, ?, ?, ?, ?, ?)",
        ("t_plain", "Rever PR", "Checklist simples.", "blocked", "reviewer", 0),
    )
    conn.execute(
        "INSERT INTO tasks (id, title, body, status, assignee, goal_mode) VALUES (?, ?, ?, ?, ?, ?)",
        ("t_gate", "G01 — Spec", "Aprovar spec.", "triage", "architect-lead", 0),
    )
    conn.execute(
        "INSERT INTO tasks (id, title, body, status, assignee, goal_mode) VALUES (?, ?, ?, ?, ?, ?)",
        ("t_child", "Implementar slice", "Primeiro validar spec.", "todo", "engineer", 1),
    )
    conn.execute("INSERT INTO task_links VALUES ('t_gate', 't_child')")
    conn.commit()

    edit_calls: list[tuple[str, str]] = []
    fake_kb_mod = types.ModuleType("hermes_cli.kanban_db")
    fake_kb_mod.DEFAULT_BOARD = "default"
    fake_kb_mod.get_current_board = lambda: "default"
    fake_kb_mod.board_exists = lambda _b: True
    fake_kb_mod.init_db = lambda board=None: None
    fake_kb_mod.recompute_ready = lambda _c: 0
    fake_kb_mod.add_comment = lambda c, tid, author, body: c.execute(
        "INSERT INTO task_comments (task_id, author, body, created_at) VALUES (?, ?, ?, 100)",
        (tid, author, body),
    )

    @contextmanager
    def _write_txn(_c):
        yield

    def _get_task(c, tid):
        row = c.execute("SELECT * FROM tasks WHERE id = ?", (tid,)).fetchone()
        return types.SimpleNamespace(**dict(row)) if row else None

    def _edit_task(c, tid, *, body=None, **_kw):
        if body is not None:
            edit_calls.append((tid, body))
            c.execute("UPDATE tasks SET body = ? WHERE id = ?", (body, tid))
            return True
        return False

    def _unblock_task(c, tid):
        c.execute("UPDATE tasks SET status = 'ready' WHERE id = ?", (tid,))
        return True

    def _promote_task(c, tid, **_kw):
        c.execute("UPDATE tasks SET status = 'ready' WHERE id = ?", (tid,))
        return True, "ok"

    def _complete_task(c, tid, **_kw):
        c.execute("UPDATE tasks SET status = 'done' WHERE id = ?", (tid,))
        return True

    fake_kb_mod.write_txn = _write_txn
    fake_kb_mod.get_task = _get_task
    fake_kb_mod.edit_task = _edit_task
    fake_kb_mod.unblock_task = _unblock_task
    fake_kb_mod.promote_task = _promote_task
    fake_kb_mod.complete_task = _complete_task

    fake_connect_mod = types.ModuleType("hermes_cli.kanban_db_connect")

    @contextmanager
    def _connect_closing(board=None):
        yield conn

    fake_connect_mod.connect_closing = _connect_closing

    fake_pkg = types.ModuleType("hermes_cli")
    fake_pkg.kanban_db = fake_kb_mod
    fake_pkg.kanban_db_connect = fake_connect_mod
    monkeypatch.setitem(sys.modules, "hermes_cli", fake_pkg)
    monkeypatch.setitem(sys.modules, "hermes_cli.kanban_db", fake_kb_mod)
    monkeypatch.setitem(sys.modules, "hermes_cli.kanban_db_connect", fake_connect_mod)

    adapter = plugin_boards._HermesKanbanAdapter(tmp_path)
    adapter.transition_card(task_id="t_goal", action="unblock", note="Usar Wolverine 6 estável com .NET 11.", actor="operator (telegram)")
    adapter.transition_card(task_id="t_plain", action="unblock", note="Retomar review.", actor="operator")
    adapter.transition_card(task_id="t_gate", action="approve_gate", note="Spec aprovada para implementação.", actor="operator")

    # Notas internas de auto-recovery não podem sobrescrever a direção humana vigente no body.
    conn.execute("UPDATE tasks SET status = 'blocked' WHERE id = 't_goal'")
    adapter.transition_card(
        task_id="t_goal",
        action="unblock",
        note="Auto-recovery (transient): reaberta [factory-recovery=transient:timeout]",
        actor="recovery-engine",
    )

    assert [tid for tid, _ in edit_calls] == ["t_goal", "t_child"]
    goal_body = conn.execute("SELECT body FROM tasks WHERE id = 't_goal'").fetchone()["body"]
    plain_body = conn.execute("SELECT body FROM tasks WHERE id = 't_plain'").fetchone()["body"]
    child_body = conn.execute("SELECT body FROM tasks WHERE id = 't_child'").fetchone()["body"]
    assert goal_body.startswith(plugin_boards.GOAL_UPDATE_START)
    assert "Usar Wolverine 6 estável com .NET 11." in goal_body
    assert "Especificação original no corpo." in goal_body
    assert plain_body == "Checklist simples."
    assert child_body.startswith(plugin_boards.GOAL_UPDATE_START)
    assert "Gate t_gate (G01 — Spec) aprovado: Spec aprovada para implementação." in child_body
    conn.close()


def test_dynamic_instruction_write_approval_classification_and_transition(tmp_path, monkeypatch):
    import sqlite3
    from plugin import instruction_guard as ig
    from plugin import tools

    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    reason = (
        "A escrita protegida de AGENTS.md foi bloqueada pelo controle determinístico de escrita; "
        "solicito [allow-instruction-write=AGENTS.md]."
    )
    card = kb.create_card(
        title="Atualizar guia de repositório",
        assignee="engineer",
        blocked=True,
        body="Repo: acme/app\nAtualizar AGENTS.md",
    )
    card["block_kind"] = "needs_input"
    card["blocked_reason"] = reason

    pr_card = kb.create_card(
        title="Draft PR pronto",
        assignee="engineer",
        blocked=True,
        body="Repo: acme/app",
    )
    pr_card["block_kind"] = "needs_input"
    pr_card["blocked_reason"] = "Draft PR #1 pronto para revisão/merge humano; altera AGENTS.md e .woodpecker/ci.yaml."

    dr_list = cp.get_decision_requests(ctx)["decision_requests"]
    dr_by_id = {d["task_id"]: d for d in dr_list}
    dr = dr_by_id[card["id"]]
    assert dr["decision_kind"] == "instruction_write_approval"
    assert dr["requested_instruction_targets"] == ["AGENTS.md"]
    assert dr["recommendation"]["action"] == "unblock"
    assert dr["recommendation"]["allow_instruction_write"] == ["AGENTS.md"]
    assert dr["commands"]["authorize_instruction"] == f"/factory unblock {card['id']} --allow-instruction AGENTS.md"
    assert dr_by_id[pr_card["id"]]["decision_kind"] == "blocked"
    assert dr_by_id[pr_card["id"]]["requested_instruction_targets"] == []

    att = cp.get_attention(ctx)
    att_item = next(n for n in att["needs_you"] if n["task_id"] == card["id"])
    assert att_item["decision_kind"] == "instruction_write_approval"
    assert att_item["requested_instruction_targets"] == ["AGENTS.md"]

    # Reject forbidden target, untrusted actor, and non-unblock action.
    with pytest.raises(ValueError):
        cp.transition_card(ctx, task_id=card["id"], action="unblock", allow_instruction_write=["SOUL.md"], actor="operator")
    with pytest.raises(ValueError):
        cp.transition_card(ctx, task_id=card["id"], action="unblock", allow_instruction_write=["AGENTS.md"], actor="engineer")
    with pytest.raises(ValueError):
        cp.transition_card(ctx, task_id=card["id"], action="approve_gate", allow_instruction_write=["AGENTS.md"], actor="operator")

    # Happy path via transition_card injects canonical marker and authorizes target.
    res = cp.transition_card(
        ctx,
        task_id=card["id"],
        action="unblock",
        allow_instruction_write=["AGENTS.md"],
        actor="operator (telegram)",
    )
    assert res["authorized_instruction_targets"] == ["AGENTS.md"]
    assert card["status"] == "ready"
    assert any("[allow-instruction-write=AGENTS.md]" in c["body"] and c["author"] == "operator (telegram)" for c in card["comments"])

    # Slash command variants: --allow-instruction and allow-instruction alias.
    card2 = kb.create_card(title="Card 2", assignee="engineer", blocked=True)
    monkeypatch.setattr(cp.boards, "_kanban", lambda _ctx: kb)
    monkeypatch.setattr(tools.cp, "resolve_hermes_root", lambda: tmp_path)
    out1 = tools.handle_factory_slash_command(f"unblock {card2['id']} --allow-instruction CLAUDE.md Pode ajustar", hermes_root=tmp_path)
    assert "CLAUDE.md" in out1
    assert any("[allow-instruction-write=CLAUDE.md]" in c["body"] for c in card2["comments"])

    card3 = kb.create_card(title="Card 3", assignee="engineer", blocked=True)
    out2 = tools.handle_factory_slash_command(f"allow-instruction {card3['id']} AGENTS.md Liberado", hermes_root=tmp_path)
    assert "AGENTS.md" in out2
    assert any("[allow-instruction-write=AGENTS.md]" in c["body"] for c in card3["comments"])

    # End-to-end SQLite check: server-injected comment from transition_card unlocks instruction_guard.
    db_path = tmp_path / "kanban.db"
    conn = sqlite3.connect(db_path)
    conn.execute("CREATE TABLE tasks (id TEXT PRIMARY KEY, body TEXT, assignee TEXT, created_by TEXT, workflow_template_id TEXT)")
    conn.execute("CREATE TABLE task_comments (id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT, author TEXT, body TEXT)")
    conn.execute("INSERT INTO tasks VALUES ('t_sql', 'body', 'engineer', 'operator', 'feature-slice')")
    conn.execute(
        "INSERT INTO task_comments (task_id, author, body) VALUES ('t_sql', 'operator (telegram)', ?)",
        (card["comments"][-1]["body"],),
    )
    conn.commit()
    conn.close()
    assert "agents.md" in ig.load_authorized_targets("t_sql", env={"HERMES_KANBAN_TASK": "t_sql", "HERMES_KANBAN_DB": str(db_path)})


def test_plugin_api_card_action_forwards_allow_instruction_write(tmp_path, monkeypatch):
    fastapi = pytest.importorskip("fastapi")
    from fastapi.testclient import TestClient

    mod_name = "plugin_api_aiw_test"
    spec = importlib.util.spec_from_file_location(mod_name, PLUGIN_DIR / "dashboard" / "plugin_api.py")
    assert spec and spec.loader
    api_mod = importlib.util.module_from_spec(spec)
    monkeypatch.setitem(sys.modules, mod_name, api_mod)
    spec.loader.exec_module(api_mod)

    fake_kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=fake_kb)
    monkeypatch.setattr(api_mod, "_ctx", lambda: ctx)
    app = fastapi.FastAPI()
    app.include_router(api_mod.router)
    client = TestClient(app)

    card = fake_kb.create_card(title="Autorizar instruções", assignee="engineer", blocked=True)
    res = client.post(
        "/workflows/cards/action",
        json={"task_id": card["id"], "action": "unblock", "allow_instruction_write": ["AGENTS.md"], "auto_dispatch": True},
        headers={"Origin": "http://127.0.0.1:9119", "X-Aitown-Actor": "operator (desktop)"},
    )
    assert res.status_code == 200, res.text
    assert res.json()["authorized_instruction_targets"] == ["AGENTS.md"]
    assert any("[allow-instruction-write=AGENTS.md]" in c["body"] for c in card["comments"])
