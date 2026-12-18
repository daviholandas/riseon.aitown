"""`python -m housekeeper_runner`: run one housekeeper task from the environment the scheduler provides."""
from __future__ import annotations

import os
import signal
import sys

from .api import ApiClient
from .config import Config, ConfigError
from .forge import ForgeClient
from .gitops import proxy_env
from .runner import EXIT_CONFIG, Runner


def main() -> int:
    try:
        cfg = Config.from_env(os.environ)
    except ConfigError as exc:
        print(f"housekeeper-runner: configuration error: {exc}", file=sys.stderr)
        return EXIT_CONFIG
    # The defect API and the LLM gateway are Hub-internal: they bypass the egress proxy the forge goes through.
    os.environ.update(proxy_env(os.environ, cfg))
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))
    api = ApiClient(cfg.api_url, cfg.agent_token, cfg.run_id, cfg.defect_id, comment_max_chars=cfg.comment_max_chars,
                    secrets=(cfg.forge_token,))
    forge = ForgeClient(cfg.forge_api_url, cfg.forge_repo, cfg.forge_token)
    return Runner(cfg, api, forge).execute()


if __name__ == "__main__":
    sys.exit(main())
