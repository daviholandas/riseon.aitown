# Hardened non-root Hermes Agent + absorbed AI Town Factory governance image.
# Python 3.14 is the interpreter Hermes Agent targets (requires-python >=3.11,<3.15; its core
# dependency set is gated on python_version >= 3.14) and is the version CI exercises for factory/.
# Every FROM is pinned by digest; Renovate updates tag + digest together.
FROM python:3.14.11-slim-bookworm@sha256:b295aff0442bf828c71e01c8e6f4eab2076635fd84acc31099132efda6baffb7 AS builder

ENV PIP_DISABLE_PIP_VERSION_CHECK=1 \
    PIP_NO_CACHE_DIR=1

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# 1. Hash-locked dependencies (hermes-agent's own dependency set + PyYAML, cryptography, numpy,
#    snowballstemmer, and its pinned build backend). pip refuses any artifact whose hash differs.
COPY hub/images/hermes/requirements.txt /tmp/requirements.txt
RUN python -m venv /opt/venv && \
    /opt/venv/bin/pip install --require-hashes --no-deps -r /tmp/requirements.txt

# 2. hermes-agent pinned by immutable commit SHA (tags are mutable), verified after checkout.
#    Upstream blocks wheel/sdist builds outside Nix (setup.py guard) and resolves bundled assets from the
#    source-checkout layout, so it is installed editable from the verified checkout, which is kept at
#    /opt/hermes-agent (without .git).
ARG HERMES_AGENT_COMMIT=a6d60eda2aa6d0bf59189a79647ca8e35600a141
RUN git init /opt/hermes-agent && \
    git -C /opt/hermes-agent fetch --depth 1 https://github.com/NousResearch/hermes-agent.git "${HERMES_AGENT_COMMIT}" && \
    git -C /opt/hermes-agent checkout --detach FETCH_HEAD && \
    test "$(git -C /opt/hermes-agent rev-parse HEAD)" = "${HERMES_AGENT_COMMIT}" && \
    rm -rf /opt/hermes-agent/.git && \
    /opt/venv/bin/pip install --no-deps --no-build-isolation -e /opt/hermes-agent

FROM python:3.14.11-slim-bookworm@sha256:b295aff0442bf828c71e01c8e6f4eab2076635fd84acc31099132efda6baffb7

ENV DEBIAN_FRONTEND=noninteractive \
    PYTHONUNBUFFERED=1 \
    HERMES_HOME=/var/lib/aitown/hermes-home \
    HERMES_DISABLE_LAZY_INSTALLS=1

# `apt-get upgrade` pulls security fixes published after the pinned base digest (the CI image scan gates this).
RUN apt-get update && apt-get upgrade -y && apt-get install -y --no-install-recommends \
      bash \
      ca-certificates \
      curl \
      git \
      jq \
      openssl \
      tini && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# Hermes Agent + hash-locked dependencies built in the builder stage (no compilers or pip in the runtime path).
COPY --from=builder /opt/venv /opt/venv
COPY --from=builder /opt/hermes-agent /opt/hermes-agent
ENV PATH="/opt/venv/bin:${PATH}"

RUN groupadd --gid 1000 aitown && \
    useradd --uid 1000 --gid 1000 --create-home --home-dir /home/aitown --shell /bin/bash aitown && \
    mkdir -p /var/lib/aitown/hermes-home/memory /workspaces /opt/aitown/factory && \
    chown -R 1000:1000 /var/lib/aitown /workspaces /home/aitown

COPY hub/images/hermes/entrypoint.sh /usr/local/bin/aitown-hermes-entrypoint
RUN chmod 0755 /usr/local/bin/aitown-hermes-entrypoint

USER 1000:1000
WORKDIR /workspaces

ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/aitown-hermes-entrypoint"]
CMD ["hermes", "gateway", "run"]
