"""Configure the Bright gateway without installing the factory profiles."""

import os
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
config.setdefault("security", {})["allow_lazy_installs"] = False
config.setdefault("plugins", {})["auto_apply"] = False
config.setdefault("webapp", {}).update(enabled=True, host="0.0.0.0", port=9119)
config.setdefault("dashboard", {})["trusted_proxies"] = ["172.16.0.0/12", "10.0.0.0/8"]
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
