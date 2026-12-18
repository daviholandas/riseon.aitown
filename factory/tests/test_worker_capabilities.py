"""Worker capability evidence must come from the broker, without provisioning SDKs."""
from __future__ import annotations

import contextlib
import io
import json
from pathlib import Path
import subprocess
import sys

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from plugin import project_contract as pc
from plugin import sandboxes_panel


def inventory(sdks=("11.0.101",), *, nuget_ok=True):
    return {
        "dotnet_sdks": list(sdks),
        "runtimes": {"git": {"available": True}, "dotnet": {"available": True, "version": "10.0.405"}},
        "mise_toolchains": {"mise_available": True, "installable": False, "installed": {}},
        "workspaces_writable": {"ok": True, "path": "/workspaces/probe"},
        "build_caches": {"NUGET_PACKAGES": {"ok": nuget_ok, "path": "/cache/nuget", "detail": "read-only" if not nuget_ok else "writable; network not tested"}},
    }


def test_worker_probe_unique_private_scratch_and_cleanup(monkeypatch):
    calls = []

    def request(method, path, payload=None, **kwargs):
        calls.append((method, path, payload))
        if method == "DELETE":
            return 200, {"removed": True}
        if path == "/v1/sandboxes":
            assert set(payload) == {"task_id", "memory_mb", "cpus", "ttl_seconds"}
            assert payload["task_id"].startswith("lead-capability-")
            assert payload["memory_mb"] == 512 and payload["ttl_seconds"] == 120
            return 201, {"id": "test-worker"}
        assert payload["command"] == ["python3", "-c", pc._WORKER_TOOLCHAIN_PROBE]
        assert "env" not in payload and payload["timeout_seconds"] == 60
        return 200, {"exit_code": 0, "stdout": json.dumps(inventory())}

    monkeypatch.setattr(pc, "_worker_probe_request", request)
    assert pc._probe_worker_toolchains()["dotnet_sdks"] == ["11.0.101"]
    assert pc._probe_worker_toolchains()["ok"]
    assert calls[0][2]["task_id"] != calls[3][2]["task_id"]
    assert calls[2][:2] == ("DELETE", "/v1/sandboxes/test-worker")


@pytest.mark.parametrize("failure", ["create_timeout", "create_limit", "exec_timeout", "bad_json", "cleanup"])
def test_worker_probe_failure_is_closed_and_always_attempts_cleanup(monkeypatch, failure):
    calls = []

    def request(method, path, payload=None, **kwargs):
        calls.append((method, path, payload))
        if method == "DELETE":
            return (500, {}) if failure == "cleanup" else (404, {})
        if path == "/v1/sandboxes":
            if failure == "create_timeout":
                raise TimeoutError("create response lost")
            return (429, {}) if failure == "create_limit" else (201, {"id": "test-worker"})
        if failure == "exec_timeout":
            return 200, {"exit_code": 0, "timed_out": True, "stdout": json.dumps(inventory())}
        return 200, {"exit_code": 0, "stdout": "{" if failure == "bad_json" else json.dumps(inventory())}

    monkeypatch.setattr(pc, "_worker_probe_request", request)
    result = pc._probe_worker_toolchains()
    assert result["ok"] is False
    assert calls[-1][0] == "DELETE"
    if failure.startswith("create"):
        assert calls[-1][1] == "/v1/sandboxes/aitown-sbx-" + calls[0][2]["task_id"]


def test_executor_does_not_sync_or_trust_hermes_toolchains(tmp_path, monkeypatch):
    from test_card_readiness import _make_ctx
    ctx = _make_ctx(tmp_path)
    for name in ("cleanup_broken_toolchain_installs", "sync_dotnet_multiversion_root"):
        monkeypatch.setattr(pc, name, lambda *a: pytest.fail("probe must not mutate toolchains"))
    monkeypatch.setattr(sandboxes_panel, "probe_broker_health", lambda: {"ok": True})
    monkeypatch.setattr(pc, "_runtime_version", lambda *a, **k: {"available": True, "version": "99.0.100"})
    monkeypatch.setattr(pc, "_probe_worker_toolchains", lambda: {"ok": True, **inventory()})
    report = pc.probe_executor_capabilities(ctx)
    assert report["capabilities"]["dotnet_sdks"] == ["11.0.101"]
    assert report["capabilities"]["mise_toolchains"]["installable"] is False
    assert pc.evaluate_card_readiness(["toolchain:dotnet@11"], report)["ready"]
    assert not pc.evaluate_card_readiness(["toolchain:dotnet@99"], report)["ready"]
    assert not pc.evaluate_card_readiness(["toolchain:node@22"], report)["ready"]

    monkeypatch.setattr(pc, "_probe_worker_toolchains", lambda: {"ok": False, "detail": "capacity exhausted"})
    failed = pc.probe_executor_capabilities(ctx)
    assert not failed["all_ready"]
    assert failed["capabilities"]["dotnet_sdks"] == []
    assert not pc.evaluate_card_readiness(["toolchain:dotnet@11"], failed)["ready"]


def test_dotnet_requirement_needs_installed_sdk_and_writable_nuget_cache():
    for sdks, writable, expected in ((["10.0.405"], True, False), (["11.0.101"], True, True), (["11.0.101"], False, False)):
        worker = {"ok": True, **inventory(sdks, nuget_ok=writable)}
        caps = {**worker, "worker_toolchains": worker}
        result = pc.evaluate_card_readiness(["toolchain:dotnet@11"], {"capabilities": caps})
        assert result["ready"] is expected
        if not writable:
            assert "NuGet cache" in result["missing"][0]["reason"]


def test_worker_inventory_executes_sdk_list_without_installing(tmp_path, monkeypatch):
    commands = []

    def run(cmd, **kwargs):
        commands.append(cmd)
        assert pc.os.environ["MISE_AUTO_INSTALL"] == "false"
        output = "10.0.405 [/toolchains/installs/dotnet/10/sdk]\n11.0.101 [/toolchains/installs/dotnet/11/sdk]\n" if cmd[-1] == "--list-sdks" else "10.0.405\n"
        return subprocess.CompletedProcess(cmd, 0, output, "")

    monkeypatch.setattr(subprocess, "run", run)
    monkeypatch.setattr(pc.shutil, "which", lambda name: "/usr/bin/" + name)
    monkeypatch.setenv("NUGET_PACKAGES", str(tmp_path / "nuget"))
    monkeypatch.setenv("MISE_CACHE_DIR", str(tmp_path / "mise"))
    # Restore the environment altered by the in-worker program after this in-process test.
    for key in ("MISE_AUTO_INSTALL", "DOTNET_SKIP_FIRST_TIME_EXPERIENCE", "DOTNET_CLI_HOME", "XDG_CACHE_HOME"):
        monkeypatch.setenv(key, pc.os.environ.get(key, ""))
    monkeypatch.chdir(tmp_path)
    stdout = io.StringIO()
    with contextlib.redirect_stdout(stdout):
        exec(pc._WORKER_TOOLCHAIN_PROBE, {})
    result = json.loads(stdout.getvalue())
    assert result["dotnet_sdks"] == ["10.0.405", "11.0.101"]
    assert result["mise_toolchains"]["installable"] is False
    assert result["build_caches"]["NUGET_PACKAGES"]["ok"]
    assert "network not tested" in result["build_caches"]["NUGET_PACKAGES"]["detail"]
    assert all("install" not in cmd and "restore" not in cmd for cmd in commands)


def test_cached_worker_inventory_does_not_hide_new_publication_journal(tmp_path, monkeypatch):
    from test_card_readiness import _make_ctx
    from plugin import boards
    ctx = _make_ctx(tmp_path)
    report = {
        "all_ready": True,
        "verified_at": pc.dt.datetime.now(pc.dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "valid_until": (pc.dt.datetime.now(pc.dt.timezone.utc) + pc.dt.timedelta(hours=1)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "capabilities": {"worker_toolchains": {"ok": True, **inventory()}, "hermes_pm_publication_clean": {"ok": True}},
    }
    assert pc.save_capability_cache(ctx.hermes_root, report)
    monkeypatch.setattr(pc, "probe_executor_capabilities", lambda *_: pytest.fail("fresh inventory should be cached"))
    assert boards.get_executor_capabilities(ctx)["all_ready"]
    journal = ctx.hermes_root / "installs" / "pending" / "publication.json"
    journal.parent.mkdir(parents=True)
    journal.write_text("{}")
    checked = boards.get_executor_capabilities(ctx)
    assert not checked["all_ready"]
    assert checked["capabilities"]["hermes_pm_publication_clean"]["pending_journals"] == [str(journal)]
    assert journal.read_text() == "{}"
    journal.unlink()
    assert boards.get_executor_capabilities(ctx)["all_ready"]
