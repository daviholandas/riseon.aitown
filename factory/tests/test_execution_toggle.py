"""Contracts for parallel execution policy and the docker-gvisor <-> k8s toggle."""
from __future__ import annotations

from pathlib import Path
import re

import yaml

REPO = Path(__file__).resolve().parent.parent


def test_execution_yaml_defaults_to_docker_gvisor_with_valid_k8s_fallback():
    ex = yaml.safe_load((REPO / "config/execution.yaml").read_text(encoding="utf-8"))
    assert ex["sandbox_mode"] == "risk"
    assert ex["fallback_sandbox_mode"] == "docker-gvisor"
    assert ex["risk_routing"] == {
        "routine": "docker-gvisor",
        "feature": "docker-gvisor",
        "sensitive": "k8s",
        "infra": "k8s",
        "default": "docker-gvisor",
    }
    dg = ex["docker_gvisor"]
    assert dg["broker_socket"] == "/run/sandbox-broker/broker.sock"
    assert dg["image"]
    assert int(dg["memory_mb"]) > 0
    k8s = ex["k8s"]
    assert k8s["namespace"] == "sandbox"
    assert re.fullmatch(r".+@sha256:[0-9a-f]{64}", k8s["image"])
    assert k8s["toolchains_pvc"] == "sandbox-toolchains-cache"
    assert "toolchains_hostpath" not in k8s
    assert k8s["cpu_limit"]
    assert k8s["memory_limit"]
    assert int(k8s["active_deadline_seconds"]) > 0


def test_home_policy_configures_parallel_engineer_and_reviewer_dispatch():
    k = yaml.safe_load((REPO / "config/home.yaml").read_text(encoding="utf-8"))["kanban"]
    assert k["dispatch_profiles"] == ["engineer", "reviewer"]
    assert k["dispatch_in_gateway"] is True
    assert k["max_spawn"] >= 2
    assert k["max_in_progress"] >= 2
    assert k["max_in_progress_per_profile"] >= 2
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
        assert cfg["security"]["protected_instruction_files"] is False
        assert "bubblewrap" not in (cfg.get("plugins", {}).get("enabled") or [])
        assert "aitown-governance" in (cfg.get("plugins", {}).get("enabled") or [])
        if name == "engineer":
            assert "aitown-sandbox" in (cfg.get("plugins", {}).get("enabled") or [])
