"""Apply the image's Lead policy and configure the Bright gateway."""

import os
import shutil
import sys
import tempfile
from pathlib import Path

import yaml


home = Path(sys.argv[1])
path = home / "config.yaml"
config = yaml.safe_load(path.read_text(encoding="utf-8")) if path.exists() else None
if config is None:
    config = {}

before = yaml.safe_dump(config)
# The Lead's rules come from the image, read-only: an older copy on the volume never shadows them.
lead = Path("/opt/aitown/factory/profiles/architect-lead")
for name in ("skills", "SOUL.md"):
    target = home / name
    source = lead / name
    if name == "SOUL.md" and os.environ.get("AITOWN_COORDINATOR_ENABLED") == "1":
        source = Path("/opt/aitown/factory/coordinator/SOUL.md")
    if not (target.is_symlink() and target.readlink() == source):
        if target.is_dir() and not target.is_symlink():
            shutil.rmtree(target)
        else:
            target.unlink(missing_ok=True)
        target.symlink_to(source)
policy = yaml.safe_load((lead / "config.yaml").read_text(encoding="utf-8"))
policy.pop("gateway", None)  # gateway.standalone is for the per-run homes aitown-hermes-role creates
config.update(policy)
if os.environ.get("AITOWN_AGENTS_ENABLED") == "1":
    config["model"] = {"provider": "zai", "default": "glm-5.4"}
    config["fallback_providers"] = [{"provider": "minimax", "model": "MiniMax-M4"}]
    plugins = config.setdefault("plugins", {})
    plugins["enabled"] = [p for p in plugins.get("enabled", [])
                          if p != "claude-subscription-directsdk-experimental"]
    disabled = plugins.setdefault("disabled", [])
    if "claude-subscription-directsdk-experimental" not in disabled:
        disabled.append("claude-subscription-directsdk-experimental")
config.setdefault("security", {})["allow_lazy_installs"] = False
config.setdefault("plugins", {})["auto_apply"] = False
if os.environ.get("AITOWN_TELEGRAM_COMMANDS") == "1":
    enabled = config.setdefault("plugins", {}).setdefault("enabled", [])
    if "aitown-telegram" not in enabled:
        enabled.append("aitown-telegram")
if os.environ.get("AITOWN_COORDINATOR_ENABLED") == "1":
    enabled = config.setdefault("plugins", {}).setdefault("enabled", [])
    if "aitown-coordinator" not in enabled:
        enabled.append("aitown-coordinator")
    config.setdefault("agent", {})["max_turns"] = 8
# Hermes has no web page: the owner reaches the Lead through Telegram only.
config.setdefault("webapp", {}).update(enabled=False)
if os.environ.get("TELEGRAM_BOT_TOKEN"):
    extra = config.setdefault("platforms", {}).setdefault("telegram", {}).setdefault("extra", {})
    base = "http://aitown-credential-gateway:8080/telegram"
    extra.update(base_url=f"{base}/bot", base_file_url=f"{base}/file/bot")

rendered = yaml.safe_dump(config)
if rendered != before:
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=home, delete=False) as tmp:
        try:
            tmp.write(rendered)
            tmp.close()
            os.replace(tmp.name, path)
        finally:
            Path(tmp.name).unlink(missing_ok=True)
