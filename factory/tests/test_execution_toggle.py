"""Contracts for Hub Docker+gVisor container execution policy and parallel worker settings."""
from __future__ import annotations

from pathlib import Path

import yaml

REPO = Path(__file__).resolve().parent.parent


def test_execution_yaml_enforces_docker_gvisor_without_k8s_or_risk_routing():
    ex = yaml.safe_load((REPO / "config/execution.yaml").read_text(encoding="utf-8"))
    assert ex["sandbox_mode"] == "docker-gvisor"
    assert "k8s" not in ex
    assert "risk_routing" not in ex
    assert "fallback_sandbox_mode" not in ex
    dg = ex["docker_gvisor"]
    assert dg["broker_socket"] == "/run/sandbox-broker/broker.sock"
    assert dg["image"]
    assert int(dg["memory_mb"]) > 0
    assert float(dg["cpus"]) > 0
    assert int(dg["ttl_seconds"]) > 0


def test_home_policy_configures_parallel_engineer_and_reviewer_dispatch():
    k = yaml.safe_load((REPO / "config/home.yaml").read_text(encoding="utf-8"))["kanban"]
    assert k["dispatch_profiles"] == ["engineer", "reviewer"]
    assert k["dispatch_in_gateway"] is True
    assert k["max_spawn"] == 3
    assert k["max_in_progress"] == 3
    assert k["max_in_progress_per_profile"] == 2
    assert k["auto_decompose"] is False
    assert k["review_dispatch"] is True
    assert not k.get("default_assignee")
    assert k["orchestrator_profile"] == "architect-lead"
    assert k["failure_limit"] == 2


def test_workers_use_fail_closed_container_sandbox_settings():
    for name in ("engineer", "reviewer"):
        cfg = yaml.safe_load((REPO / f"profiles/{name}/config.yaml").read_text(encoding="utf-8"))
        assert cfg["terminal"]["backend"] == "aitown-sandbox"
        assert cfg["terminal"]["degraded_mode"] == "fail"
        assert cfg["terminal"]["cwd"] == "/workspaces"
        assert cfg["security"]["protected_instruction_files"] is (name == "reviewer")
        assert "bubblewrap" not in (cfg.get("plugins", {}).get("enabled") or [])
        assert "aitown-k8s-sandbox" not in (cfg.get("plugins", {}).get("enabled") or [])
        assert "aitown-governance" in (cfg.get("plugins", {}).get("enabled") or [])
        assert "aitown-sandbox" in (cfg.get("plugins", {}).get("enabled") or [])
