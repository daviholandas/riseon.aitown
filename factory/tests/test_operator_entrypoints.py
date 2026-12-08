"""Control Panel operator entrypoint contracts."""
from __future__ import annotations

import importlib.util
import sys
from pathlib import Path

import pytest

from pydantic import ValidationError

REPO = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("operator_plugin_api", REPO / "plugin/dashboard/plugin_api.py")
assert spec and spec.loader
api = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = api
spec.loader.exec_module(api)


@pytest.mark.parametrize("payload", [
    {},
    {"dispatch_in_gateway": "false"},
    {"dispatch_in_gateway": 0},
    {"dispatch_in_gateway": None},
    {"dispatch_in_gateway": True, "max_in_progress": 4},
])
def test_dispatcher_rejects_missing_coerced_and_extra_fields(payload):
    with pytest.raises(ValidationError):
        api.DispatcherPatchBody(**payload)


@pytest.mark.parametrize("flag", [True, False])
def test_dispatcher_only_saves_requested_pause(monkeypatch, flag):
    ctx = object()
    calls = []
    monkeypatch.setattr(api, "_ctx", lambda: ctx)
    def save(actual_ctx, *, paused):
        calls.append((actual_ctx, paused))
        return {"dispatcher": {"dispatch_in_gateway": flag}, "restart_required": True}
    monkeypatch.setattr(api.cp, "set_dispatcher_paused", save)
    result = api.update_dispatcher(api.DispatcherPatchBody(dispatch_in_gateway=flag))
    assert calls == [(ctx, not flag)]
    assert result == {"dispatcher": {"dispatch_in_gateway": flag}, "restart_required": True}


def test_persistent_write_routes_are_absent():
    routes = {(route.path, method) for route in api.router.routes for method in route.methods}
    for path, methods in {
        "/workflows/templates": {"POST"},
        "/workflows/templates/{template_id}": {"PUT", "DELETE"},
        "/agents/architect-lead/model": {"PUT"},
        "/agents/{target_profile}/model": {"PUT"},
        "/execution/sandbox-mode": {"PUT"},
        "/governance/policy-overrides": {"PUT", "DELETE"},
        "/delivery/repos": {"PUT"},
    }.items():
        assert not any((path, method) in routes for method in methods)
