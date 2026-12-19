# Housekeeper Hub services (ADR-0013): the defect API and the Telegram poller share one small, stdlib-only image.
# The service is chosen by the first argument (`api` or `poller`); the compose service sets it as `command`.
# Non-root, no build toolchain, no third-party dependencies (nothing to resolve at build time beyond the base image),
# and compatible with a read-only root filesystem: the only writable path is the state volume mounted at /var/lib/housekeeper.
# The base digest is the one the Hermes image already uses; Renovate updates tag + digest together.
#
# SQLite note: the Debian libsqlite3 in this base predates the WAL-reset fix (https://sqlite.org/wal.html#walresetbug),
# which needs concurrent writers or checkpointers on separate connections. The API serialises every database access
# on one connection in one process, so that condition cannot occur here.
FROM python:3.14.11-slim-trixie@sha256:4f5e968fa5626f4e8cd05b669f930d985d25643c98017d71e4a013f42c5debe0

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PYTHONPATH=/opt/housekeeper

# `apt-get upgrade` pulls security fixes published after the pinned base digest (the CI image scan gates this).
RUN apt-get update && apt-get upgrade -y && apt-get clean && rm -rf /var/lib/apt/lists/*

# State directory owned by the unprivileged user so a fresh named volume inherits the ownership.
RUN mkdir -p /var/lib/housekeeper && chown 65532:65532 /var/lib/housekeeper

COPY factory/housekeeper/api/housekeeper_api /opt/housekeeper/housekeeper_api
COPY factory/housekeeper/poller/housekeeper_poller /opt/housekeeper/housekeeper_poller
COPY hub/images/housekeeper-hub/entrypoint.sh /usr/local/bin/housekeeper-entrypoint

USER 65532:65532
WORKDIR /opt/housekeeper
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/housekeeper-entrypoint"]
CMD ["api"]
