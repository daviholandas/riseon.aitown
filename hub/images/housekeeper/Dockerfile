# Factory Housekeeper runner (ADR-0013): one ephemeral, non-interactive omp run per defect. Deliberately NOT layered on
# the Hermes image: omp + git + Python + the focused-check toolchain only. The container holds no LLM key (omp talks to the
# credential gateway through a placeholder key), no Telegram token and no docker.sock; the scheduler creates it under a
# read-only rootfs with tmpfs scratch, so HOME, TMPDIR and the work tree all live under /tmp and /work.
FROM python:3.14.11-slim-trixie@sha256:4f5e968fa5626f4e8cd05b669f930d985d25643c98017d71e4a013f42c5debe0 AS omp-fetch

# Release binary of omp (verified against security/artifacts.lock.yaml). The binary is a self-contained glibc
# executable, so it needs no Node, Bun or package manager at runtime.
ARG OMP_VERSION=19.8.2
ARG OMP_SHA256=785fbbe9463831d1e5848def84c1f14d5170698347b7f0bb68900c063fcb3c19
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && \
    curl -fsSL --retry 3 -o /tmp/omp \
      "https://github.com/can1357/oh-my-pi/releases/download/v${OMP_VERSION}/omp-linux-x64" && \
    echo "${OMP_SHA256}  /tmp/omp" | sha256sum -c - && \
    install -m 0755 /tmp/omp /usr/local/bin/omp

FROM python:3.14.11-slim-trixie@sha256:4f5e968fa5626f4e8cd05b669f930d985d25643c98017d71e4a013f42c5debe0

# `apt-get upgrade` pulls security fixes published after the pinned base digest (the CI image scan gates this).
RUN apt-get update && apt-get upgrade -y && apt-get install -y --no-install-recommends \
      ca-certificates \
      git && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# Focused-check toolchain, hash-locked (pip refuses any artifact whose hash differs).
COPY hub/images/housekeeper/requirements.txt /tmp/requirements.txt
RUN pip install --no-cache-dir --require-hashes --no-deps --only-binary=:all: -r /tmp/requirements.txt && \
    rm -f /tmp/requirements.txt

COPY --from=omp-fetch /usr/local/bin/omp /usr/local/bin/omp
COPY factory/housekeeper/runner /opt/housekeeper/runner

RUN groupadd --gid 1000 housekeeper && \
    useradd --uid 1000 --gid 1000 --no-create-home --home-dir /tmp/housekeeper-home --shell /usr/sbin/nologin housekeeper && \
    install -d -o 1000 -g 1000 /work

ENV PYTHONPATH=/opt/housekeeper/runner \
    PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    HOME=/tmp/housekeeper-home \
    TMPDIR=/tmp \
    GIT_TERMINAL_PROMPT=0

USER 1000:1000
WORKDIR /work
ENTRYPOINT ["python3", "-m", "housekeeper_runner"]
