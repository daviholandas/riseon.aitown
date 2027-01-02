# Hardened non-root Hermes Agent image.
# Python 3.14 is the interpreter Hermes Agent targets (requires-python >=3.11,<3.15; its core
# dependency set is gated on python_version >= 3.14) and is the image runtime.
# Every FROM is pinned by digest; Renovate updates tag + digest together.

# hermes-agent release, pinned by the immutable commit its tag points to (tags are mutable). Renovate proposes new
# release tags (HERMES_AGENT_VERSION only); `make hermes-lock` then re-pins HERMES_AGENT_COMMIT to the commit the tag
# points to and regenerates requirements.txt
# (see docs/en/bright-stack.md).
# renovate: datasource=git-tags depName=https://github.com/NousResearch/hermes-agent
ARG HERMES_AGENT_VERSION=v1.1.3
ARG HERMES_AGENT_COMMIT=4f19896848cf7d09d934ec99c12f1c2e6c7de6ec

FROM python:3.14.11-slim-trixie@sha256:6d1ef73b35eb9aa9e2e268517bc82e2e8ec7a74dbac397b46c70b020331084d0 AS builder

ENV PIP_DISABLE_PIP_VERSION_CHECK=1 \
    PIP_NO_CACHE_DIR=1

RUN apt-get update && apt-get install -y --no-install-recommends build-essential ca-certificates curl git && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# 0. SQLite without the WAL-reset corruption bug (https://sqlite.org/wal.html#walresetbug, fixed in 3.51.3).
#    Debian's libsqlite3 (3.40.1 in bookworm, 3.46.1 in trixie) still has it, and Hermes Agent >= 1.0 then falls back
#    to journal_mode=DELETE, where Kanban/state readers block on every write. Built from the checksum-pinned
#    autoconf tarball (security/artifacts.lock.yaml) on the same base digest, so it matches the runtime libc;
#    upstream's own image does the same.
ARG SQLITE_VERSION=3550000
ARG SQLITE_RELEASE_YEAR=2026
ARG SQLITE_SHA256=1d9c4569215c99f8e8e1c4a8aa405a89105de45bb1ce010a6bfba9dfa74049e8
RUN curl -fsSL --retry 3 -o /tmp/sqlite.tar.gz \
      "https://sqlite.org/${SQLITE_RELEASE_YEAR}/sqlite-autoconf-${SQLITE_VERSION}.tar.gz" && \
    echo "${SQLITE_SHA256}  /tmp/sqlite.tar.gz" | sha256sum -c - && \
    tar -xzf /tmp/sqlite.tar.gz -C /tmp && \
    cd "/tmp/sqlite-autoconf-${SQLITE_VERSION}" && \
    CFLAGS="-O2 \
      -DSQLITE_ENABLE_FTS3 -DSQLITE_ENABLE_FTS3_PARENTHESIS -DSQLITE_ENABLE_FTS4 -DSQLITE_ENABLE_FTS5 \
      -DSQLITE_ENABLE_RTREE -DSQLITE_ENABLE_GEOPOLY -DSQLITE_ENABLE_COLUMN_METADATA -DSQLITE_ENABLE_UNLOCK_NOTIFY \
      -DSQLITE_ENABLE_DBSTAT_VTAB -DSQLITE_ENABLE_DBPAGE_VTAB -DSQLITE_ENABLE_MATH_FUNCTIONS \
      -DSQLITE_ENABLE_PREUPDATE_HOOK -DSQLITE_ENABLE_SESSION -DSQLITE_SECURE_DELETE -DSQLITE_THREADSAFE=1 \
      -DSQLITE_MAX_VARIABLE_NUMBER=250000" \
      ./configure --prefix=/opt/sqlite --disable-static && \
    make -j"$(nproc)" && \
    make install && \
    rm -rf /opt/sqlite/bin /opt/sqlite/include /opt/sqlite/share /opt/sqlite/lib/pkgconfig /tmp/sqlite*

# Official Claude Code standalone binary (verified against security/artifacts.lock.yaml) for
# `claude-subscription-directsdk` (stateless Claude Pro/Max subscription transport).
ARG CLAUDE_CODE_VERSION=2.1.358
ARG CLAUDE_CODE_SHA256=b4867406bbf4053e627d466a46dde08b509962e4f0cd240deefc08ed440617d5
RUN curl -fsSL --retry 3 -o /tmp/claude \
      "https://downloads.claude.ai/claude-code-releases/${CLAUDE_CODE_VERSION}/linux-x64/claude" && \
    echo "${CLAUDE_CODE_SHA256}  /tmp/claude" | sha256sum -c - && \
    install -d /opt/claude-code && \
    install -m 0755 /tmp/claude /opt/claude-code/claude && \
    rm -f /tmp/claude

# 1. Hash-locked dependencies (hermes-agent's own vetted dependency set + PyYAML, cryptography, numpy,
#    snowballstemmer, and its pinned build backend). pip refuses any artifact whose hash differs.
COPY nodes/bright/images/hermes/requirements.txt /tmp/requirements.txt
RUN python -m venv /opt/venv && \
    /opt/venv/bin/pip install --require-hashes --no-deps -r /tmp/requirements.txt

# 2. hermes-agent pinned by immutable commit SHA, verified after checkout.
#    Upstream blocks wheel/sdist builds outside Nix (setup.py guard) and resolves bundled assets from the
#    source-checkout layout, so it is installed editable from the verified checkout, which is kept at
#    /opt/hermes-agent (without .git).
#    Without .git, Hermes >= 1.0 reads its identity from install-stamp.json (written in step 3 with upstream's own
#    script): otherwise the version is "unknown" and `hermes profile install` refuses every distribution with a
#    `hermes_requires` (the factory profiles have one). `external` means the image is rebuilt and re-pulled, never
#    updated in place.
ARG HERMES_AGENT_VERSION
ARG HERMES_AGENT_COMMIT
RUN git init /opt/hermes-agent && \
    git -C /opt/hermes-agent fetch --depth 1 https://github.com/NousResearch/hermes-agent.git "${HERMES_AGENT_COMMIT}" && \
    git -C /opt/hermes-agent checkout --detach FETCH_HEAD && \
    test "$(git -C /opt/hermes-agent rev-parse HEAD)" = "${HERMES_AGENT_COMMIT}" && \
    git -C /opt/hermes-agent log -1 --format=%ct > /tmp/hermes-commit-date && \
    rm -rf /opt/hermes-agent/.git && \
    /opt/venv/bin/pip install --no-deps --no-build-isolation -e /opt/hermes-agent

# 3. Hermes's own package manager (PM). Hermes >= 1.0 publishes every plugin through PM, and a Docker-distributed
#    install must ship PM's runtime sealed in the image (otherwise: "packaged PM runtime is missing"). Like upstream's
#    image: PM stages the uv pinned in its own lock (pm/lock.json, sha256-verified at download) into a read-only
#    store, builds its independent runtime from its own locked dependency graph, and the install stamp names both.
#    PM expects ffmpeg, node and ripgrep at runtime (a sealed install without them reports "install out of sync" on
#    every start), so they are staged from the same lock, as upstream's image does. npm and pnpm are left out on
#    purpose (step 4), as is the optional Chromium (the factory runs no browser in Hermes).
#    PM is staged before the stamp exists (as upstream does): a Docker stamp makes PM demand the sealed runtime.
ENV HERMES_RUNTIME_DIR=/opt/hermes-runtime/tools
RUN cd /opt/hermes-agent && \
    HERMES_HOME=/tmp/pm-build-home /opt/venv/bin/python -c 'from pm import ensure; [ensure(name, explicit=True) for name in ("uv", "node", "ffmpeg", "ripgrep")]' && \
    HERMES_HOME=/tmp/pm-build-home /opt/venv/bin/python -c 'from pathlib import Path; from pm import stage_manager_runtime; stage_manager_runtime(python=Path("/usr/local/bin/python3.14"), destination=Path("/opt/hermes-runtime/pm-runtime"), project=Path("/opt/hermes-agent/pm"))' && \
    /opt/venv/bin/python /opt/hermes-agent/scripts/write_install_stamp.py \
      --output /opt/hermes-agent/install-stamp.json \
      --commit "${HERMES_AGENT_COMMIT}" --commit-date "$(cat /tmp/hermes-commit-date)" \
      --base-version "${HERMES_AGENT_VERSION#v}" --distance 0 \
      --source build --distribution docker --update-mechanism external && \
    /opt/venv/bin/python - <<'PY'
import json, os, pathlib
runtime = pathlib.Path("/opt/hermes-runtime/pm-runtime")
sites = list(runtime.glob("lib/python*/site-packages"))
assert len(sites) == 1, sites
(runtime / "pm-runtime.json").write_text(json.dumps({
    "python": os.path.relpath("/usr/local/bin/python3.14", runtime),
    "sitePackages": sites[0].relative_to(runtime).as_posix(),
}, indent=2) + "\n", encoding="utf-8")
stamp_path = pathlib.Path("/opt/hermes-agent/install-stamp.json")
stamp = json.loads(stamp_path.read_text(encoding="utf-8"))
stamp.update(pmRuntime=str(runtime), runtimeDir="/opt/hermes-runtime/tools")
stamp_path.write_text(json.dumps(stamp, indent=2) + "\n", encoding="utf-8")
PY
# 4. Drop the package managers this runtime never runs, which carry advisories with no fixed release:
#    - npm: every npm release (12.2.x included) bundles tar 7, and most tar 7 advisories are fixed only in tar 8,
#      a new API that npm cannot load. Hermes reaches no npm registry (nodes/bright/hermes/egress-allowlist.yaml), npx MCP
#      servers are disabled by policy (factory/config/config-policy/architect-lead.yaml) and the factory runs no
#      Node plugin, so npm is not staged. PM then reports "npm: not installed or outdated" at startup; that notice
#      is expected here and changes nothing else.
#    - pnpm: build_only upstream (optional in a sealed install); the runtime ships prebuilt UIs.
#    - node's bundled npm/npx (also tar 7, undici, brace-expansion) and the pip of PM's staged Python (old vendored
#      msgpack/urllib3): uv installs everything PM builds.
#    The changed trees get fresh digests from PM's own tree_digest, so explicit installs still verify them.
RUN cd /opt/hermes-agent && /opt/venv/bin/python - <<'PY'
import json, pathlib, shutil
import pm.store

tools = pathlib.Path("/opt/hermes-runtime/tools")
facts_path = tools / "facts.json"
original = facts_path.read_text(encoding="utf-8")
facts = json.loads(original)
assert json.dumps(facts, indent=2, sort_keys=True) + "\n" == original, "facts.json layout changed upstream"
packages = facts["packages"]
assert "npm" not in packages and "pnpm" not in packages, sorted(packages)

node = tools / packages["node"]["entry"]
for rel in ("bin/npm", "bin/npx"):
    (node / rel).unlink()
shutil.rmtree(node / "lib/node_modules/npm")

python = tools / packages["python"]["entry"]
site = python / "lib/python3.14/site-packages"
shutil.rmtree(site / "pip")
for dist in site.glob("pip-*.dist-info"):
    shutil.rmtree(dist)
for launcher in python.glob("bin/pip*"):
    launcher.unlink()

for name, entry in (("node", node), ("python", python)):
    packages[name]["digest"] = pm.store.tree_digest(entry)
facts_path.write_text(json.dumps(facts, indent=2, sort_keys=True) + "\n", encoding="utf-8")
PY
RUN rm -rf /tmp/pm-build-home /tmp/hermes-commit-date && \
    find /opt/hermes-runtime -name '*.lock' -type f -delete && \
    chmod -R a+rX,go-w /opt/hermes-runtime

# Enable the bundled Kanban desktop plugin by default in the browser-hosted Webapp so `/kanban`
# and the boards sidebar work out-of-the-box on every browser/device without per-browser localStorage
# opt-in (users can still explicitly disable it). Patched in `builder` before `webapp_builder` forks
# so runtime `/opt/hermes-agent` and `dist-webapp/hermes-build.json` keep matching source hashes.
RUN /opt/venv/bin/python - <<'PY'
import pathlib, re
plugin_path = pathlib.Path("/opt/hermes-agent/apps/desktop/src/plugins/kanban/plugin.tsx")
src = plugin_path.read_text(encoding="utf-8")
pattern = re.compile(r"(id:\s*'kanban',[\s\S]{0,400}?defaultEnabled:\s*)false\b")
patched, count = pattern.subn(r"\1true", src, count=1)
assert count == 1, f"expected 1 kanban defaultEnabled: false in {plugin_path}, found {count}"
plugin_path.write_text(patched, encoding="utf-8")
PY

# 5. Browser-hosted Hermes Webapp (apps/desktop/dist-webapp) built in a throwaway stage so pnpm and
#    node_modules never enter the runtime image (same separation upstream's Dockerfile uses).
FROM builder AS webapp_builder
RUN cd /opt/hermes-agent && \
    rm -f /opt/hermes-agent/install-stamp.json && \
    HERMES_HOME=/tmp/pm-webapp-home /opt/venv/bin/python -c 'from pathlib import Path; from pm import ensure, installed_package; ensure("pnpm", explicit=True); Path("/usr/local/bin/node").symlink_to(installed_package("node").binary); Path("/usr/local/bin/pnpm").symlink_to(installed_package("pnpm").binary)' && \
    node apps/desktop/scripts/build-webapp.mjs && \
    rm -rf /opt/hermes-agent/.build /tmp/pm-webapp-home

FROM python:3.14.11-slim-trixie@sha256:6d1ef73b35eb9aa9e2e268517bc82e2e8ec7a74dbac397b46c70b020331084d0

ARG HERMES_AGENT_VERSION
ARG HERMES_AGENT_COMMIT
LABEL io.aitown.hermes-agent.version="${HERMES_AGENT_VERSION}" \
      io.aitown.hermes-agent.commit="${HERMES_AGENT_COMMIT}"

ENV DEBIAN_FRONTEND=noninteractive \
    PYTHONUNBUFFERED=1 \
    HERMES_HOME=/var/lib/aitown/hermes-home \
    HERMES_RUNTIME_DIR=/opt/hermes-runtime/tools \
    HERMES_DISABLE_LAZY_INSTALLS=1

# `apt-get upgrade` pulls security fixes published after the pinned base digest (the CI image scan gates this).
# libatomic1: PM's node build links libatomic.so.1, which the slim base lacks (the CI smoke test checks every staged
# tool resolves its shared libraries).
RUN apt-get update && apt-get upgrade -y && apt-get install -y --no-install-recommends \
      bash \
      ca-certificates \
      curl \
      git \
      jq \
      libatomic1 \
      openssl \
      tini && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# The fixed SQLite takes precedence over Debian's libsqlite3.so.0 for every process (the interpreter's _sqlite3,
# Hermes, plugins). The build fails if the linked library still has the WAL-reset bug or lacks FTS5 trigram.
COPY --from=builder /opt/sqlite/lib /opt/sqlite/lib
RUN printf '/opt/sqlite/lib\n' > /etc/ld.so.conf.d/000-aitown-sqlite.conf && \
    ldconfig && \
    python3 -c "import sqlite3, sys; \
v = sqlite3.sqlite_version_info; \
sys.exit(f'linked SQLite {sqlite3.sqlite_version} still has the WAL-reset bug') if v < (3, 51, 3) else None; \
db = sqlite3.connect(':memory:'); \
db.execute(\"CREATE VIRTUAL TABLE docs USING fts5(content, tokenize='trigram')\"); \
db.execute(\"INSERT INTO docs VALUES ('hermes')\"); \
sys.exit('SQLite FTS5 trigram self-test failed') if db.execute(\"SELECT count(*) FROM docs WHERE docs MATCH 'erm'\").fetchone()[0] != 1 else None; \
db.close()"

# Hermes Agent + hash-locked dependencies built in the builder stage (no compilers or pip in the runtime path).
COPY --from=builder /opt/venv /opt/venv
COPY --from=builder /opt/hermes-agent /opt/hermes-agent
COPY --from=webapp_builder /opt/hermes-agent/apps/desktop/dist-webapp /opt/hermes-agent/apps/desktop/dist-webapp
COPY --from=builder /opt/hermes-runtime /opt/hermes-runtime
COPY --from=builder /opt/claude-code/claude /usr/local/bin/claude
ENV PATH="/opt/venv/bin:${PATH}"

# Image provenance marker (read by Hermes >= 1.0 outside HERMES_HOME and the checkout): this filesystem comes from an
# immutable image, so Hermes never tries to update or repair itself in place.
RUN mkdir -p /etc/hermes && \
    printf '{"schema":1,"deployment_kind":"image","manager":"docker","image":"aitown-hermes","version":"%s","revision":"%s"}\n' \
      "${HERMES_AGENT_VERSION#v}" "${HERMES_AGENT_COMMIT}" > /etc/hermes/image-provenance.json && \
    chmod 0444 /etc/hermes/image-provenance.json

RUN groupadd --gid 1000 aitown && \
    useradd --uid 1000 --gid 1000 --create-home --home-dir /home/aitown --shell /bin/bash aitown && \
    mkdir -p /var/lib/aitown/hermes-home/memory /var/lib/aitown/hermes-home/claude /workspaces && \
    chown -R 1000:1000 /var/lib/aitown /workspaces /home/aitown

COPY nodes/bright/images/hermes/entrypoint.sh /usr/local/bin/aitown-hermes-entrypoint
COPY nodes/bright/images/hermes/configure-runtime.py /usr/local/lib/aitown/configure-runtime.py
COPY nodes/bright/images/hermes/healthcheck.py /usr/local/lib/aitown/healthcheck.py
RUN chmod 0755 /usr/local/bin/aitown-hermes-entrypoint

COPY --chmod=0444 nodes/bright/images/hermes/run_trace.py /usr/local/lib/aitown/run_trace.py
COPY nodes/bright/images/hermes/model_control.py /usr/local/lib/aitown/model_control.py
COPY nodes/bright/images/hermes/dispatcher-runner.py /usr/local/lib/aitown/dispatcher-runner.py
RUN install -d -o 1000 -g 1000 -m 0700 /run/hermes-runner

USER 1000:1000
WORKDIR /workspaces

ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/aitown-hermes-entrypoint"]
CMD ["hermes", "gateway", "run"]

# Factory role isolation. Every dispatcher run gets its own profile home and gateway through
# aitown-hermes-role; the profiles, the sandbox plugin and the Claude subscription plugin are baked
# in read-only. The dispatcher runner can layer its own files independently.
USER root
COPY factory/profiles/ /opt/aitown/factory/profiles/
COPY --chmod=0444 factory/telegram/__init__.py factory/telegram/plugin.yaml /opt/hermes-agent/plugins/aitown-telegram/
COPY --chmod=0444 factory/coordinator/__init__.py factory/coordinator/plugin.yaml /opt/hermes-agent/plugins/aitown-coordinator/
COPY --chmod=0444 factory/coordinator/INSTRUCTIONS.md /opt/aitown/factory/coordinator/INSTRUCTIONS.md
RUN chmod 0755 /opt/hermes-agent/plugins/aitown-telegram /opt/hermes-agent/plugins/aitown-coordinator /opt/aitown/factory/coordinator && \
    cat /opt/aitown/factory/profiles/architect-lead/SOUL.md /opt/aitown/factory/coordinator/INSTRUCTIONS.md > /opt/aitown/factory/coordinator/SOUL.md && \
    chmod 0444 /opt/aitown/factory/coordinator/SOUL.md
COPY factory/sandbox/__init__.py factory/sandbox/image_digest.py factory/sandbox/github_read.py factory/sandbox/plugin.yaml \
     factory/schemas/github-read.tool.json /opt/hermes-agent/plugins/aitown-sandbox/
COPY --chmod=0555 nodes/bright/images/hermes/aitown-hermes-role.py /usr/local/bin/aitown-hermes-role
COPY nodes/bright/images/hermes/harden-factory-tools.py /tmp/harden-factory-tools.py
# renovate: datasource=git-refs depName=https://github.com/NousResearch/hermes-official-plugins version=main
ARG CLAUDE_SUBSCRIPTION_COMMIT=4ee5f2e99f354acd93753763439c268fa40af808
# The Claude Code binary above is pinned and verified, so its own updater stays off (the plugin
# honours the same switch). Files are read-only for the unprivileged user; directories keep the
# owner write bit because Hermes copies a provider plugin into the home and renames the copy.
ENV DISABLE_AUTOUPDATER=1
RUN --mount=type=tmpfs,target=/tmp/factory-plugins \
    git init /tmp/factory-plugins && \
    git -C /tmp/factory-plugins fetch --no-tags --depth 1 https://github.com/NousResearch/hermes-official-plugins.git "${CLAUDE_SUBSCRIPTION_COMMIT}" && \
    test "$(git -C /tmp/factory-plugins rev-parse FETCH_HEAD)" = "${CLAUDE_SUBSCRIPTION_COMMIT}" && \
    git -C /tmp/factory-plugins checkout --detach FETCH_HEAD && \
    install -d -m 0755 /opt/hermes-agent/plugins/model-providers/claude-subscription-directsdk-experimental && \
    install -m 0444 /tmp/factory-plugins/claude-subscription-directsdk/*.py \
      /tmp/factory-plugins/claude-subscription-directsdk/plugin.yaml \
      /tmp/factory-plugins/claude-subscription-directsdk/LICENSE \
      /opt/hermes-agent/plugins/model-providers/claude-subscription-directsdk-experimental/ && \
    rm /opt/hermes-agent/plugins/model-providers/claude-subscription-directsdk-experimental/conftest.py && \
    python3 /tmp/harden-factory-tools.py && rm /tmp/harden-factory-tools.py && \
    find /opt/aitown/factory/profiles /opt/hermes-agent/plugins/aitown-sandbox \
      /opt/hermes-agent/plugins/model-providers/claude-subscription-directsdk-experimental \
      -type d -exec chmod 0755 {} + -o -type f -exec chmod 0444 {} +
COPY nodes/bright/images/hermes/export-turn-failure.py /tmp/export-turn-failure.py
RUN python3 /tmp/export-turn-failure.py && rm /tmp/export-turn-failure.py
USER 1000:1000
