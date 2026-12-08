import importlib.util
import json
import subprocess
import sys
import types
from pathlib import Path

import pytest


@pytest.fixture
def backend(monkeypatch):
    agent = types.ModuleType("agent")
    provider = types.ModuleType("agent.terminal_env_provider")
    provider.TerminalEnvironmentProvider = type("TerminalEnvironmentProvider", (), {})
    tools = types.ModuleType("tools")
    environments = types.ModuleType("tools.environments")
    base = types.ModuleType("tools.environments.base")

    class Base:
        def __init__(self, cwd, timeout):
            self.cwd, self.timeout = cwd, timeout

        def execute(self, command, **kwargs):
            return {"output": command, "returncode": 0}

    base.BaseEnvironment = Base
    output = types.ModuleType("tools.environments.base_output")
    output._popen_bash = lambda *a, **kw: None
    remote = types.ModuleType("tools.environments.remote_common")
    remote.bash_argv = lambda command, login=False: ["bash", "-c", command]
    remote.load_hermes_env_vars = lambda: {}
    remote.resolve_passthrough_env = lambda **kwargs: ({}, set())
    policy = types.ModuleType("tools.environments.local_env_policy")
    policy._is_hermes_internal_secret = lambda name: name.upper().startswith("GATEWAY_RELAY_")
    cli = types.ModuleType("hermes_cli")
    cli_config = types.ModuleType("hermes_cli.config")
    cli_config.read_raw_config = lambda: {}
    cli_config.cfg_get = lambda config, *keys: None
    for name, module in {
        "agent": agent,
        "agent.terminal_env_provider": provider,
        "tools": tools,
        "tools.environments": environments,
        "tools.environments.base": base,
        "tools.environments.base_output": output,
        "tools.environments.remote_common": remote,
        "tools.environments.local_env_policy": policy,
        "hermes_cli": cli,
        "hermes_cli.config": cli_config,
    }.items():
        monkeypatch.setitem(sys.modules, name, module)
    spec = importlib.util.spec_from_file_location("sandbox_test_plugin", Path(__file__).parents[1] / "sandbox" / "__init__.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    monkeypatch.setattr(module.shutil, "which", lambda tool: "/usr/bin/kubectl" if tool == "kubectl" else None)
    return module


@pytest.fixture
def credentials(tmp_path):
    path = tmp_path / "k8s-sandbox.yaml"
    path.write_text("apiVersion: v1\nkind: Config\n")
    path.chmod(0o600)
    return {"RISEON_K8S_SANDBOX_KUBECONFIG": str(path)}


class Runner:
    def __init__(self):
        self.calls = []
        self.pods = {}
        self.fail = None
        self.ready = True

    def __call__(self, argv, **kwargs):
        self.calls.append((argv, kwargs.get("input")))
        if self.fail and self.fail(argv, kwargs):
            return subprocess.CompletedProcess(argv, 1, "", "failure")
        if "create" in argv and "-f" in argv:
            pod = json.loads(kwargs["input"])
            self.pods[pod["metadata"]["name"]] = pod
            return subprocess.CompletedProcess(argv, 0, "", "")
        if "get" in argv and "pod" in argv:
            name = argv[argv.index("pod") + 1]
            status = {
                "phase": "Running",
                "conditions": [{"type": "Ready", "status": "True" if self.ready else "False"}],
            }
            return subprocess.CompletedProcess(argv, 0, json.dumps({"status": status}), "")
        if "delete" in argv and "pod" in argv:
            name = argv[argv.index("pod") + 1]
            self.pods.pop(name, None)
            return subprocess.CompletedProcess(argv, 0, "", "")
        if "exec" in argv:
            return subprocess.CompletedProcess(argv, 0, "", "")
        raise AssertionError(f"unexpected kubectl call: {argv}")


def test_ephemeral_pod_lifecycle_and_security_context(backend, credentials):
    runner = Runner()
    env = backend.SandboxEnvironment("/workspace", 20, task_id="t_abc123", env=credentials, runner=runner)
    assert len(runner.pods) == 1
    pod = next(iter(runner.pods.values()))
    assert pod["metadata"]["name"].startswith("aitown-sbx-t-abc123-")
    assert pod["metadata"]["namespace"] == "sandbox"
    spec = pod["spec"]
    assert spec["restartPolicy"] == "Never"
    assert spec["automountServiceAccountToken"] is False
    assert spec["activeDeadlineSeconds"] == 3600
    assert spec["securityContext"]["runAsNonRoot"] is True
    assert spec["securityContext"]["runAsUser"] == 1000
    assert spec["securityContext"]["seccompProfile"]["type"] == "RuntimeDefault"
    container = spec["containers"][0]
    assert container["securityContext"]["allowPrivilegeEscalation"] is False
    assert container["securityContext"]["readOnlyRootFilesystem"] is True
    assert container["securityContext"]["capabilities"]["drop"] == ["ALL"]
    mounts = {m["mountPath"] for m in container["volumeMounts"]}
    assert {"/workspace", "/home/agent", "/tmp", "/var/tmp"} <= mounts
    assert env.execute("hello")["output"] == "hello"
    assert not env.uses_host_filesystem
    assert backend.SandboxProvider.strip_env_keys == backend.CREDENTIALS

    env.cleanup()
    assert runner.pods == {}
    assert any("delete" in argv and "--ignore-not-found" in argv and "--wait=false" in argv for argv, _ in runner.calls)


def test_parallel_sessions_do_not_block_each_other(backend, credentials):
    runner = Runner()
    first = backend.SandboxEnvironment("/workspace", 20, task_id="card-1", env=credentials, runner=runner)
    second = backend.SandboxEnvironment("/workspace", 20, task_id="card-2", env=credentials, runner=runner)
    try:
        assert first.pod_name != second.pod_name
        assert len(runner.pods) == 2
    finally:
        first.cleanup()
        second.cleanup()
    assert runner.pods == {}


def test_missing_or_open_kubeconfig_fails_closed(backend, credentials):
    runner = Runner()
    path = credentials.pop("RISEON_K8S_SANDBOX_KUBECONFIG")
    with pytest.raises(RuntimeError):
        backend.SandboxEnvironment("/workspace", 20, env=credentials, runner=runner)
    credentials["RISEON_K8S_SANDBOX_KUBECONFIG"] = path
    Path(path).chmod(0o644)
    with pytest.raises(RuntimeError):
        backend.SandboxEnvironment("/workspace", 20, env=credentials, runner=runner)
    assert runner.calls == []


def test_passthrough_uses_stdin_and_fd_never_argv(backend, credentials, monkeypatch, tmp_path):
    secret = "quote'\" and newline\n$(touch injected) $HOME `touch injected2`"
    runner = Runner()
    original_call = runner.__call__
    transfers = []

    def run(argv, **kwargs):
        if "exec" in argv and kwargs.get("input") is not None:
            transfers.append(kwargs["input"])
            runner.calls.append((argv, kwargs.get("input")))
            return subprocess.run(
                ["sh", "-c", argv[-1]],
                input=kwargs["input"],
                text=True,
                cwd=tmp_path,
                capture_output=True,
                env={"HOME": str(tmp_path), "PATH": "/bin:/usr/bin"},
            )
        return original_call(argv, **kwargs)

    monkeypatch.setattr(backend, "forward_names", lambda: ("GITHUB_TOKEN",))
    monkeypatch.setattr(
        backend,
        "resolve_passthrough_env",
        lambda **kwargs: ({"GITHUB_TOKEN": secret, "RISEON_K8S_SANDBOX_KUBECONFIG": "never-forward"}, set()),
    )

    def execute_remote(argv, stdin_data, **kwargs):
        runner.calls.append((argv, stdin_data))
        return subprocess.run(
            ["sh", "-c", argv[-1]],
            input=stdin_data,
            text=True,
            cwd=tmp_path,
            capture_output=True,
            env={"HOME": str(tmp_path), "PATH": "/bin:/usr/bin"},
        )

    monkeypatch.setattr(backend, "_popen_bash", execute_remote)
    env = backend.SandboxEnvironment("/workspace", 20, env=credentials, runner=run)
    try:
        result = env._run_bash('printf "%s" "$GITHUB_TOKEN"; cat >/dev/null', stdin_data="file input")
        assert result.returncode == 0
        assert result.stdout == secret
        assert all(secret not in arg for argv, _ in runner.calls for arg in argv)
        assert all("never-forward" not in payload for payload in transfers)
        assert not (tmp_path / "injected").exists()
        assert not (tmp_path / "injected2").exists()
    finally:
        env.cleanup()


def test_passthrough_delivery_failure_cleans_pod_without_exposing_secret(backend, credentials, monkeypatch):
    secret = "example secret"
    runner = Runner()
    monkeypatch.setattr(backend, "forward_names", lambda: ("GITHUB_TOKEN",))
    monkeypatch.setattr(backend, "resolve_passthrough_env", lambda **kwargs: ({"GITHUB_TOKEN": secret}, set()))

    def fail_exec(argv, kwargs):
        return "exec" in argv

    runner.fail = fail_exec
    with pytest.raises(RuntimeError) as error:
        backend.SandboxEnvironment("/workspace", 20, env=credentials, runner=runner)
    assert secret not in str(error.value)
    assert runner.pods == {}


def test_readiness_timeout_and_interrupt_delete_pod(backend, credentials):
    runner = Runner()
    runner.ready = False
    ticks = iter(range(0, 10000, 121))
    with pytest.raises(RuntimeError, match="timed out"):
        backend.SandboxEnvironment(
            "/workspace", 20, env=credentials, runner=runner, clock=lambda: next(ticks), sleep=lambda _: None
        )
    assert runner.pods == {}

    runner2 = Runner()
    def cancelled(argv, **kwargs):
        if "get" in argv and "pod" in argv:
            raise KeyboardInterrupt()
        return runner2(argv, **kwargs)
    with pytest.raises(KeyboardInterrupt):
        backend.SandboxEnvironment("/workspace", 20, env=credentials, runner=cancelled)
    assert runner2.pods == {}


def test_missing_kubectl_fails_closed(backend, credentials, monkeypatch):
    monkeypatch.setattr(backend.shutil, "which", lambda _: None)
    runner = Runner()
    with pytest.raises(RuntimeError, match="kubectl"):
        backend.SandboxEnvironment("/workspace", 20, env=credentials, runner=runner)
    assert runner.calls == []


@pytest.mark.parametrize("configured", [
    ["RISEON_K8S_SANDBOX_KUBECONFIG"], ["riseon_k8s_sandbox_kubeconfig"], ["GATEWAY_RELAY_SECRET"],
    ["BAD-NAME"], "GITHUB_TOKEN",
])
def test_prohibited_explicit_forward_name_is_rejected(backend, credentials, monkeypatch, configured):
    monkeypatch.setattr(sys.modules["hermes_cli.config"], "cfg_get", lambda *args: configured)
    with pytest.raises(RuntimeError):
        backend.SandboxEnvironment("/workspace", 20, env=credentials, runner=Runner())


def test_default_pod_manifest_mounts_static_pvc_mise_env_and_psa_restricted(backend, credentials):
    runner = Runner()
    sbx = backend.SandboxEnvironment("/workspace", 20, task_id="t_tc1", env=credentials, runner=runner)
    try:
        pod = next(iter(runner.pods.values()))
        spec = pod["spec"]
        container = spec["containers"][0]

        assert container["image"] == (
            "debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e"
        )
        assert "hostPath" not in json.dumps(pod)
        assert all("hostPath" not in vol for vol in spec["volumes"])

        assert {"name": "toolchains", "mountPath": "/toolchains"} in container["volumeMounts"]
        assert {
            "name": "toolchains",
            "persistentVolumeClaim": {"claimName": "sandbox-toolchains-cache"},
        } in spec["volumes"]

        env_map = {item["name"]: item["value"] for item in container["env"]}
        assert env_map == {
            "HOME": "/home/agent",
            "MISE_DATA_DIR": "/toolchains",
            "MISE_CACHE_DIR": "/toolchains/cache",
            "MISE_YES": "1",
            "PATH": "/toolchains/shims:/usr/local/bin:/usr/bin:/bin",
        }

        assert spec["automountServiceAccountToken"] is False
        assert spec["securityContext"] == {
            "runAsNonRoot": True,
            "runAsUser": 1000,
            "runAsGroup": 1000,
            "fsGroup": 1000,
            "seccompProfile": {"type": "RuntimeDefault"},
        }
        assert container["securityContext"] == {
            "allowPrivilegeEscalation": False,
            "readOnlyRootFilesystem": True,
            "capabilities": {"drop": ["ALL"]},
        }
        assert {
            "workspace": {"sizeLimit": "4Gi"},
            "home": {"sizeLimit": "1Gi"},
            "tmp": {"sizeLimit": "1Gi"},
            "var-tmp": {"sizeLimit": "1Gi"},
        } == {v["name"]: v["emptyDir"] for v in spec["volumes"] if "emptyDir" in v}
    finally:
        sbx.cleanup()


def test_toolchains_hostpath_env_fails_closed(backend, credentials):
    runner = Runner()
    env_cfg = {**credentials, "AITOWN_K8S_SANDBOX_TOOLCHAINS_HOSTPATH": "/toolchains"}
    with pytest.raises(RuntimeError, match=r"PSA restricted.*toolchains_pvc"):
        backend.SandboxEnvironment("/workspace", 20, task_id="t_hp", env=env_cfg, runner=runner)
    assert runner.calls == []


@pytest.mark.parametrize("bad_pvc", ["../bad", "Bad_Name", "bad pvc", "-leading", "trailing-"])
def test_invalid_toolchains_pvc_fails_closed(backend, credentials, bad_pvc):
    runner = Runner()
    env_cfg = {**credentials, "AITOWN_K8S_SANDBOX_TOOLCHAINS_PVC": bad_pvc}
    with pytest.raises(RuntimeError, match="invalid K8S_SANDBOX_TOOLCHAINS_PVC"):
        backend.SandboxEnvironment("/workspace", 20, task_id="t_bad_pvc", env=env_cfg, runner=runner)
    assert runner.calls == []


@pytest.mark.parametrize("disabled_pvc", ["", "none", "NONE", "None"])
def test_disabled_toolchains_pvc_omits_volume_and_keeps_default_mounts_and_mise_env(
    backend, credentials, disabled_pvc
):
    runner = Runner()
    env_cfg = {**credentials, "RISEON_K8S_SANDBOX_TOOLCHAINS_PVC": disabled_pvc}
    sbx = backend.SandboxEnvironment("/workspace", 20, task_id="t_nopvc", env=env_cfg, runner=runner)
    try:
        pod = next(iter(runner.pods.values()))
        spec = pod["spec"]
        container = spec["containers"][0]
        assert all(m["name"] != "toolchains" for m in container["volumeMounts"])
        assert all(v["name"] != "toolchains" for v in spec["volumes"])
        assert "hostPath" not in json.dumps(pod)
        assert {m["mountPath"] for m in container["volumeMounts"]} == {"/workspace", "/home/agent", "/tmp", "/var/tmp"}
        env_map = {item["name"]: item["value"] for item in container["env"]}
        assert env_map == {
            "HOME": "/home/agent",
            "MISE_DATA_DIR": "/toolchains",
            "MISE_CACHE_DIR": "/toolchains/cache",
            "MISE_YES": "1",
            "PATH": "/toolchains/shims:/usr/local/bin:/usr/bin:/bin",
        }
    finally:
        sbx.cleanup()


def test_custom_toolchains_pvc_name_mounted(backend, credentials):
    runner = Runner()
    env_cfg = {**credentials, "RISEON_K8S_SANDBOX_TOOLCHAINS_PVC": "custom-toolchains.v1"}
    sbx = backend.SandboxEnvironment("/workspace", 20, task_id="t_custom_pvc", env=env_cfg, runner=runner)
    try:
        pod = next(iter(runner.pods.values()))
        assert {
            "name": "toolchains",
            "persistentVolumeClaim": {"claimName": "custom-toolchains.v1"},
        } in pod["spec"]["volumes"]
    finally:
        sbx.cleanup()


@pytest.mark.parametrize(
    "image",
    [
        "debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e",
        "ghcr.io/example-org/aitown-infra/aitown-sandbox-base:v3@sha256:" + "a" * 64,
        "ghcr.io/example-org/aitown-infra/aitown-sandbox-base@sha256:" + "0123456789abcdef" * 4,
        "registry.internal:5000/team/sandbox-base:2026.12@sha256:" + "f" * 64,
    ],
)
def test_pinned_sha256_image_accepted(backend, credentials, image):
    cfg = backend.config({**credentials, "RISEON_K8S_SANDBOX_IMAGE": image})
    assert cfg["image"] == image


@pytest.mark.parametrize(
    "bad_image",
    [
        "debian@sha256:short",
        "debian@sha256:" + "A" * 64,
        "bad image",
        "../escape:v1",
        "ghcr.io/org/" + "a" * 290,
    ],
)
def test_invalid_image_rejected(backend, credentials, bad_image):
    with pytest.raises(RuntimeError, match="invalid K8S_SANDBOX_IMAGE"):
        backend.config({**credentials, "AITOWN_K8S_SANDBOX_IMAGE": bad_image})


def test_imports_hermes_0236_terminal_backends_without_legacy_tools_environments(monkeypatch, credentials):
    agent = types.ModuleType("agent")
    provider = types.ModuleType("agent.terminal_env_provider")
    provider.TerminalEnvironmentProvider = type("TerminalEnvironmentProvider", (), {})

    terminal_backends = types.ModuleType("terminal_backends")
    env_mod = types.ModuleType("terminal_backends.environment")

    class Base:
        def __init__(self, cwd, timeout):
            self.cwd, self.timeout = cwd, timeout

    env_mod.BaseEnvironment = Base
    out_mod = types.ModuleType("terminal_backends.environment_output")
    out_mod._popen_bash = lambda *a, **kw: None
    policy_mod = types.ModuleType("terminal_backends.local_env_policy")
    policy_mod._is_hermes_internal_secret = lambda name: False
    remote_mod = types.ModuleType("terminal_backends.remote_common")
    remote_mod.bash_argv = lambda command, login=False: ["bash", "-c", command]
    remote_mod.load_hermes_env_vars = lambda: {}
    remote_mod.resolve_passthrough_env = lambda **kwargs: ({}, set())

    cli = types.ModuleType("hermes_cli")
    cli_config = types.ModuleType("hermes_cli.config")
    cli_config.read_raw_config = lambda: {}
    cli_config.cfg_get = lambda config, *keys: None

    for legacy_name in list(sys.modules):
        if legacy_name == "tools" or legacy_name.startswith("tools.environments"):
            monkeypatch.delitem(sys.modules, legacy_name, raising=False)
    for name, module in {
        "agent": agent,
        "agent.terminal_env_provider": provider,
        "terminal_backends": terminal_backends,
        "terminal_backends.environment": env_mod,
        "terminal_backends.environment_output": out_mod,
        "terminal_backends.local_env_policy": policy_mod,
        "terminal_backends.remote_common": remote_mod,
        "hermes_cli": cli,
        "hermes_cli.config": cli_config,
    }.items():
        monkeypatch.setitem(sys.modules, name, module)

    spec = importlib.util.spec_from_file_location("sandbox_v0236_plugin", Path(__file__).parents[1] / "sandbox" / "__init__.py")
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    monkeypatch.setattr(module.shutil, "which", lambda tool: "/usr/bin/kubectl" if tool == "kubectl" else None)

    runner = Runner()
    env = module.SandboxEnvironment("/workspace", 20, task_id="t_v0236", env=credentials, runner=runner)
    try:
        assert module.SandboxProvider().name == "aitown-k8s-sandbox"
        assert module.RiskRoutedSandboxProvider().name == "aitown-sandbox"
        assert issubclass(module.SandboxEnvironment, Base)
    finally:
        env.cleanup()
