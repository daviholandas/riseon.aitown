# Sandbox for project files and commands. It runs with --network none and an
# empty home; it never holds a login.
# Build context: proof/agent-clis
FROM node:22-bookworm-slim@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e

RUN apt-get update \
 && apt-get install -y --no-install-recommends python3 python3-pytest git \
 && rm -rf /var/lib/apt/lists/*

COPY docker/sandbox/proof-run /usr/local/bin/proof-run

RUN mkdir -p /work /tmp/proof-runs && chown node:node /work /tmp/proof-runs
USER node
WORKDIR /work
ENV HOME=/home/node
