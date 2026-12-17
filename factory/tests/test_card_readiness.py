"""Card requirements parsing, executor readiness, card lint and their guard / control-panel wiring."""
from __future__ import annotations

import datetime as dt
import subprocess
import sys
from pathlib import Path

import pytest
import yaml

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

from plugin import control_panel as cp  # noqa: E402
from plugin import guards  # noqa: E402
from plugin import project_contract as pc  # noqa: E402
from plugin.policy import engine as policy_engine  # noqa: E402

REPO_SLUG = "example-org/demo-app"
POLICY = policy_engine.Policy.load(REPO / "plugin" / "policy")
PROTECTED = {"security": {"protected_instruction_files": True}}
UNPROTECTED = {"security": {"protected_instruction_files": False}}


def _utc(delta_seconds: int = 0) -> str:
    return (dt.datetime.now(dt.timezone.utc) + dt.timedelta(seconds=delta_seconds)).strftime("%Y-%m-%dT%H:%M:%SZ")


def _report(
    *,
    sdks: tuple[str, ...] = (),
    node: str | None = None,
    workspace_ok: bool = True,
    auth: str = "fine_grained_pat",
    gh: bool = True,
    valid_for: int = 3600,
) -> dict:
    runtimes = {"gh": {"available": gh, "version": "gh version 2.60.0"}}
    if node:
        runtimes["node"] = {"available": True, "version": node}
    return {
        "verified_at": _utc(-10),
        "valid_until": _utc(valid_for),
        "all_ready": True,
        "github_auth_mode": auth,
        "capabilities": {
            "workspaces_writable": {"ok": workspace_ok, "path": "/var/lib/aitown-agent/workspaces", "detail": "writable" if workspace_ok else "Read-only file system"},
            "dotnet_sdks": list(sdks),
            "runtimes": runtimes,
        },
    }


def _card_body(*lines: str, repo: str | None = REPO_SLUG) -> str:
    head = [f"Repo: {repo}", ""] if repo else []
    return "\n".join([*head, *lines])


class FakeKb:
    def __init__(self) -> None:
        self.cards: list[dict] = []
        self.dispatch_calls: list[dict] = []

    def create_card(self, *, title, body=None, assignee=None, priority=1, parents=(), triage=False, blocked=False, board=None):
        card = {"id": str(len(self.cards) + 1), "title": title, "body": body, "assignee": assignee, "parents": list(parents),
                "status": "blocked" if blocked else ("triage" if triage else "ready"), "board": board or "default"}
        self.cards.append(card)
        return card

    def dispatch_once(self, *, dry_run=False, board=None, kanban_cfg=None):
        self.dispatch_calls.append({"dry_run": dry_run})
        return {"spawned": 0}


def _write_profile(home: Path, name: str, security: dict | None) -> None:
    pdir = home / "profiles" / name
    pdir.mkdir(parents=True, exist_ok=True)
    cfg: dict = {"terminal": {"backend": "aitown-sandbox"}}
    if security is not None:
        cfg["security"] = security
    (pdir / "config.yaml").write_text(yaml.safe_dump(cfg), encoding="utf-8")


def _make_ctx(tmp_path: Path, kb: FakeKb | None = None, *, protected: bool = False) -> cp.FactoryContext:
    home = tmp_path / "hermes-home"
    home.mkdir()
    (home / "config.yaml").write_text(yaml.safe_dump({"kanban": {"dispatch_in_gateway": False}}), encoding="utf-8")
    for name in ("architect-lead", "engineer", "reviewer"):
        _write_profile(home, name, {"protected_instruction_files": protected} if name != "architect-lead" else None)
    ws = tmp_path / "workspaces"
    ws.mkdir()
    tc = tmp_path / "toolchains"
    tc.mkdir()
    return cp.FactoryContext(
        hermes_root=home,
        governance_repo_dir=REPO,
        policy_dir=REPO / "plugin" / "policy",
        workspaces_dir=ws,
        toolchains_dir=tc,
        kube_dir=tmp_path / "kube",
        kanban_backend=kb or FakeKb(),
        runner=lambda *a, **kw: subprocess.CompletedProcess(a[0], 0, "ok 1.0\n", ""),
    )


# ------------------------------------------------------------------ parsing

def test_parse_requirements_section_vocabulary_and_docker_normalization():
    body = _card_body(
        "Objetivo: expor /metrics",
        "",
        "Requisitos de execução:",
        "- github_write",
        "- `toolchain:dotnet@11`",
        "- docker",
        "- Testcontainers (integração)",
        "- github_write",
        "- gpu_cluster",
        "",
        "Critérios de aceite: testes verdes",
    )
    parsed = pc.parse_card_requirements(body)
    assert parsed["requires"] == ["github_write", "toolchain:dotnet@11", "ci_integration"]
    assert parsed["invalid"] == ["gpu_cluster"]
    assert parsed["notes"] == ["testes de integração com Docker são evidenciados pelo GitHub Actions no PR"]
    assert "docker" not in parsed["requires"]


def test_parse_requirements_inline_header_and_project_contract_requires():
    parsed = pc.parse_card_requirements(
        "Requisitos de execução: github_checks_read, network_github\n\nTexto livre",
        {"requires": ["writable_workspace", "toolchain:node@22", "docker"]},
    )
    assert parsed["requires"] == [
        "github_checks_read", "network_github", "writable_workspace", "toolchain:node@22", "ci_integration",
    ]
    assert parsed["invalid"] == []


def test_parse_requirements_absent_section_is_optional():
    assert pc.parse_card_requirements(_card_body("Só um objetivo.")) == {"requires": [], "invalid": [], "notes": []}
    assert pc.parse_card_requirements(None) == {"requires": [], "invalid": [], "notes": []}


# ------------------------------------------------------------------ readiness

def test_readiness_toolchain_version_missing_vs_present():
    missing = pc.evaluate_card_readiness(["toolchain:dotnet@11"], _report(sdks=("10.0.100",)))
    assert missing["ready"] is False
    assert missing["missing"][0]["requirement"] == "toolchain:dotnet@11"
    assert "10.0.100" in missing["missing"][0]["reason"]

    present = pc.evaluate_card_readiness(["toolchain:dotnet@11"], _report(sdks=("10.0.100", "11.0.100")))
    assert present["ready"] is True and present["missing"] == []

    node = pc.evaluate_card_readiness(["toolchain:node@22", "toolchain:node@20"], _report(node="v22.14.0"))
    assert [m["requirement"] for m in node["missing"]] == ["toolchain:node@20"]
    assert "22.14.0" in node["missing"][0]["reason"]


PAT = "github_pat_UNITTESTSECRET0123456789"
SHA = "a" * 40


class FakeGitHub:
    """Fake for `project_contract._github_get`: exact path -> (status, body); records (path, token) calls."""

    def __init__(self, routes: dict | None = None, *, push: bool = True, branch: str = "main") -> None:
        self.calls: list[tuple[str, str]] = []
        self.routes = {
            f"/repos/{REPO_SLUG}": (200, {"default_branch": branch, "permissions": {"push": push, "pull": True}}),
            f"/repos/{REPO_SLUG}/actions/runs?per_page=1": (200, {"workflow_runs": []}),
            f"/repos/{REPO_SLUG}/commits/{branch}/status": (200, {"sha": SHA, "state": "success", "statuses": []}),
            f"/repos/{REPO_SLUG}/commits/{SHA}/check-runs?per_page=1": (200, {"check_runs": []}),
        }
        self.routes.update(routes or {})

    def __call__(self, path, token, **_kw):
        self.calls.append((path, token))
        return self.routes.get(path, (404, {"message": "Not Found"}))


def _write_env(home: Path, profile: str, text: str) -> None:
    pdir = home / "profiles" / profile
    pdir.mkdir(parents=True, exist_ok=True)
    (pdir / ".env").write_text(text, encoding="utf-8")


def _repo_probe(*, write=True, checks=True, network=True) -> dict:
    def item(ok: bool, name: str) -> dict:
        return {"ok": ok, "detail": f"{name} ok" if ok else f"{name} falhou (HTTP 403)"}

    return {
        "repo": REPO_SLUG, "profile": "engineer", "verified_at": _utc(-5), "valid_until": _utc(3600),
        "checks_probe_version": 2,
        "network_github": item(network, "network"), "github_write": item(write, "write"),
        "github_checks_read": item(checks, "checks"),
    }


def test_readiness_unverifiable_requirements_are_missing_never_assumed():
    res = pc.evaluate_card_readiness(["toolchain:rust@1.80", "github_checks_read"], _report())
    reasons = {m["requirement"]: m["reason"] for m in res["missing"]}
    assert "não verificável" in reasons["toolchain:rust@1.80"]
    assert "não verificável" in reasons["github_checks_read"]  # sem probe do repo, credencial não prova nada
    assert res["ready"] is False

    no_report = pc.evaluate_card_readiness(["writable_workspace", "github_write", "network_github"], None)
    assert [m["requirement"] for m in no_report["missing"]] == ["writable_workspace", "github_write", "network_github"]
    assert all("não verificável" in m["reason"] for m in no_report["missing"])


def test_readiness_workspace_and_repo_scoped_github_requirements():
    bad = pc.evaluate_card_readiness(["writable_workspace"], _report(workspace_ok=False))
    assert bad["missing"][0]["reason"].startswith("workspace não gravável")

    reqs = ["github_write", "network_github", "github_checks_read", "writable_workspace"]
    ok = pc.evaluate_card_readiness(reqs, _report(), repo_probe=_repo_probe())
    assert ok["ready"] is True and ok["checked_at"] and ok["repo_probe_verified_at"]

    partial = pc.evaluate_card_readiness(reqs, _report(), repo_probe=_repo_probe(write=False, checks=False))
    reasons = {m["requirement"]: m["reason"] for m in partial["missing"]}
    assert set(reasons) == {"github_write", "github_checks_read"}
    assert "HTTP 403" in reasons["github_checks_read"]


# ------------------------------------------------------------------ repo-scoped GitHub probe (HTTP faked)

def test_probe_repo_github_ready_with_push_and_200s_and_token_never_leaks(tmp_path):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", f"# comment\nFIRECRAWL_API_KEY=other\nGITHUB_TOKEN={PAT}\n")
    gh = FakeGitHub()
    result = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=gh)
    assert [p for p, _t in gh.calls] == [
        f"/repos/{REPO_SLUG}", f"/repos/{REPO_SLUG}/actions/runs?per_page=1", f"/repos/{REPO_SLUG}/commits/main/status",
        f"/repos/{REPO_SLUG}/commits/{SHA}/check-runs?per_page=1",
    ]
    assert {t for _p, t in gh.calls} == {PAT}
    for key in ("network_github", "github_write", "github_checks_read"):
        assert result[key]["ok"] is True, key
    assert PAT not in repr(result)

    ready = pc.evaluate_card_readiness(
        ["network_github", "github_write", "github_checks_read"], None, repo_probe=result,
    )
    assert ready["ready"] is True


def test_probe_repo_github_403_on_actions_runs_is_missing_checks_read_with_reason(tmp_path):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", f"GITHUB_TOKEN={PAT}\n")
    gh = FakeGitHub({f"/repos/{REPO_SLUG}/actions/runs?per_page=1": (403, {"message": "Resource not accessible by personal access token"})})
    result = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=gh)
    assert result["network_github"]["ok"] is True and result["github_write"]["ok"] is True
    checks = result["github_checks_read"]
    assert checks["ok"] is False
    assert "HTTP 403" in checks["detail"] and "actions/runs" in checks["detail"]
    assert PAT not in repr(result)

    res = pc.evaluate_card_readiness(["github_checks_read", "github_write"], None, repo_probe=result)
    assert [m["requirement"] for m in res["missing"]] == ["github_checks_read"]
    assert "HTTP 403" in res["missing"][0]["reason"]


def test_probe_private_repo_uses_its_default_branch_commit(tmp_path):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "reviewer", "RISEON_GITHUB_READ_TOKEN=reviewer-token\n")
    gh = FakeGitHub({
        f"/repos/{REPO_SLUG}": (200, {
            "private": True, "default_branch": "release", "permissions": {"pull": True, "push": False},
        }),
    }, branch="release")
    result = pc.probe_repo_github(REPO_SLUG, "reviewer", home, http_get=gh)
    assert result["github_checks_read"]["ok"]
    assert not result["github_write"]["ok"]
    assert f"/repos/{REPO_SLUG}/commits/release/status" in [path for path, _ in gh.calls]
    assert {token for _, token in gh.calls} == {"reviewer-token"}


def test_probe_repo_checks_api_denied_despite_actions_and_status_access(tmp_path):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", f"GITHUB_TOKEN={PAT}\n")
    path = f"/repos/{REPO_SLUG}/commits/{SHA}/check-runs?per_page=1"
    gh = FakeGitHub({path: (403, {"message": f"Resource not accessible by personal access token {PAT}"})})
    result = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=gh)
    assert result["network_github"]["ok"] and result["github_write"]["ok"]
    assert not result["github_checks_read"]["ok"]
    assert "check-runs" in result["github_checks_read"]["detail"]
    assert "HTTP 403" in result["github_checks_read"]["detail"]
    assert PAT not in repr(result)
    assert pc.evaluate_card_readiness(["github_checks_read"], None, repo_probe=result)["ready"] is False
    remaining = (pc._parse_utc(result["valid_until"]) - dt.datetime.now(dt.timezone.utc)).total_seconds()
    assert 0 < remaining <= pc.REPO_PROBE_NEGATIVE_TTL_SECONDS


@pytest.mark.parametrize("body", [{}, {"sha": ""}, {"sha": "not-a-sha"}, None])
def test_probe_repo_missing_commit_sha_fails_closed(tmp_path, body):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", f"GITHUB_TOKEN={PAT}\n")
    gh = FakeGitHub({f"/repos/{REPO_SLUG}/commits/main/status": (200, body)})
    result = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=gh)
    assert not result["github_checks_read"]["ok"]
    assert "SHA" in result["github_checks_read"]["detail"]
    assert not any("check-runs" in path for path, _ in gh.calls)


@pytest.mark.parametrize("status", [0, 404, 500])
def test_probe_repo_checks_api_errors_fail_closed(tmp_path, status):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", f"GITHUB_TOKEN={PAT}\n")
    path = f"/repos/{REPO_SLUG}/commits/{SHA}/check-runs?per_page=1"
    result = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=FakeGitHub({path: (status, {"message": "falhou"})}))
    assert not result["github_checks_read"]["ok"]
    assert "check-runs" in result["github_checks_read"]["detail"]
    assert ("HTTP " + str(status) if status else "falhou") in result["github_checks_read"]["detail"]


def test_probe_network_exception_does_not_expose_token(tmp_path, monkeypatch):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", f"GITHUB_TOKEN={PAT}\n")

    def fail(*args, **kwargs):
        raise RuntimeError(f"failed with {PAT}")

    monkeypatch.setattr(pc.fp, "_http_json", fail)
    result = pc.probe_repo_github(REPO_SLUG, "engineer", home)
    assert not result["network_github"]["ok"]
    assert "inalcançável" in result["network_github"]["detail"]
    assert PAT not in repr(result)


def test_probe_repo_github_failures_carry_concrete_reasons(tmp_path):
    home = tmp_path / "home"
    home.mkdir()
    # sem credencial no perfil
    none = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=FakeGitHub())
    assert all(not none[k]["ok"] and "credencial GitHub ausente" in none[k]["detail"] for k in ("github_write", "network_github", "github_checks_read"))

    _write_env(home, "engineer", f"RISEON_GITHUB_TOKEN={PAT}\n")
    no_push = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=FakeGitHub(push=False))
    assert no_push["network_github"]["ok"] is True
    assert no_push["github_write"]["ok"] is False and "push" in no_push["github_write"]["detail"]

    status_down = pc.probe_repo_github(
        REPO_SLUG, "engineer", home,
        http_get=FakeGitHub({f"/repos/{REPO_SLUG}/commits/main/status": (500, {"message": "boom"})}),
    )
    assert status_down["github_checks_read"]["ok"] is False and "HTTP 500" in status_down["github_checks_read"]["detail"]

    not_found = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=lambda *_a, **_k: (404, {"message": "Not Found"}))
    assert all("HTTP 404" in not_found[k]["detail"] for k in ("network_github", "github_write", "github_checks_read"))

    unreachable = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=lambda *_a, **_k: (0, {"message": "inalcançável: timed out"}))
    assert "inalcançável" in unreachable["network_github"]["detail"]


def test_probe_repo_github_reviewer_uses_reviewer_token(tmp_path):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", "GITHUB_TOKEN=engineer-token\n")
    _write_env(home, "reviewer", "RISEON_GITHUB_READ_TOKEN=reviewer-token\n")
    gh = FakeGitHub()
    pc.probe_repo_github(REPO_SLUG, "reviewer", home, http_get=gh)
    assert {t for _p, t in gh.calls} == {"reviewer-token"}


def test_repo_probe_cache_ttl_and_ensure_does_not_repeat_http(tmp_path):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", f"GITHUB_TOKEN={PAT}\n")
    assert pc.load_cached_repo_probe(home, REPO_SLUG, "engineer") is None
    gh = FakeGitHub()
    first = pc.ensure_repo_probe(home, REPO_SLUG, "engineer", http_get=gh)
    calls = len(gh.calls)
    assert calls == 4
    second = pc.ensure_repo_probe(home, REPO_SLUG, "engineer", http_get=gh)
    assert second["verified_at"] == first["verified_at"] and len(gh.calls) == calls
    assert pc.load_cached_repo_probe(home, REPO_SLUG.upper(), "engineer") is not None  # chave case-insensitive
    assert pc.load_cached_repo_probe(home, REPO_SLUG, "reviewer") is None  # por perfil
    later = dt.datetime.now(dt.timezone.utc) + dt.timedelta(hours=2)
    assert pc.load_cached_repo_probe(home, REPO_SLUG, "engineer", now=later) is None
    assert PAT not in (home / pc.REPO_PROBE_CACHE_REL).read_text(encoding="utf-8")


def test_legacy_cached_checks_proof_is_not_reused(tmp_path):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", f"GITHUB_TOKEN={PAT}\n")
    legacy = _repo_probe()
    del legacy["checks_probe_version"]
    assert pc.save_repo_probe(home, legacy)
    cached = pc.load_cached_repo_probe(home, REPO_SLUG, "engineer")
    assert cached["github_write"]["ok"] and cached["network_github"]["ok"]
    assert not cached["github_checks_read"]["ok"]
    assert not pc.evaluate_card_readiness(["github_checks_read"], None, repo_probe=cached)["ready"]
    path = f"/repos/{REPO_SLUG}/commits/{SHA}/check-runs?per_page=1"
    gh = FakeGitHub({path: (403, {"message": "Resource not accessible"})})
    refreshed = pc.ensure_repo_probe(home, REPO_SLUG, "engineer", http_get=gh, needed=["github_checks_read"])
    assert not refreshed["github_checks_read"]["ok"]
    assert "HTTP 403" in refreshed["github_checks_read"]["detail"]


def test_ci_integration_is_always_ci_evidence_never_a_local_capability():
    for caps in (None, {}, _report()):
        res = pc.evaluate_card_readiness(["ci_integration"], caps)
        assert res["ready"] is True and res["missing"] == []
        assert res["ci_evidence"][0]["requirement"] == "ci_integration"
        assert "GitHub Actions" in res["ci_evidence"][0]["evidence"]


def test_project_contract_reads_mise_makefile_agents_without_stack_guesswork(tmp_path):
    ws = tmp_path / "app"
    ws.mkdir()
    (ws / "App.sln").write_text("", encoding="utf-8")
    (ws / "Tests.csproj").write_text('<PackageReference Include="Testcontainers.PostgreSql" />', encoding="utf-8")
    stack = pc.detect_project_stack(ws)
    # sem mise.toml/Makefile não há palpite por stack (.sln/.csproj não são lidos)
    assert stack["stacks"] == [] and stack["commands"] == {}
    assert "uses_testcontainers" not in stack and "container_services" not in stack
    assert stack["integration_evidence"] == "github_actions"
    assert stack["validation"]["ci"] == ["github-actions-required-checks"]

    (ws / "mise.toml").write_text('[tools]\ndotnet = "10.0.100"\nnode = "22"\n', encoding="utf-8")
    (ws / "Makefile").write_text("test:\n\tdotnet test\nlint:\n\tdotnet format --verify-no-changes\n", encoding="utf-8")
    (ws / "AGENTS.md").write_text("# Regras\n", encoding="utf-8")
    stack = pc.detect_project_stack(ws)
    assert stack["versions"] == {"dotnet": "10.0.100", "node": "22"}
    assert stack["commands"] == {"test": "make test", "lint": "make lint"}
    assert stack["validation"]["local"] == ["make lint", "make test"]
    assert stack["instructions"] == "AGENTS.md"
    assert {"mise.toml", "Makefile", "AGENTS.md"} <= set(stack["detected_files"])


# ------------------------------------------------------------------ capability cache

def test_capability_cache_roundtrip_expiry_and_probe_refresh(tmp_path):
    root = tmp_path / "home"
    root.mkdir()
    assert pc.load_cached_capabilities(root) is None
    report = _report()
    assert pc.save_capability_cache(root, report) is True
    assert pc.load_cached_capabilities(root)["github_auth_mode"] == "fine_grained_pat"
    assert pc.load_cached_capabilities(root, max_age_seconds=1) is None  # verified 10s ago
    assert pc.load_cached_capabilities(root, now=dt.datetime.now(dt.timezone.utc) + dt.timedelta(hours=2)) is None

    pc.save_capability_cache(root, _report(valid_for=-5))
    assert pc.load_cached_capabilities(root) is None
    assert pc.save_capability_cache(tmp_path / "missing", report) is False

    ctx = _make_ctx(tmp_path)
    probed = pc.probe_executor_capabilities(ctx)
    cached = pc.load_cached_capabilities(ctx.hermes_root)
    assert cached is not None and cached["verified_at"] == probed["verified_at"]


def test_ensure_capabilities_uses_fresh_cache_and_probes_when_stale(tmp_path, monkeypatch):
    ctx = _make_ctx(tmp_path)
    calls: list[int] = []

    def fake_probe(_ctx):
        calls.append(1)
        return _report(sdks=("11.0.100",))

    monkeypatch.setattr(pc, "probe_executor_capabilities", fake_probe)
    assert pc.ensure_capabilities(ctx)["capabilities"]["dotnet_sdks"] == ["11.0.100"]
    assert calls == [1]
    pc.save_capability_cache(ctx.hermes_root, _report(sdks=("10.0.100",)))
    assert pc.ensure_capabilities(ctx)["capabilities"]["dotnet_sdks"] == ["10.0.100"]
    assert calls == [1]


# ------------------------------------------------------------------ lint

def test_lint_requires_repo_and_valid_requirement_tokens():
    res = pc.lint_card("Implementar X", "Sem repositório", "engineer")
    assert any("repositório ausente" in e for e in res["errors"])
    assert pc.lint_card("Implementar X", "Sem repositório", "engineer", repo=REPO_SLUG)["errors"] == []

    res = pc.lint_card("X", _card_body("Requisitos de execução:", "- gpu_cluster"), "reviewer")
    assert any("gpu_cluster" in e for e in res["errors"])

    # só cartões de engineer/reviewer são validados
    assert pc.lint_card("G01 — decidir", "sem repo", "architect-lead") == {"errors": [], "warnings": []}


def test_lint_is_structural_only_and_ignores_prose_vocabulary():
    # menções em prosa (arquivos de instrução, Docker local, caminhos) não são mais lintadas no cartão:
    # o contrato do repositório e a política no diff do PR são as autoridades.
    for line in (
        "Atualizar AGENTS.md com as novas regras de build.",
        "Subir o Postgres via docker compose up antes dos testes",
        "Gravar o token em deploy/.env.production e src/app.py",
        "Ajustar .github/workflows/ci.yml e atualizar go.mod",
    ):
        res = pc.lint_card("T", _card_body(line), "engineer", profile_config=PROTECTED, policy=POLICY)
        assert res == {"errors": [], "warnings": []}, line

    declared = pc.lint_card("Integração", _card_body("Requisitos de execução:", "- docker"), "engineer")
    assert declared["errors"] == []
    assert any("GitHub Actions" in w for w in declared["warnings"])


def test_lint_validates_track_and_risk_when_given():
    body = _card_body("Implementar /healthz")
    assert pc.lint_card("T", body, "engineer", track="feature-slice", risk="feature")["errors"] == []
    res = pc.lint_card("T", body, "engineer", track="waterfall-gate", risk="critical")
    assert any("trilha DevSecOps desconhecida" in e for e in res["errors"])
    assert any("classe de risco desconhecida" in e for e in res["errors"])


# ------------------------------------------------------------------ guard

@pytest.fixture
def guard_home(tmp_path, monkeypatch):
    home = tmp_path / "guard-home"
    home.mkdir()
    _write_profile(home, "engineer", {"protected_instruction_files": True})
    _write_profile(home, "reviewer", {"protected_instruction_files": False})
    monkeypatch.setenv("RISEON_HERMES_ROOT", str(home))
    monkeypatch.delenv("HERMES_HOME", raising=False)
    monkeypatch.delenv("HERMES_PROFILE", raising=False)
    return home


def test_guard_blocks_kanban_create_on_structural_errors_and_guides(guard_home):
    no_repo = guards.check_tool_call("kanban_create", {"title": "X", "assignee": "reviewer", "body": "sem repo"})
    assert no_repo["action"] == "block" and "repositório ausente" in no_repo["message"]
    msg = no_repo["message"]
    assert "corrija o cartão" in msg and "defeito" in msg and "`factory`" in msg

    bad_track = guards.check_tool_call(
        "kanban_create",
        {"title": "X", "assignee": "engineer", "body": _card_body("Implementar"), "workflow_template_id": "gate-g01"},
    )
    assert bad_track["action"] == "block" and "trilha DevSecOps desconhecida" in bad_track["message"]

    # prosa sobre AGENTS.md / Docker local não bloqueia mais
    for line in ("Atualizar AGENTS.md com regras novas", "Rodar Docker local para os testes"):
        assert guards.check_tool_call("kanban_create", {"title": "Docs", "assignee": "engineer", "body": _card_body(line)}) is None


def test_guard_allows_valid_cards_and_unrelated_assignees(guard_home):
    valid = {"title": "Feature", "assignee": "engineer", "body": _card_body("Implementar src/api/health.py")}
    assert guards.check_tool_call("kanban_create", valid) is None
    assert guards.check_tool_call("kanban_create", {**valid, "assignee": "architect-lead", "body": "sem repo"}) is None
    assert guards.check_tool_call("kanban_create", {"title": "Rascunho", "assignee": "engineer", "body": "sem repo", "triage": True}) is None
    # repo declarado fora do corpo satisfaz o lint
    assert guards.check_tool_call("kanban_create", {"title": "F", "assignee": "engineer", "body": "Implementar", "repo": REPO_SLUG}) is None
    assert guards.check_tool_call("kanban_comment", {"body": "sem repo"}) is None


def test_guard_without_cached_capability_report_only_blocks_on_lint(guard_home, monkeypatch):
    spawned: list = []
    monkeypatch.setattr(pc, "probe_executor_capabilities", lambda *_a, **_k: spawned.append(1))
    monkeypatch.setattr(subprocess, "run", lambda *a, **k: spawned.append(1))
    card = {
        "title": "Build .NET 11",
        "assignee": "engineer",
        "body": _card_body("Requisitos de execução:", "- toolchain:dotnet@11", "- github_write"),
    }
    assert pc.load_cached_capabilities(guard_home) is None
    assert guards.check_tool_call("kanban_create", card) is None
    assert spawned == []


def test_guard_uses_cached_report_to_block_unrunnable_card(guard_home):
    card = {
        "title": "Build .NET 11",
        "assignee": "engineer",
        "body": _card_body("Requisitos de execução:", "- toolchain:dotnet@11", "- ci_integration"),
    }
    pc.save_capability_cache(guard_home, _report(sdks=("10.0.100",)))
    blocked = guards.check_tool_call("kanban_create", card)
    assert blocked["action"] == "block"
    assert "toolchain:dotnet@11" in blocked["message"] and "10.0.100" in blocked["message"]

    pc.save_capability_cache(guard_home, _report(sdks=("11.0.100",)))
    assert guards.check_tool_call("kanban_create", card) is None

    # relatório expirado equivale a ausência de relatório: não bloqueia por capacidade
    pc.save_capability_cache(guard_home, _report(sdks=("10.0.100",), valid_for=-5))
    assert guards.check_tool_call("kanban_create", card) is None


# ------------------------------------------------------------------ control panel

def test_create_card_rejects_lint_errors_and_missing_capabilities(tmp_path, monkeypatch):
    kb = FakeKb()
    ctx = _make_ctx(tmp_path, kb, protected=True)
    monkeypatch.setattr(pc, "probe_executor_capabilities", lambda _ctx: _report(sdks=("10.0.100",)))

    with pytest.raises(ValueError, match="repositório ausente"):
        cp.create_card(ctx, title="Implementar", body="sem repo", assignee="engineer")
    # prosa sobre AGENTS.md não é mais lintada no cartão
    assert cp.create_card(ctx, title="Docs", body="Atualizar AGENTS.md", assignee="engineer", repo=REPO_SLUG)["card"]
    kb.cards.clear()
    with pytest.raises(ValueError) as exc:
        cp.create_card(
            ctx, title="Build", assignee="engineer", repo=REPO_SLUG,
            body="Requisitos de execução:\n- toolchain:dotnet@11\n- ci_integration",
        )
    assert "toolchain:dotnet@11" in str(exc.value) and "defeito" in str(exc.value)
    assert kb.cards == []

    ok = cp.create_card(ctx, title="Docs simples", body="Atualizar docs/guia.md", assignee="engineer", repo=REPO_SLUG)
    assert ok["card"]["assignee"] == "engineer" and len(kb.cards) == 1
    assert "warnings" not in ok

    gate = cp.create_card(ctx, title="CI", body="Ajustar .github/workflows/ci.yml", assignee="engineer", repo=REPO_SLUG)
    assert "warnings" not in gate  # classe infra é decidida pela política no diff do PR, não pela prosa do cartão

    # cartões que o dispatcher não executa (blocked/triage) e cartões humanos não passam pelo lint
    assert cp.create_card(ctx, title="Parado", assignee="engineer", blocked=True)["card"]["status"] == "blocked"
    assert cp.create_card(ctx, title="Rascunho", assignee="engineer", triage=True)["card"]["status"] == "triage"
    assert cp.create_card(ctx, title="G01 — Decidir", assignee="architect-lead")["card"]["assignee"] == "architect-lead"


def test_create_card_cached_report_avoids_new_probe_and_ci_only_needs_no_probe(tmp_path, monkeypatch):
    kb = FakeKb()
    ctx = _make_ctx(tmp_path, kb)
    probes: list[int] = []
    monkeypatch.setattr(pc, "probe_executor_capabilities", lambda _ctx: probes.append(1) or _report())

    cp.create_card(
        ctx, title="Integração", assignee="engineer", repo=REPO_SLUG,
        body="Requisitos de execução:\n- docker",
    )
    assert probes == []  # só ci_integration: nenhuma capacidade local a provar

    pc.save_capability_cache(ctx.hermes_root, _report(sdks=("11.0.100",)))
    cp.create_card(
        ctx, title="Build", assignee="engineer", repo=REPO_SLUG,
        body="Requisitos de execução:\n- toolchain:dotnet@11",
    )
    assert probes == []  # relatório em cache ainda válido


def _add_template(ctx: cp.FactoryContext, template: dict) -> None:
    data = yaml.safe_load(ctx.panel_config_path.read_text(encoding="utf-8"))
    data["workflow_templates"].append(template)
    ctx.panel_config_path = ctx.hermes_root / "panel-test.yaml"
    ctx.panel_config_path.write_text(yaml.safe_dump(data), encoding="utf-8")


def _two_step_template(ctx: cp.FactoryContext, reviewer_requirement: str = "- toolchain:dotnet@11") -> None:
    _add_template(ctx, {
        "id": "ready-flow",
        "name": "Ready Flow",
        "description": "Engineer + reviewer",
        "steps": [
            {"id": "s1", "title": "Build: {summary}", "assignee": "engineer", "priority": 2, "depends_on_previous": False,
             "instructions": "Repo: {repo}\n{description}"},
            {"id": "s2", "title": "Review: {summary}", "assignee": "reviewer", "priority": 2, "depends_on_previous": True,
             "instructions": "Repo: {repo}\n\nRequisitos de execução:\n" + reviewer_requirement},
        ],
    })


def test_launch_workflow_is_all_or_nothing_across_engineer_and_reviewer_steps(tmp_path, monkeypatch):
    kb = FakeKb()
    ctx = _make_ctx(tmp_path, kb)
    _two_step_template(ctx)
    monkeypatch.setattr(pc, "probe_executor_capabilities", lambda _ctx: _report(sdks=("10.0.100",)))

    with pytest.raises(ValueError) as exc:
        cp.launch_workflow(ctx, template_id="ready-flow", summary="Health", repo=REPO_SLUG, description="Add /healthz", auto_dispatch=False)
    assert "toolchain:dotnet@11" in str(exc.value) and "Review: Health" in str(exc.value)
    assert kb.cards == [] and kb.dispatch_calls == []

    pc.save_capability_cache(ctx.hermes_root, _report(sdks=("11.0.100",)))
    launched = cp.launch_workflow(ctx, template_id="ready-flow", summary="Health", repo=REPO_SLUG, description="Add /healthz", auto_dispatch=False)
    assert [c["assignee"] for c in launched["cards"]] == ["engineer", "reviewer"]
    assert len(kb.cards) == 2


def test_launch_workflow_lint_failure_in_any_step_creates_no_card(tmp_path):
    kb = FakeKb()
    ctx = _make_ctx(tmp_path, kb)
    template_id = "feature-slice"

    with pytest.raises(ValueError, match="repositório ausente"):
        cp.launch_workflow(ctx, template_id=template_id, summary="Sem repo", auto_dispatch=False)
    assert kb.cards == []

    with pytest.raises(ValueError, match="requisito de execução inválido"):
        cp.launch_workflow(
            ctx, template_id=template_id, summary="Integração", repo=REPO_SLUG,
            description="Rodar testes conforme .spec/pg.md\n\nRequisitos de execução:\n- gpu_cluster", auto_dispatch=False,
        )
    assert kb.cards == []

    ok = cp.launch_workflow(ctx, template_id=template_id, summary="Health", repo=REPO_SLUG, description="Add /healthz conforme .spec/healthz.md", auto_dispatch=False)
    assert len(ok["cards"]) == 1 and len(kb.cards) == 1


GH_BODY = _card_body("Implementar src/api/health.py", "", "Requisitos de execução:", "- github_write", "- github_checks_read", "- network_github")


def test_guard_without_per_repo_cache_does_not_block_on_github_capabilities(guard_home, monkeypatch):
    http: list = []
    monkeypatch.setattr(pc, "_github_get", lambda *a, **k: http.append(a) or (500, {}))
    _write_env(guard_home, "engineer", f"GITHUB_TOKEN={PAT}\n")
    card = {"title": "Health", "assignee": "engineer", "body": GH_BODY}
    assert pc.load_cached_repo_probe(guard_home, REPO_SLUG, "engineer") is None
    assert guards.check_tool_call("kanban_create", card) is None
    assert http == []  # o guard nunca chama o GitHub

    # lint continua valendo sem cache
    assert guards.check_tool_call("kanban_create", {**card, "body": "sem repo"})["action"] == "block"


def test_guard_uses_cached_per_repo_probe(guard_home, monkeypatch):
    monkeypatch.setattr(pc, "_github_get", lambda *a, **k: pytest.fail("guard não pode chamar o GitHub"))
    card = {"title": "Health", "assignee": "engineer", "body": GH_BODY}
    pc.save_repo_probe(guard_home, _repo_probe(checks=False))
    blocked = guards.check_tool_call("kanban_create", card)
    assert blocked["action"] == "block"
    assert "github_checks_read" in blocked["message"] and "HTTP 403" in blocked["message"]
    assert "github_write" not in blocked["message"]

    pc.save_repo_probe(guard_home, _repo_probe())
    assert guards.check_tool_call("kanban_create", card) is None

    legacy = _repo_probe()
    del legacy["checks_probe_version"]
    pc.save_repo_probe(guard_home, legacy)
    assert "github_checks_read" in guards.check_tool_call("kanban_create", card)["message"]

    stale = _repo_probe(checks=False)
    stale["valid_until"] = _utc(-5)
    pc.save_repo_probe(guard_home, stale)
    assert guards.check_tool_call("kanban_create", card) is None


def test_create_card_proves_github_requirements_per_repo_and_caches(tmp_path, monkeypatch):
    kb = FakeKb()
    ctx = _make_ctx(tmp_path, kb)
    _write_env(ctx.hermes_root, "engineer", f"GITHUB_TOKEN={PAT}\n")
    check_path = f"/repos/{REPO_SLUG}/commits/{SHA}/check-runs?per_page=1"
    gh = FakeGitHub({check_path: (403, {"message": "Resource not accessible by personal access token"})})
    monkeypatch.setattr(pc, "_github_get", gh)

    with pytest.raises(ValueError) as exc:
        cp.create_card(ctx, title="Health", body="Implementar src/api/health.py\n\nRequisitos de execução:\n- github_checks_read", assignee="engineer", repo=REPO_SLUG)
    assert "github_checks_read" in str(exc.value) and "HTTP 403" in str(exc.value) and PAT not in str(exc.value)
    assert kb.cards == []

    # negativo expira em minutos (não 1h) e é refeito a cada cartão que precisa dele
    cached = pc.load_cached_repo_probe(ctx.hermes_root, REPO_SLUG, "engineer")
    assert cached["github_checks_read"]["ok"] is False
    remaining = (pc._parse_utc(cached["valid_until"]) - dt.datetime.now(dt.timezone.utc)).total_seconds()
    assert 0 < remaining <= pc.REPO_PROBE_NEGATIVE_TTL_SECONDS

    gh.routes[check_path] = (200, {"check_runs": []})  # defeito da factory corrigido
    ok = cp.create_card(ctx, title="Health", body="Requisitos de execução:\n- github_write\n- github_checks_read\n- network_github", assignee="engineer", repo=REPO_SLUG)
    assert ok["card"]["assignee"] == "engineer" and len(kb.cards) == 1
    assert pc.load_cached_repo_probe(ctx.hermes_root, REPO_SLUG, "engineer")["github_checks_read"]["ok"] is True
    calls_after_probe = len(gh.calls)
    cp.create_card(ctx, title="Outro", body="Requisitos de execução:\n- github_checks_read", assignee="engineer", repo=REPO_SLUG)
    assert len(gh.calls) == calls_after_probe and len(kb.cards) == 2


def test_launch_workflow_rejects_all_cards_when_reviewer_token_cannot_read_checks(tmp_path, monkeypatch):
    kb = FakeKb()
    ctx = _make_ctx(tmp_path, kb)
    _add_template(ctx, {
        "id": "gh-flow", "name": "GH Flow", "description": "Engineer + reviewer",
        "steps": [
            {"id": "s1", "title": "Build: {summary}", "assignee": "engineer", "priority": 2, "depends_on_previous": False,
             "instructions": "Repo: {repo}\n\nRequisitos de execução:\n- github_write"},
            {"id": "s2", "title": "Review: {summary}", "assignee": "reviewer", "priority": 2, "depends_on_previous": True,
             "instructions": "Repo: {repo}\n\nRequisitos de execução:\n- github_checks_read"},
        ],
    })
    _write_env(ctx.hermes_root, "engineer", f"GITHUB_TOKEN={PAT}\n")
    monkeypatch.setattr(pc, "_github_get", FakeGitHub())

    with pytest.raises(ValueError) as exc:
        cp.launch_workflow(ctx, template_id="gh-flow", summary="Health", repo=REPO_SLUG, auto_dispatch=False)
    assert "credencial GitHub ausente no perfil `reviewer`" in str(exc.value)
    assert kb.cards == []

    _write_env(ctx.hermes_root, "reviewer", "RISEON_GITHUB_READ_TOKEN=reviewer-token\n")
    (ctx.hermes_root / pc.REPO_PROBE_CACHE_REL).unlink(missing_ok=True)
    launched = cp.launch_workflow(ctx, template_id="gh-flow", summary="Health", repo=REPO_SLUG, auto_dispatch=False)
    assert len(launched["cards"]) == 2


def test_create_card_infers_board_repo_before_lint(tmp_path):
    class BoardKb(FakeKb):
        def snapshot(self, board=None):
            return {"board": "default", "tasks": [{"id": "0", "completion_contract": REPO_SLUG, "body": ""}]}

    kb = BoardKb()
    ctx = _make_ctx(tmp_path, kb)
    res = cp.create_card(ctx, title="Implementar", body="Atualizar docs/guia.md", assignee="engineer")
    assert f"Repo: {REPO_SLUG}" in res["card"]["body"]
    assert len(kb.cards) == 1

    other = tmp_path / "other"
    other.mkdir()
    plain = FakeKb()
    with pytest.raises(ValueError, match="repositório ausente"):
        cp.create_card(_make_ctx(other, plain), title="Implementar", body="Atualizar docs/guia.md", assignee="engineer")
    assert plain.cards == []


# ------------------------------------------------------------------ review follow-up regressions

@pytest.mark.parametrize("line", [
    "Implementar testes de integração usando Testcontainers",
    "Rodar `docker run postgres` antes dos testes",
    "Instalar Docker no ambiente do worker",
    "Edite o .env.production e grave o novo valor.",
    "Gravar a chave em certs/server.key",
])
def test_lint_never_blocks_on_prose_mentions(line):
    assert pc.lint_card("Integração", _card_body(line), "engineer", policy=POLICY)["errors"] == []


@pytest.mark.parametrize("extra", [
    {"initial_status": "blocked"},
    {"initial_status": "triage"},
    {"triage": True},
    {"triage": "true"},
    {"blocked": 1},
])
def test_guard_skips_lint_for_blocked_or_triage_cards(guard_home, extra):
    card = {"title": "X", "assignee": "engineer", "body": "sem repo", **extra}
    assert guards.check_tool_call("kanban_create", card) is None


@pytest.mark.parametrize("extra", [
    {"triage": "false"},
    {"triage": False},
    {"blocked": "0"},
    {"initial_status": "ready"},
    {},
])
def test_guard_lints_when_flags_are_false(guard_home, extra):
    card = {"title": "X", "assignee": "engineer", "body": "sem repo", **extra}
    blocked = guards.check_tool_call("kanban_create", card)
    assert blocked["action"] == "block" and "repositório ausente" in blocked["message"]


def test_guard_repo_fallback_only_accepts_owner_repo_or_github_url(guard_home):
    base = {"title": "Feature", "assignee": "engineer", "body": "Implementar src/api/health.py"}
    for bad in ("local-only", "https://example.com/a/b", "not a repo", ""):
        res = guards.check_tool_call("kanban_create", {**base, "completion_contract": bad})
        assert res["action"] == "block" and "repositório ausente" in res["message"], bad
    for good in (REPO_SLUG, f"https://github.com/{REPO_SLUG}/pull/12", f"https://github.com/{REPO_SLUG}"):
        assert guards.check_tool_call("kanban_create", {**base, "completion_contract": good}) is None, good
    # `repo` inválido não esconde um completion_contract válido
    assert guards.check_tool_call("kanban_create", {**base, "repo": "local-only", "completion_contract": REPO_SLUG}) is None
    assert pc.normalize_repo_ref(f"https://github.com/{REPO_SLUG}.git") == REPO_SLUG
    assert pc.normalize_repo_ref("local-only") is None


def test_requirements_section_ends_at_label_line_heading_or_blank():
    body = _card_body("Requisitos de execução:", "- github_write", "Objetivo: fazer algo", "- isto não é requisito")
    parsed = pc.parse_card_requirements(body)
    assert parsed["requires"] == ["github_write"] and parsed["invalid"] == []

    heading = _card_body("Requisitos de execução:", "- github_write", "## Critérios", "- toolchain_invalido")
    assert pc.parse_card_requirements(heading) == {"requires": ["github_write"], "invalid": [], "notes": []}

    # linhas sem bullet continuam sendo tokens (`toolchain:x@y` não é um `Label: texto`)
    plain = _card_body("Requisitos de execução:", "toolchain:dotnet@11", "writable_workspace", "", "Objetivo: algo")
    assert pc.parse_card_requirements(plain)["requires"] == ["toolchain:dotnet@11", "writable_workspace"]

    # rótulo com várias palavras e cartão com a seção no fim
    multi = _card_body("Requisitos de execução:", "- network_github", "Critérios de aceite: testes verdes")
    assert pc.parse_card_requirements(multi)["requires"] == ["network_github"]
    res = pc.lint_card("T", body, "engineer")
    assert not any("Objetivo" in e for e in res["errors"])


def test_launch_workflow_infers_board_repo_before_lint(tmp_path):
    class BoardKb(FakeKb):
        def snapshot(self, board=None):
            return {"board": "default", "tasks": [{"id": "0", "completion_contract": REPO_SLUG, "body": ""}]}

    kb = BoardKb()
    ctx = _make_ctx(tmp_path, kb)
    launched = cp.launch_workflow(ctx, template_id="feature-slice", summary="Health", description="Add /healthz conforme .spec/healthz.md", auto_dispatch=False)
    assert len(launched["cards"]) == 1
    assert all(f"Repo: {REPO_SLUG}" in c["body"] for c in kb.cards)

    other = tmp_path / "other"
    other.mkdir()
    plain = FakeKb()
    with pytest.raises(ValueError, match="repositório ausente"):
        cp.launch_workflow(_make_ctx(other, plain), template_id="feature-slice", summary="Health", description="Add /healthz conforme .spec/healthz.md", auto_dispatch=False)
    assert plain.cards == []


# ------------------------------------------------------------------ GitHub App write proof + mise toolchains

WRITE_PROBE_PATH = f"/repos/{REPO_SLUG}/git/refs/heads/{pc._WRITE_PROBE_REF}"


def test_probe_repo_github_app_token_push_false_but_write_proven_by_nonmutating_patch(tmp_path):
    """Installation tokens of a GitHub App always report `permissions.push=false` (the bot is no collaborator)."""
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", "RISEON_GITHUB_TOKEN=ghs_apptoken\n")
    seen: list[tuple[str, str, object]] = []

    class AppFake(FakeGitHub):
        def __call__(self, path, token, **kw):
            seen.append((path, kw.get("method", "GET"), kw.get("payload")))
            return super().__call__(path, token, **kw)

    gh = AppFake({WRITE_PROBE_PATH: (422, {"message": "Reference does not exist"})}, push=False)
    result = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=gh)
    assert result["github_write"]["ok"] is True
    assert "422" in result["github_write"]["detail"] and "ghs_apptoken" not in repr(result)
    patches = [(p, m, pl) for p, m, pl in seen if m == "PATCH"]
    assert patches == [(WRITE_PROBE_PATH, "PATCH", {"sha": "0" * 40, "force": False})]  # never a mutating payload
    assert pc.evaluate_card_readiness(["github_write"], None, repo_probe=result)["ready"] is True


@pytest.mark.parametrize("status", [403, 404, 0])
def test_probe_repo_github_without_write_keeps_missing_with_probe_status(tmp_path, status):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", "RISEON_GITHUB_TOKEN=ghs_readonly\n")
    gh = FakeGitHub({WRITE_PROBE_PATH: (status, {"message": "Resource not accessible by integration"})}, push=False)
    result = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=gh)
    assert result["github_write"]["ok"] is False
    detail = result["github_write"]["detail"]
    assert "não tem push" in detail and "probe de escrita" in detail
    assert (f"HTTP {status}" if status else "inalcançável") in detail or status == 0
    assert pc.evaluate_card_readiness(["github_write"], None, repo_probe=result)["ready"] is False


def test_probe_repo_github_push_true_skips_the_write_probe(tmp_path):
    home = tmp_path / "home"
    home.mkdir()
    _write_env(home, "engineer", f"GITHUB_TOKEN={PAT}\n")
    gh = FakeGitHub()
    result = pc.probe_repo_github(REPO_SLUG, "engineer", home, http_get=gh)
    assert result["github_write"] == {"ok": True, "detail": "permissions.push=true"}
    assert WRITE_PROBE_PATH not in [p for p, _t in gh.calls]


def _report_with_mise(*, node: str = "v26.13.0", installed: dict | None = None, installable: bool = True, mise: bool = True) -> dict:
    rep = _report(node=node)
    rep["capabilities"]["mise_toolchains"] = {
        "mise_available": mise,
        "installable": installable,
        "installed": installed or {},
    }
    return rep


def test_readiness_node_22_with_active_26_is_satisfied_when_installed_or_installable():
    # Exatamente o caso da homologação: node ativo 26.13.0, cartão exige node@22.
    cached = pc.evaluate_card_readiness(["toolchain:node@22"], _report_with_mise(installed={"node": ["26.13.0", "22.14.0"]}))
    assert cached["ready"] is True
    assert "22.14.0" in cached["satisfied"][0]["evidence"] and "cache compartilhado" in cached["satisfied"][0]["evidence"]

    on_demand = pc.evaluate_card_readiness(["toolchain:node@22"], _report_with_mise(installed={"node": ["26.13.0"]}))
    assert on_demand["ready"] is True
    assert "instalável sob demanda via mise" in on_demand["satisfied"][0]["evidence"]
    assert "ativo: 26.13.0" in on_demand["satisfied"][0]["evidence"]


def test_readiness_toolchain_still_missing_without_mise_proof_and_for_dotnet():
    # sem mise/toolchains gravável não há como instalar: continua faltando com a versão ativa no motivo
    res = pc.evaluate_card_readiness(["toolchain:node@22"], _report_with_mise(installable=False, mise=False))
    assert res["ready"] is False and "26.13.0" in res["missing"][0]["reason"] and "22" in res["missing"][0]["reason"]

    # dotnet usa a sincronização própria de SDKs: instalável via mise NÃO basta
    rep = _report_with_mise()
    rep["capabilities"]["dotnet_sdks"] = ["10.0.100"]
    dotnet = pc.evaluate_card_readiness(["toolchain:dotnet@11"], rep)
    assert dotnet["ready"] is False and "10.0.100" in dotnet["missing"][0]["reason"]

    # toolchains fora da lista instalável (ex.: rust) seguem "não verificável"
    rust = pc.evaluate_card_readiness(["toolchain:rust@1.80"], _report_with_mise())
    assert rust["ready"] is False and "não verificável" in rust["missing"][0]["reason"]


def test_probe_executor_capabilities_reports_mise_cache_versions_ignoring_aliases(tmp_path):
    ctx = _make_ctx(tmp_path)
    node_dir = ctx.toolchains_dir / "installs" / "node"
    for version in ("26.13.0", "22.14.0"):
        (node_dir / version).mkdir(parents=True)
    (node_dir / "22").symlink_to(node_dir / "22.14.0")  # aliases do mise não contam como versões
    (node_dir / "latest").symlink_to(node_dir / "26.13.0")
    report = pc.probe_executor_capabilities(ctx)
    mise_caps = report["capabilities"]["mise_toolchains"]
    assert mise_caps["installed"] == {"node": ["26.13.0", "22.14.0"]}
    assert set(mise_caps) == {"mise_available", "installable", "installed"}
    # Hermes-local directories do not prove availability in the worker volume.
    assert pc.evaluate_card_readiness(["toolchain:node@22"], report)["ready"] is False
