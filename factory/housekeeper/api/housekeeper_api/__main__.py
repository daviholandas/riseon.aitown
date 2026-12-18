"""`python -m housekeeper_api`: run the defect API from environment configuration."""
from __future__ import annotations

import os
import signal
import sys
import threading

from .config import Config, ConfigError
from .forge import GitHubForge
from .server import make_server
from .service import Service


def main() -> int:
    try:
        config = Config.from_env()
    except ConfigError as exc:
        sys.stderr.write(f"housekeeper-api: configuration error: {exc}\n")
        return 2
    os.makedirs(os.path.dirname(config.db_path) or ".", exist_ok=True)
    # Without a read-only forge credential and repository, repository-change closures fail closed (handoff).
    forge = GitHubForge(config.forge_repo, config.forge_read_token) if config.forge_repo and config.forge_read_token else None
    missing = [s for s in ("agent", "poller", "writer") if s not in config.token_digests]
    if missing:
        sys.stderr.write(f"housekeeper-api: token scopes disabled (no digest configured): {', '.join(missing)}\n")
    service = Service(config, forge=forge)
    server = make_server(service, config.listen_host, config.listen_port)
    stop = threading.Event()

    def _shutdown(*_: object) -> None:
        if not stop.is_set():
            stop.set()
            threading.Thread(target=server.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, _shutdown)
    signal.signal(signal.SIGINT, _shutdown)
    sys.stderr.write(f"housekeeper-api: listening on {config.listen_host}:{config.listen_port}\n")
    try:
        server.serve_forever()
    finally:
        server.server_close()
        service.close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
