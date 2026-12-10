"""E2E: the real factory/sandbox provider (DockerGVisorEnvironment) against the REAL sandbox-broker.

Runs inside the e2e-runner container (uid 1000 + broker socket group, no network; see hub/compose.e2e.yaml),
stdlib only. Hermes itself is not installed there, so its two base classes are stubbed; everything else
(BrokerClient over the Unix socket, role-scoped env forwarding, timeouts) is the production code path.
"""
import importlib.util
import os
import sys
import time
import types
import unittest

SANDBOX_PY = os.environ.get("E2E_FACTORY_SANDBOX", "/factory-sandbox/__init__.py")
SOCKET = os.environ.get("E2E_BROKER_SOCKET", "/run/sandbox-broker/broker.sock")
IMAGE = os.environ.get("E2E_SANDBOX_IMAGE", "aitown/sandbox-base:dev")


def _load_provider():
    agent = types.ModuleType("agent")
    provider = types.ModuleType("agent.terminal_env_provider")
    provider.TerminalEnvironmentProvider = type("TerminalEnvironmentProvider", (), {})
    backends = types.ModuleType("terminal_backends")
    env_mod = types.ModuleType("terminal_backends.environment")

    class Base:
        def __init__(self, cwd, timeout):
            self.cwd, self.timeout = cwd, timeout

    env_mod.BaseEnvironment = Base
    for name, mod in {
        "agent": agent,
        "agent.terminal_env_provider": provider,
        "terminal_backends": backends,
        "terminal_backends.environment": env_mod,
    }.items():
        sys.modules[name] = mod
    spec = importlib.util.spec_from_file_location("aitown_factory_sandbox_e2e", SANDBOX_PY)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


sandbox = _load_provider()

# Everything the Hermes process holds. A sandbox must see none of these values, whatever the role.
SECRETS = {
    "OPENAI_API_KEY": "sentinel-openai-6f1c",
    "ANTHROPIC_API_KEY": "sentinel-anthropic-2b7e",
    "GOOGLE_API_KEY": "sentinel-google-91ad",
    "TELEGRAM_BOT_TOKEN": "sentinel-telegram-47c0",
    "AITOWN_WOODPECKER_TOKEN": "sentinel-woodpecker-d3e8",
    "HERMES_DASHBOARD_PASSWORD": "sentinel-dashboard-0a5b",
    "AITOWN_FORGEJO_LEAD_TOKEN": "sentinel-lead-8c24",
    "AITOWN_GITHUB_LEAD_TOKEN": "sentinel-ghlead-5e19",
    "AITOWN_FORGEJO_TOKEN": "sentinel-deprecated-shared-77fb",
}
ENGINEER_TOKEN = "sentinel-engineer-forgejo-a1b2"
REVIEWER_TOKEN = "sentinel-reviewer-forgejo-c3d4"
ENGINEER_GH = "sentinel-engineer-github-e5f6"
REVIEWER_GH = "sentinel-reviewer-github-a7b8"


def host_env():
    env = dict(SECRETS)
    env.update(
        {
            "AITOWN_SANDBOX_BROKER_SOCKET": SOCKET,
            "AITOWN_SANDBOX_IMAGE": IMAGE,
            "AITOWN_FORGE_PROVIDER": "forgejo",
            "AITOWN_FORGEJO_URL": "https://forge.example.com",
            "AITOWN_FORGEJO_ENGINEER_TOKEN": ENGINEER_TOKEN,
            "AITOWN_FORGEJO_REVIEWER_TOKEN": REVIEWER_TOKEN,
            "AITOWN_GITHUB_ENGINEER_TOKEN": ENGINEER_GH,
            "AITOWN_GITHUB_REVIEWER_TOKEN": REVIEWER_GH,
        }
    )
    return env


def new_env(role, suffix):
    return sandbox.DockerGVisorEnvironment(
        "/workspaces",
        120,
        task_id=f"e2e-py-{suffix}-{os.getpid()}",
        env=host_env(),
        exec_cfg={"memory_mb": 256, "cpus": 0.5, "ttl_seconds": 900},
        role=role,
    )


def run(env, command, **kwargs):
    return env.execute(command, **kwargs)


class ProviderE2E(unittest.TestCase):
    def make(self, role, suffix):
        env = new_env(role, suffix)
        self.addCleanup(env.cleanup)
        self.assertTrue(env.sandbox_id)
        return env

    def test_reviewer_never_receives_write_tokens_or_hub_secrets(self):
        env = self.make("reviewer", "rev")
        out = run(env, "env; echo ---; tr '\\0' '\\n' < /proc/1/environ")
        self.assertEqual(out["returncode"], 0, out)
        text = out["output"]
        self.assertIn(f"AITOWN_FORGE_TOKEN={REVIEWER_TOKEN}", text)
        self.assertIn(f"GITHUB_TOKEN={REVIEWER_GH}", text)
        self.assertIn("AITOWN_FORGEJO_URL=https://forge.example.com", text)
        forbidden_values = list(SECRETS.values()) + [ENGINEER_TOKEN, ENGINEER_GH]
        for value in forbidden_values:
            self.assertNotIn(value, text, f"{value} leaked into the reviewer sandbox")
        names = {line.split("=", 1)[0] for line in text.splitlines() if "=" in line}
        for name in list(SECRETS) + ["AITOWN_FORGEJO_ENGINEER_TOKEN", "AITOWN_GITHUB_ENGINEER_TOKEN"]:
            self.assertNotIn(name, names)
        # Per-exec delivery only: PID 1 (container creation env) carries no credential at all.
        pid1 = text.split("---", 1)[1]
        self.assertNotIn(REVIEWER_TOKEN, pid1)

    def test_engineer_gets_only_its_own_token(self):
        env = self.make("engineer", "eng")
        text = run(env, "env")["output"]
        self.assertIn(f"AITOWN_FORGE_TOKEN={ENGINEER_TOKEN}", text)
        for value in list(SECRETS.values()) + [REVIEWER_TOKEN, REVIEWER_GH]:
            self.assertNotIn(value, text)

    def test_lead_sandbox_is_credential_free(self):
        env = self.make("architect-lead", "lead")
        text = run(env, "env")["output"]
        self.assertNotIn("AITOWN_FORGE_TOKEN", text)
        self.assertNotIn("GITHUB_TOKEN", text)
        for value in list(SECRETS.values()) + [ENGINEER_TOKEN, REVIEWER_TOKEN]:
            self.assertNotIn(value, text)

    def test_exec_past_the_old_60s_client_timeout(self):
        env = self.make("engineer", "long")
        started = time.monotonic()
        out = run(env, "sleep 70; echo done-after-70", timeout=120)
        self.assertEqual(out["returncode"], 0, out)
        self.assertIn("done-after-70", out["output"])
        self.assertGreaterEqual(time.monotonic() - started, 70)

    def test_timeout_is_enforced_and_sandbox_survives(self):
        env = self.make("engineer", "tmo")
        started = time.monotonic()
        out = run(env, "sleep 300", timeout=3)
        self.assertIn(out["returncode"], (124, 137), out)
        self.assertLess(time.monotonic() - started, 30)
        self.assertEqual(run(env, "echo alive")["output"].strip(), "alive")

    def test_workspace_and_cleanup(self):
        env = self.make("engineer", "ws")
        out = run(env, "pwd; echo data > f.txt && cat f.txt", cwd=None)
        self.assertEqual(out["returncode"], 0, out)
        self.assertIn("data", out["output"])
        sandbox_id = env.sandbox_id
        env.cleanup()
        code, data = env.broker.request("GET", "/v1/sandboxes")
        self.assertEqual(code, 200)
        self.assertNotIn(sandbox_id, [s.get("id") for s in data.get("sandboxes", [])])
        with self.assertRaises(RuntimeError):
            env.execute("true")


if __name__ == "__main__":
    unittest.main(verbosity=2)
