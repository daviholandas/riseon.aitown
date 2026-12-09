# Hardened non-root Hermes Agent + absorbed AI Town Factory governance image.
FROM python:3.13.12-slim-bookworm

ENV DEBIAN_FRONTEND=noninteractive \
    PYTHONUNBUFFERED=1 \
    HERMES_HOME=/var/lib/aitown/hermes-home \
    HERMES_DISABLE_LAZY_INSTALLS=1

RUN apt-get update && apt-get install -y --no-install-recommends \
      bash \
      ca-certificates \
      curl \
      git \
      jq \
      openssl \
      tini && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# Install pinned Hermes Agent + PyYAML + cryptography (Hermes Mobile AES-256-GCM previews) + numpy/snowballstemmer (Holographic SQLite/HRR memory)
ARG HERMES_AGENT_REF=v0.23.6
RUN pip install --no-cache-dir \
      "pyyaml>=6.0,<7.0" \
      "cryptography>=50,<51" \
      "numpy>=1.26,<3" \
      "snowballstemmer>=2.2,<4" \
      "git+https://github.com/NousResearch/hermes-agent.git@${HERMES_AGENT_REF}"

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
