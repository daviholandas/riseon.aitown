"""Unit and API tests for Entrega 1 Hub backend improvements in `aitown-governance`."""
from __future__ import annotations

import importlib.util
import json
import os
import shutil
import socketserver
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler
from pathlib import Path
from typing import Any

import pytest
import yaml

REPO = Path(__file__).resolve().parents[1]
PLUGIN_DIR = REPO / "plugin"
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

from plugin import budgets  # noqa: E402
from plugin import control_panel as cp  # noqa: E402
from plugin import factory_platform as fp  # noqa: E402
from plugin import gates_and_blockers as gb  # noqa: E402
from plugin import meso_loop  # noqa: E402
from plugin import project_contract as pc  # noqa: E402
from plugin import sandboxes_panel  # noqa: E402
from plugin.forge.forgejo import ForgejoClient  # noqa: E402
from tests.test_control_panel import FakeKanban, _make_ctx  # noqa: E402


class _UnixHTTPServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


def _start_fake_broker(initial_sandboxes: list[dict[str, Any]] | None = None):
    sock_dir = tempfile.TemporaryDirectory(prefix="aitown-sbx-")
    sock_path = Path(sock_dir.name) / "broker.sock"
    state = {
        "sandboxes": list(initial_sandboxes or []),
        "deleted": [],
    }

    class Handler(BaseHTTPRequestHandler):
        def _send_json(self, code: int, payload: dict[str, Any]) -> None:
            raw = json.dumps(payload).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def do_GET(self) -> None:
            if self.path == "/healthz":
                self._send_json(200, {"ok": True, "runtime": "runsc", "max_concurrent": 3})
                return
            if self.path == "/v1/sandboxes":
                self._send_json(200, {"sandboxes": state["sandboxes"]})
                return
            self._send_json(404, {"error": "not found"})

        def do_DELETE(self) -> None:
            if not self.path.startswith("/v1/sandboxes/"):
                self._send_json(404, {"error": "not found"})
                return
            sid = self.path[len("/v1/sandboxes/"):]
            match = next((s for s in state["sandboxes"] if s.get("id") == sid or s.get("name") == sid), None)
            if match is None:
                self._send_json(404, {"error": "sandbox not found"})
                return
            state["sandboxes"] = [s for s in state["sandboxes"] if s is not match]
            state["deleted"].append(match["id"])
            self._send_json(200, {"removed": True, "id": match["id"]})

        def log_message(self, *args: Any) -> None:
            pass

    srv = _UnixHTTPServer(str(sock_path), Handler)
    th = threading.Thread(target=srv.serve_forever, daemon=True)
    th.start()

    def cleanup() -> None:
        srv.shutdown()
        srv.server_close()
        sock_dir.cleanup()

    return str(sock_path), state, cleanup


def test_parse_pr_url_supports_github_and_forgejo_and_rejects_invalid():
    gh = fp.parse_pr_url("See PR https://github.com/example-org/app-one/pull/42.")
    assert gh == ("https://github.com/example-org/app-one/pull/42", "example-org/app-one", "42")

    fj = fp.parse_pr_url("PR: https://forge.internal.acme.test/acme/api/pulls/7)")
    assert fj == ("https://forge.internal.acme.test/acme/api/pulls/7", "acme/api", "7")

    assert gb._PR_URL_RE.match("https://forge.internal.acme.test/acme/api/pulls/7") is not None
    assert meso_loop._PR_URL_RE.search("https://forge.internal.acme.test/acme/api/pulls/7").groups() == ("acme/api", "7")
    assert fp.parse_pr_url("https://forge.internal.acme.test/acme/api/pulls/0") is None
    assert fp.parse_pr_url("https://forge.internal.acme.test/../evil/pulls/5") is None


def test_forgejo_list_repos_and_discover_tracked_repos_cache(tmp_path, monkeypatch):
    cp._clear_repo_cache()
    calls: list[str] = []

    def fake_requester(method: str, url: str, headers: dict[str, str]):
        calls.append(url)
        assert headers.get("Authorization") == "token fj_lead_dummy"
        return 200, {
            "ok": True,
            "data": [
                {"full_name": "acme/web-app"},
                {"full_name": "acme/ops-gitops"},
                {"full_name": "acme/web-app"},
                {"full_name": "../bad-repo"},
            ],
        }

    client = ForgejoClient(base_url="https://forge.internal.acme.test", token="fj_lead_dummy", requester=fake_requester)
    assert client.list_repos(limit=20) == ["acme/web-app", "acme/ops-gitops"]
    assert len(calls) == 1

    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "forgejo")
    monkeypatch.setenv("AITOWN_FORGEJO_URL", "https://forge.internal.acme.test")
    monkeypatch.setenv("AITOWN_FORGEJO_LEAD_TOKEN", "fj_lead_dummy")
    monkeypatch.setenv("AITOWN_INTERNAL_DOMAIN", "internal.acme.test")

    list_calls = 0

    def fake_list_repos(*, limit: int = 50, token=None, provider=None):
        nonlocal list_calls
        list_calls += 1
        return ["acme/web-app", "acme/new-service"]

    monkeypatch.setattr(cp.fp, "list_repos", fake_list_repos)

    ctx = _make_ctx(tmp_path)
    cfg = cp.load_panel_config(ctx)
    cfg["tracked_repos"] = ["acme/pinned-repo", "acme/web-app"]
    ctx.panel_config_path = tmp_path / "panel.yaml"
    ctx.panel_config_path.write_text(yaml.safe_dump(cfg), encoding="utf-8")

    merged, discovered = cp.discover_tracked_repos(ctx, ttl_seconds=60.0)
    assert discovered == ["acme/web-app", "acme/new-service"]
    assert merged == ["acme/pinned-repo", "acme/web-app", "acme/new-service"]

    # Second call uses cache (no duplicate Forgejo HTTP call)
    merged_cached, _ = cp.discover_tracked_repos(ctx, ttl_seconds=60.0)
    assert merged_cached == merged
    assert list_calls == 1

    wf = cp.get_workflows(ctx)
    assert wf["tracked_repos"] == merged
    assert wf["discovered_repos"] == discovered
    assert wf["forge_provider"] == "forgejo"
    assert wf["forge_configured"] is True
    assert wf["service_links"]["forgejo"] == "https://forge.internal.acme.test"
    assert wf["service_links"]["grafana"] == "https://grafana.internal.acme.test"
    assert wf["service_links"]["kanban"] == "/kanban"


def test_hub_agents_readiness_and_claude_oauth_detection(tmp_path, monkeypatch):
    ctx = _make_ctx(tmp_path)
    monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "forgejo")
    monkeypatch.setenv("AITOWN_FORGEJO_URL", "https://forge.internal.acme.test")
    monkeypatch.setenv("AITOWN_FORGEJO_LEAD_TOKEN", "fj_lead_tok_secret")
    monkeypatch.setenv("AITOWN_FORGEJO_ENGINEER_TOKEN", "fj_eng_tok_secret")
    monkeypatch.setenv("AITOWN_FORGEJO_REVIEWER_TOKEN", "fj_rev_tok_secret")
    monkeypatch.setenv("AITOWN_TELEGRAM_BOT_API_URL", "http://aitown-credential-gateway:8080/telegram")
    monkeypatch.setenv("AITOWN_WOODPECKER_URL", "http://aitown-credential-gateway:8080/woodpecker")
    monkeypatch.setenv("FIRECRAWL_API_URL", "http://aitown-firecrawl:8080")
    monkeypatch.delenv("CLAUDE_CONFIG_DIR", raising=False)

    claude_dir = ctx.hermes_root / "claude"
    claude_dir.mkdir(parents=True)
    (claude_dir / ".credentials.json").write_text(
        json.dumps({"claudeAiOauth": {"accessToken": "claude-secret-access-token"}}),
        encoding="utf-8",
    )
    (ctx.hermes_root / "auth.json").write_text(
        json.dumps({"providers": {"google-ai-ultra": {"token": "goog-secret-tok"}}}),
        encoding="utf-8",
    )

    ag = cp.get_agents(ctx)
    raw_dump = json.dumps(ag)
    for forbidden in ("fj_lead_tok_secret", "fj_eng_tok_secret", "fj_rev_tok_secret", "claude-secret-access-token", "goog-secret-tok"):
        assert forbidden not in raw_dump

    assert ag["forge_provider"] == "forgejo"
    assert ag["credential_gateway_active"] is True
    by_name = {p["name"]: p for p in ag["profiles"]}
    assert all(by_name["architect-lead"]["env_readiness"].values())
    assert all(by_name["engineer"]["env_readiness"].values())
    assert all(by_name["reviewer"]["env_readiness"].values())
    assert "claude-subscription-directsdk-experimental" in by_name["architect-lead"]["oauth_providers"]
    assert "claude-subscription-directsdk-experimental" in by_name["engineer"]["oauth_providers"]
    assert "claude-subscription-directsdk-experimental" not in by_name["reviewer"]["oauth_providers"]
    assert "google-ai-ultra" in by_name["reviewer"]["oauth_providers"]


def test_probe_executor_capabilities_docker_gvisor_ready(tmp_path, monkeypatch):
    sock_path, _, cleanup = _start_fake_broker()
    try:
        monkeypatch.setenv("AITOWN_SANDBOX_BROKER_SOCKET", sock_path)
        monkeypatch.setenv("AITOWN_FORGE_PROVIDER", "forgejo")
        monkeypatch.setenv("AITOWN_FORGEJO_URL", "https://forge.internal.acme.test")
        monkeypatch.setenv("AITOWN_FORGEJO_LEAD_TOKEN", "fj_lead_tok")

        def fake_runner(cmd, **kw):
            if Path(cmd[0]).name == "git" and "--version" in cmd:
                return subprocess.CompletedProcess(cmd, 0, "git version 2.47.3\n", "")
            return subprocess.CompletedProcess(cmd, 1, "", "absent in hermes container")

        orig_which = shutil.which
        monkeypatch.setattr(
            pc.shutil,
            "which",
            lambda name: "/usr/bin/git" if name == "git" else (None if name in {"bwrap", "gh", "mise", "node", "go", "dotnet", "uv"} else orig_which(name)),
        )

        monkeypatch.setattr(pc, "_probe_worker_toolchains", lambda: {
            "ok": True, "detail": "worker verified", "dotnet_sdks": ["11.0.101"],
            "runtimes": {"git": {"available": True}, "mise": {"available": True}},
            "mise_toolchains": {"mise_available": True, "installed": {}, "installable": False},
            "workspaces_writable": {"ok": True, "path": "/workspaces/probe"},
            "build_caches": {"NUGET_PACKAGES": {"ok": True, "path": "/cache/nuget"}},
        })
        ctx = _make_ctx(tmp_path, runner=fake_runner)
        ctx.toolchains_dir = tmp_path / "missing-toolchains"
        report = pc.probe_executor_capabilities(ctx)

        assert report["all_ready"] is True
        assert report["sandbox_mode"] == "docker-gvisor"
        assert report["forge_provider"] == "forgejo"
        caps = report["capabilities"]
        assert caps["sandbox_broker"]["ok"] is True
        assert caps["sandbox_broker"]["runtime"] == "runsc"
        assert caps["sandbox_broker"]["max_concurrent"] == 3
        assert caps["tar_bwrap_openat2"]["applicable"] is False
        assert caps["toolchains_writable"]["applicable"] is False
        assert set(caps["mise_toolchains"]) == {"mise_available", "installable", "installed"}
    finally:
        cleanup()


def test_sandboxes_panel_list_and_terminate_over_unix_socket(tmp_path, monkeypatch):
    sock_path, state, cleanup = _start_fake_broker([
        {"id": "sbx_active_1", "name": "aitown-sbx-42", "task_id": "t_run", "image": "aitown/sandbox-base:1.0.0", "runtime": "runsc", "state": "running"},
        {"id": "sbx_orphan_2", "name": "aitown-sbx-99", "task_id": "t_done", "image": "aitown/sandbox-base:1.0.0", "runtime": "runsc", "state": "running"},
        {"id": "sbx_lead_3", "name": "aitown-sbx-lead", "task_id": "lead-architect-lead", "image": "aitown/sandbox-base:1.0.0", "runtime": "runsc", "state": "running"},
    ])
    try:
        monkeypatch.setenv("AITOWN_SANDBOX_BROKER_SOCKET", sock_path)
        kb = FakeKanban()
        kb.cards.append({"id": "t_run", "title": "Implement healthz", "status": "running", "assignee": "engineer", "board": "default"})
        kb.cards.append({"id": "t_done", "title": "Old card", "status": "done", "assignee": "engineer", "board": "default"})
        ctx = _make_ctx(tmp_path, kanban=kb)

        listed = cp.get_sandboxes(ctx)
        assert listed["available"] is True
        assert listed["runtime"] == "runsc"
        assert listed["max_concurrent"] == 3
        assert listed["active_count"] == 3
        by_id = {item["id"]: item for item in listed["sandboxes"]}
        assert by_id["sbx_active_1"]["orphan"] is False
        assert by_id["sbx_active_1"]["card_title"] == "Implement healthz"
        assert by_id["sbx_orphan_2"]["orphan"] is True
        assert by_id["sbx_lead_3"]["is_lead_scratch"] is True
        assert by_id["sbx_lead_3"]["orphan"] is False

        with pytest.raises(ValueError, match="sandbox_id inválido"):
            cp.terminate_sandbox(ctx, "../escape")

        with pytest.raises(KeyError):
            cp.terminate_sandbox(ctx, "nonexistent-sbx")

        removed = cp.terminate_sandbox(ctx, "sbx_orphan_2", actor="operator", note="orphan cleanup")
        assert removed["ok"] is True
        assert removed["removed"] is True
        assert removed["id"] == "sbx_orphan_2"
        assert "sbx_orphan_2" in state["deleted"]

        after = cp.get_sandboxes(ctx)
        assert after["active_count"] == 2
        assert all(item["id"] != "sbx_orphan_2" for item in after["sandboxes"])

        probes = cp.run_probes(ctx)
        assert probes["probes"]["docker_gvisor"]["ok"] is True
        assert probes["probes"]["docker_gvisor"]["runtime"] == "runsc"
    finally:
        cleanup()


def test_budgets_status_and_clear_halt(tmp_path, monkeypatch):
    kb = FakeKanban()
    now_ts = time.time()
    kb.cards.append({
        "id": "c_over",
        "title": "Expensive card",
        "status": "blocked",
        "assignee": "engineer",
        "board": "default",
        "risk_class": "routine",
        "block_kind": "needs_input",
    })

    class BudgetKanban(FakeKanban):
        def snapshot(self, board=None):
            base = super().snapshot(board=board)
            base["raw_run_rows"] = [
                {
                    "task_id": "c_over",
                    "profile": "engineer",
                    "started_at": now_ts,
                    "input_tokens": 2_000_000,
                    "output_tokens": 100_000,
                    "cost_usd": 4.5,
                }
            ]
            return base

    bkb = BudgetKanban()
    bkb.cards = list(kb.cards)
    bkb.transition_card = kb.transition_card  # type: ignore[method-assign]
    ctx = _make_ctx(tmp_path, kanban=bkb)

    state_file = ctx.hermes_root / budgets.STATE_FILE
    today = budgets._day(now_ts)
    state_file.write_text(
        json.dumps({
            "halted_profiles": {"engineer": {"day": today, "reason": "Budget exceeded: profile engineer daily"}},
            "halted_cards": {"c_over": {"reason": "Budget exceeded: card c_over"}},
            "notified": {
                f"budget:profile:engineer:usd:{today}": today,
                "budget:card:c_over:usd": today,
                "budget:card:other:usd": today,
            },
        }),
        encoding="utf-8",
    )

    status = cp.get_budgets(ctx)
    assert status["available"] is True
    assert status["enabled"] is True
    assert status["halted_count"] == 2
    assert status["breach_count"] >= 1
    eng = next(p for p in status["profiles"] if p["profile"] == "engineer")
    assert eng["halted"] is True
    assert eng["total_tokens"] == 2_100_000
    assert eng["cost_usd"] == 4.5
    card_row = next(c for c in status["cards"] if c["task_id"] == "c_over")
    assert card_row["halted"] is True

    cleared_prof = cp.clear_budget_halt(ctx, scope="profile", subject="engineer", actor="operator")
    assert cleared_prof["was_halted"] is True
    assert cleared_prof["halted_count"] == 1
    assert (state_file.stat().st_mode & 0o777) == 0o600

    cleared_card = cp.clear_budget_halt(
        ctx,
        scope="card",
        subject="c_over",
        board="default",
        unblock=True,
        actor="operator",
        note="Limit raised for final fix",
    )
    assert cleared_card["was_halted"] is True
    assert cleared_card["unblocked"] is True
    assert cleared_card["halted_count"] == 0
    assert bkb.cards[0]["status"] == "ready"

    saved_state = budgets.load_state(state_file)
    assert "budget:card:other:usd" in saved_state.get("notified", {})
    assert "budget:card:c_over:usd" not in saved_state.get("notified", {})

    with pytest.raises(ValueError):
        cp.clear_budget_halt(ctx, scope="invalid", subject="engineer")


def test_card_detail_returns_forgejo_pr_runs_and_budget(tmp_path):
    kb = FakeKanban()
    now_ts = time.time()
    kb.cards.append({
        "id": "c_fj",
        "title": "Fix Forgejo adapter",
        "body": "Repo: acme/api\nPR: https://forge.internal.acme.test/acme/api/pulls/14",
        "status": "review",
        "assignee": "reviewer",
        "board": "default",
        "workflow_template_id": "feature-slice",
        "current_step_key": "implement",
        "goal_mode": True,
        "goal_max_turns": 12,
        "comments": [
            {"author": "engineer", "body": "Token leaked ghp_abcdefghijklmnopqrstuvwxyz0123456789", "created_at": now_ts},
            {"author": "meso-loop", "body": '<!-- riseon-meso-loop {"state":"review_pending","repo":"acme/api","pr_number":14,"ci_fix_attempts":1,"review_rounds":2} -->', "created_at": now_ts},
        ],
        "runs": [
            {"id": 9, "profile": "engineer", "status": "completed", "outcome": "success", "summary": "Opened PR", "started_at": now_ts},
        ],
        "events": [
            {"id": 3, "kind": "status", "payload": {"to": "review"}, "created_at": now_ts},
        ],
    })
    ctx = _make_ctx(tmp_path, kanban=kb)

    detail = cp.get_card_detail(ctx, task_id="c_fj", board="default")
    assert detail["task_id"] == "c_fj"
    assert detail["pr_repo"] == "acme/api"
    assert detail["pr_number"] == 14
    assert detail["card"]["pr_url"] == "https://forge.internal.acme.test/acme/api/pulls/14"
    assert detail["card"]["devsecops"]["review_rounds"] == 2
    assert detail["budget"] is not None
    assert detail["budget"]["risk"] == "feature"
    assert "ghp_abcdefghijklmnopqrstuvwxyz0123456789" not in json.dumps(detail)

    with pytest.raises(KeyError):
        cp.get_card_detail(ctx, task_id="missing_card")
    with pytest.raises(ValueError):
        cp.get_card_detail(ctx, task_id="..")


def test_auxiliary_config_reads_home_yaml_and_supports_subscriptions(tmp_path, monkeypatch):
    ctx = _make_ctx(tmp_path)
    monkeypatch.setenv("MINIMAX_API_KEY", "placeholder")
    monkeypatch.setenv("ZAI_API_KEY", "placeholder")
    claude_dir = ctx.hermes_root / "claude"
    claude_dir.mkdir(parents=True)
    (claude_dir / ".credentials.json").write_text(json.dumps({"oauth": {"token": "claude-tok"}}), encoding="utf-8")

    aux = cp.get_auxiliary_config(ctx)
    assert "minimax" in aux["available_providers"]
    assert "zai" in aux["available_providers"]
    assert "claude-subscription-directsdk-experimental" in aux["available_providers"]
    assert any(r["provider"] == "google-ai-ultra" for r in aux["suggested_routes"])
    assert any(r["provider"] == "claude-subscription-directsdk-experimental" for r in aux["suggested_routes"])
    # Verifies fallback_chain from config/home.yaml is loaded properly
    triage_default_fb = aux["defaults"]["triage_specifier"]["fallback_chain"]
    assert {"minimax", "zai", "kilocode"} <= {item["provider"] for item in triage_default_fb}

    updated = cp.set_auxiliary_config(
        ctx,
        task="triage_specifier",
        provider="claude-subscription-directsdk-experimental",
        model="claude-sonnet-5-5",
        timeout=90,
        fallback_chain=[{"provider": "google-ai-ultra", "model": "gemini-3.5-flash-lite"}],
    )
    assert updated["tasks"]["triage_specifier"]["provider"] == "claude-subscription-directsdk-experimental"
    assert updated["tasks"]["triage_specifier"]["in_sync"] is True


def test_plugin_api_new_routes_and_csrf_enforcement(tmp_path, monkeypatch):
    from fastapi import FastAPI
    from fastapi.testclient import TestClient

    sock_path, _, cleanup = _start_fake_broker([
        {"id": "sbx_api_1", "name": "aitown-sbx-c1", "task_id": "c1", "image": "aitown/sandbox-base:1.0.0", "runtime": "runsc", "state": "running"},
    ])
    try:
        monkeypatch.setenv("AITOWN_SANDBOX_BROKER_SOCKET", sock_path)
        monkeypatch.setenv("AITOWN_INTERNAL_DOMAIN", "internal.acme.test")

        spec = importlib.util.spec_from_file_location("test_entrega1_plugin_api", PLUGIN_DIR / "dashboard" / "plugin_api.py")
        assert spec and spec.loader
        api = importlib.util.module_from_spec(spec)
        sys.modules[spec.name] = api
        spec.loader.exec_module(api)

        kb = FakeKanban()
        kb.cards.append({
            "id": "c1",
            "title": "Test card",
            "body": "PR: https://forge.internal.acme.test/acme/app/pulls/3",
            "status": "blocked",
            "assignee": "engineer",
            "board": "default",
        })
        ctx = _make_ctx(tmp_path, kanban=kb)
        (ctx.hermes_root / budgets.STATE_FILE).write_text(
            json.dumps({"halted_cards": {"c1": {"reason": "limit hit"}}, "halted_profiles": {}}),
            encoding="utf-8",
        )
        monkeypatch.setattr(api, "_ctx", lambda: ctx)

        app = FastAPI()
        app.include_router(api.router)
        client = TestClient(app)

        assert client.get("/sandboxes").status_code == 200
        assert client.get("/sandboxes").json()["active_count"] == 1
        assert client.get("/budgets").status_code == 200
        assert client.get("/budgets").json()["halted_count"] == 1
        card_res = client.get("/workflows/cards/c1")
        assert card_res.status_code == 200
        assert card_res.json()["pr_repo"] == "acme/app"
        assert card_res.json()["pr_number"] == 3
        assert client.get("/workflows/cards/missing").status_code == 404

        # CSRF check blocks untrusted origin on mutating endpoints
        assert client.delete("/sandboxes/sbx_api_1", headers={"Origin": "https://evil.example"}).status_code == 403
        assert client.post("/budgets/clear", json={"scope": "card", "subject": "c1"}, headers={"Origin": "https://evil.example"}).status_code == 403

        del_ok = client.delete(
            "/sandboxes/sbx_api_1?note=done",
            headers={"Origin": "https://hermes.internal.acme.test", "X-Aitown-Actor": "operator (web)"},
        )
        assert del_ok.status_code == 200
        assert del_ok.json()["removed"] is True

        clear_ok = client.post(
            "/budgets/clear",
            json={"scope": "card", "subject": "c1", "unblock": True},
            headers={"Origin": "http://127.0.0.1:9119", "X-Aitown-Actor": "operator (web)"},
        )
        assert clear_ok.status_code == 200
        assert clear_ok.json()["unblocked"] is True
        assert clear_ok.json()["halted_count"] == 0
    finally:
        cleanup()


def test_plugin_api_scopes_overview_and_metrics_by_board_and_persists_default(tmp_path, monkeypatch):
    from fastapi import FastAPI
    from fastapi.testclient import TestClient

    spec = importlib.util.spec_from_file_location("test_board_scope_plugin_api", PLUGIN_DIR / "dashboard" / "plugin_api.py")
    assert spec and spec.loader
    api = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = api
    spec.loader.exec_module(api)

    kb = FakeKanban()
    kb.boards.append({"slug": "sampleapp", "name": "SampleApp", "description": ""})
    kb.cards.extend([
        {"id": "d1", "title": "Default card", "status": "ready", "assignee": "engineer", "board": "default"},
        {"id": "s1", "title": "Delivered", "status": "done", "assignee": "engineer", "board": "sampleapp"},
        {"id": "s2", "title": "Running", "status": "running", "assignee": "reviewer", "board": "sampleapp"},
    ])
    ctx = _make_ctx(tmp_path, kanban=kb)
    monkeypatch.setattr(api, "_ctx", lambda: ctx)
    app = FastAPI()
    app.include_router(api.router)
    client = TestClient(app)

    ov = client.get("/overview?board=sampleapp").json()
    assert [b["slug"] for b in ov["boards"]] == ["default", "sampleapp"]
    assert (ov["current_board"], ov["selected_board"]) == ("default", "sampleapp")
    assert ov["running_cards"] == 1

    m = client.get("/metrics?board=sampleapp").json()
    assert m["kanban_distribution"]["board"] == "sampleapp"
    assert m["kanban_distribution"]["total_tasks"] == 2
    assert m["dora_sec"]["delivered_cards"] == 1
    assert client.get("/metrics").json()["kanban_distribution"]["total_tasks"] == 1

    for path in ("/overview", "/metrics"):
        assert client.get(f"{path}?board=Not%20Valid").status_code == 400, path

    assert client.post("/workflows/boards/switch", json={"slug": "sampleapp"}).json() == {"current": "sampleapp"}
    after = client.get("/overview").json()
    assert (after["current_board"], after["selected_board"]) == ("sampleapp", "sampleapp")
