"""Hermes Agent and Hermes plugin pins stay current and reproducible.

The Hub runs the latest Hermes release and plugin refs, and Renovate proposes every new one. These checks keep the
pieces that a bump must move together in step: the Dockerfile release tag + commit, the hash-locked requirements
generated for that commit (`make hermes-lock`), and the `# renovate:` annotations that the regex managers in
renovate.json must actually match.
"""
from __future__ import annotations

import json
import re
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
DOCKERFILE = ROOT / "hub" / "images" / "hermes" / "Dockerfile"
REQUIREMENTS = ROOT / "hub" / "images" / "hermes" / "requirements.txt"
PLUGINS = ROOT / "factory" / "config" / "plugins.yaml"
RENOVATE = ROOT / "renovate.json"


def _arg(name: str) -> str:
    m = re.search(rf"^ARG {name}=(\S+)$", DOCKERFILE.read_text(encoding="utf-8"), re.MULTILINE)
    assert m, f"ARG {name} missing from {DOCKERFILE}"
    return m.group(1)


def _renovate_manager(pattern: str) -> dict:
    managers = [m for m in json.loads(RENOVATE.read_text(encoding="utf-8"))["customManagers"]
                if any(pattern in p.replace("\\", "") for p in m["managerFilePatterns"])]
    assert len(managers) == 1, f"expected one Renovate custom manager for {pattern}"
    return managers[0]


def _py_regex(js_regex: str) -> re.Pattern[str]:
    # Renovate named groups are (?<name>...); Python spells them (?P<name>...).
    return re.compile(js_regex.replace("(?<", "(?P<"))


def test_hermes_release_pinned_by_tag_and_commit():
    assert re.fullmatch(r"v\d+\.\d+\.\d+", _arg("HERMES_AGENT_VERSION"))
    assert re.fullmatch(r"[0-9a-f]{40}", _arg("HERMES_AGENT_COMMIT"))


def test_image_carries_hermes_identity_and_fixed_sqlite():
    text = DOCKERFILE.read_text(encoding="utf-8")
    # Without .git, Hermes >= 1.0 is "unknown" unless the build writes its install stamp, and `hermes profile install`
    # then refuses every factory profile (they declare hermes_requires).
    stamp = re.search(r"write_install_stamp\.py(?:[^\n]*\\\n)+[^\n]*", text)
    assert stamp, "the Hermes image must write install-stamp.json with upstream's write_install_stamp.py"
    for flag in ('--commit "${HERMES_AGENT_COMMIT}"', '--base-version "${HERMES_AGENT_VERSION#v}"',
                 "--distribution docker", "--update-mechanism external"):
        assert flag in stamp.group(0), flag
    # Hermes >= 1.0 publishes plugins through its package manager (PM): a Docker stamp must name the sealed PM runtime
    # and its store, staged before the stamp exists (a Docker stamp makes PM demand the sealed runtime).
    assert text.index("stage_manager_runtime") < text.index("write_install_stamp.py")
    assert "pmRuntime=" in text and "runtimeDir=" in text
    # PM expects these tools at runtime: an install without them reports "install out of sync" on every start.
    ensured = re.search(r"from pm import ensure; \[ensure\(name, explicit=True\) for name in \(([^)]*)\)\]", text)
    assert ensured, "the Hermes image must stage PM's required tools with pm.ensure(..., explicit=True)"
    staged = set(re.findall(r'"([a-z]+)"', ensured.group(1)))
    assert staged >= {"uv", "node", "ffmpeg", "ripgrep"}
    # npm and pnpm carry tar 7 advisories that no npm release fixes; this Hub never runs them, so they stay out of the
    # image, together with node's bundled npm/npx and the pip of PM's Python, and the changed trees get new PM digests.
    assert not staged & {"npm", "pnpm"}, staged
    for strip in ('shutil.rmtree(node / "lib/node_modules/npm")', '(node / rel).unlink()',
                  'shutil.rmtree(site / "pip")', 'pm.store.tree_digest(entry)'):
        assert strip in text, strip
    assert "COPY --from=builder /opt/hermes-runtime /opt/hermes-runtime" in text
    assert '"deployment_kind":"image"' in text and "/etc/hermes/image-provenance.json" in text
    # Debian's libsqlite3 has the WAL-reset bug; the build must fail if the linked SQLite is older than 3.51.3.
    assert "v < (3, 51, 3)" in text and "/etc/ld.so.conf.d/" in text


def test_webapp_enables_bundled_kanban_plugin_by_default():
    text = DOCKERFILE.read_text(encoding="utf-8")
    webapp_stage = "FROM builder AS webapp_builder"
    assert webapp_stage in text
    before_webapp = text.split(webapp_stage, 1)[0]
    assert "apps/desktop/src/plugins/kanban/plugin.tsx" in before_webapp
    assert r'pattern.subn(r"\1true", src, count=1)' in before_webapp
    assert "defaultEnabled:\\s*)false\\b" in before_webapp

    workflow = yaml.safe_load((ROOT / ".github" / "workflows" / "hub-images.yml").read_text(encoding="utf-8"))
    smoke = [s for s in workflow["jobs"]["build-scan"]["steps"] if s.get("if") == "matrix.image == 'hermes'"]
    assert len(smoke) == 1, "build-scan needs one hermes-only smoke step"
    assert "plugins/kanban/plugin.tsx" in smoke[0]["run"]
    assert "source_product_current" in smoke[0]["run"]


def test_runtime_stage_loads_pm_tools():
    # PM's node links libatomic.so.1, which the slim base lacks: without libatomic1 node exits 127 before it starts.
    runtime = DOCKERFILE.read_text(encoding="utf-8").rsplit("\nFROM ", 1)[1]
    assert re.search(r"^\s+libatomic1 \\$", runtime, re.MULTILINE), "the runtime stage must install libatomic1"
    # The image CI runs every staged tool and fails on any unresolved shared library, so the next missing one is caught.
    workflow = yaml.safe_load((ROOT / ".github" / "workflows" / "hub-images.yml").read_text(encoding="utf-8"))
    smoke = [s for s in workflow["jobs"]["build-scan"]["steps"] if s.get("if") == "matrix.image == 'hermes'"]
    assert len(smoke) == 1, "build-scan needs one hermes-only smoke step"
    for check in ("ldd", "unresolved shared libraries", "node-*/bin/node --version", "uv-*/uv --version", "claude --version"):
        assert check in smoke[0]["run"], check


# Extras Hermes >= 1.0 would install from PyPI on first use. Runtime Hermes has no PyPI route (ADR-0010) and lazy
# installs are disabled, so the ones the factory uses must be in the image lock: the `anthropic` provider, the Telegram
# platform, Firecrawl web search/reading (through the credential gateway, ADR-0011) and the Lead's remote MCP server.
REQUIRED_HERMES_EXTRAS = {"anthropic", "telegram", "firecrawl", "mcp"}


def test_requirements_lock_matches_pinned_hermes_commit():
    header = f"# hermes-agent {_arg('HERMES_AGENT_VERSION')} @ {_arg('HERMES_AGENT_COMMIT')}, extras: "
    lines = REQUIREMENTS.read_text(encoding="utf-8").splitlines()[:5]
    found = [line for line in lines if line.startswith(header)]
    assert found, (
        "hub/images/hermes/requirements.txt was not generated for the Hermes release pinned in the Dockerfile: "
        "run `make hermes-lock` and commit the result"
    )
    assert set(found[0][len(header):].split()) >= REQUIRED_HERMES_EXTRAS


def test_runtime_extras_are_locked_into_the_image():
    lock_script = (ROOT / "hub" / "images" / "hermes" / "lock.sh").read_text(encoding="utf-8")
    extras = re.search(r"^extras=\(([^)]*)\)$", lock_script, re.MULTILINE)
    assert extras and set(extras.group(1).split()) >= REQUIRED_HERMES_EXTRAS
    pinned = {m.group(1).lower() for m in re.finditer(r"^([A-Za-z0-9._-]+)==", REQUIREMENTS.read_text(encoding="utf-8"), re.M)}
    # The anchor packages PM checks before it would try a lazy install (pm/extras.py ANCHORS).
    assert {"anthropic", "python-telegram-bot", "firecrawl-py", "mcp"} <= pinned


def test_requirements_lock_hashes_every_package():
    text = REQUIREMENTS.read_text(encoding="utf-8")
    entries = re.split(r"\n(?=[A-Za-z0-9])", text.split("\n", 5)[5])
    pins = [e for e in entries if re.match(r"[A-Za-z0-9][A-Za-z0-9_.-]*(\[[^]]*\])?==", e)]
    assert len(pins) > 50
    unhashed = [e.split()[0] for e in pins if "--hash=sha256:" not in e]
    assert not unhashed, f"packages without --hash in the Hermes lock: {unhashed}"
    assert not re.search(r"^[^#\s].*(?:@ ?git\+|https?://)", text, re.MULTILINE), "direct URL/VCS requirement in the lock"


def test_renovate_tracks_hermes_release():
    manager = _renovate_manager("hub/images/hermes/Dockerfile")
    matches = [m for rx in manager["matchStrings"] for m in _py_regex(rx).finditer(DOCKERFILE.read_text(encoding="utf-8"))]
    assert len(matches) == 1
    m = matches[0].groupdict()
    # git-tags needs no GitHub token, but reports annotated-tag objects: Renovate moves the version only and
    # `make hermes-lock` moves the commit (test_requirements_lock_matches_pinned_hermes_commit keeps them together).
    assert m["datasource"] == "git-tags" and m["depName"] == "https://github.com/NousResearch/hermes-agent"
    assert m["currentValue"] == _arg("HERMES_AGENT_VERSION") and "currentDigest" not in m
    rules = [r for r in json.loads(RENOVATE.read_text(encoding="utf-8"))["packageRules"]
             if m["depName"] in r.get("matchDepNames", [])]
    assert rules and all(r.get("automerge") is False for r in rules)
    allowed = rules[0]["allowedVersions"].strip("/")
    assert re.match(allowed, "v1.0.0") and re.match(allowed, "v1.12.3")
    for noisy in ("v2026.9.24", "waived-rc.3-v1.0.0-1", "v1.0.0-canary.20261209"):
        assert not re.match(allowed, noisy), noisy


def test_renovate_tracks_every_external_plugin_ref():
    specs = yaml.safe_load(PLUGINS.read_text(encoding="utf-8"))["plugins"]
    external = {name: s for name, s in specs.items() if not str(s.get("source", "")).startswith("local:")}
    manager = _renovate_manager("factory/config/plugins")
    regexes = {_py_regex(rx).pattern.split("datasource=(?P<datasource>", 1)[1].split(")", 1)[0]: _py_regex(rx)
               for rx in manager["matchStrings"]}
    assert set(regexes) == {"git-refs", "git-tags"}
    text = PLUGINS.read_text(encoding="utf-8")
    for name, s in external.items():
        block = re.search(rf"^  {re.escape(name)}:\n((?:    .*\n)+)", text, re.MULTILINE)
        assert block, name
        annotation = re.search(r"# renovate: datasource=(\S+) depName=(\S+) version=(\S+)\n\s*ref: (\S+)(.*)", block.group(1))
        assert annotation, f"plugin {name}: add a `# renovate:` line directly above its ref"
        datasource, _dep, version, ref, rest = annotation.groups()
        assert ref == s["ref"], name
        m = regexes[datasource].search(block.group(1))
        assert m and m["currentValue"] == version, f"plugin {name}: Renovate's {datasource} regex does not match"
        if datasource == "git-refs":
            assert m["currentDigest"] == ref, name
        else:
            # Renovate bumps the tag only; `make plugins-pin` re-pins the ref and this marker to the same release.
            assert re.fullmatch(r"v\d+\.\d+\.\d+", version), name
            assert rest.strip() == f"# pinned: {version}", (
                f"plugin {name}: ref is pinned for {rest.strip() or 'no release'}, not {version}: run `make plugins-pin`")
    rules = [r for r in json.loads(RENOVATE.read_text(encoding="utf-8"))["packageRules"]
             if "factory/config/plugins.yaml" in r.get("matchFileNames", [])]
    assert rules and all(r.get("automerge") is False for r in rules), "plugin bumps must stay human-reviewed"


def test_plugin_pin_script_matches_renovate_annotations():
    import importlib.util

    spec = importlib.util.spec_from_file_location("pin_plugins", ROOT / "factory" / "scripts" / "pin_plugins.py")
    assert spec and spec.loader
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    text = PLUGINS.read_text(encoding="utf-8")
    tagged = [m["version"] for m in mod.ANNOTATED.finditer(text)]
    assert tagged and len(tagged) == text.count("datasource=git-tags ")


def _matches(manager: dict, path: str) -> list[dict]:
    text = (ROOT / path).read_text(encoding="utf-8")
    assert any(re.search(p.strip("/"), path) for p in manager["managerFilePatterns"]), path
    return [m.groupdict() for rx in manager["matchStrings"] for m in _py_regex(rx).finditer(text)]


def test_renovate_scans_daily_and_raises_security_updates():
    config = json.loads(RENOVATE.read_text(encoding="utf-8"))
    assert config["osvVulnerabilityAlerts"] is True
    assert config["vulnerabilityAlerts"]["enabled"] is True
    assert config["schedule"] == ["before 6am every day"]
    assert "schedule:weekly" not in config["extends"]
    patterns = " ".join(p for key in ("docker-compose", "github-actions", "woodpecker")
                        for p in config[key]["managerFilePatterns"]).replace("\\", "")
    for expected in ("compose.e2e", "templates/pipelines/github", "factory/plugin/pipeline_templates"):
        assert expected in patterns, expected


def test_renovate_tracks_spoke_renovate_image():
    path = "spoke/clusters/main/platform/renovate.yaml"
    matches = _matches(_renovate_manager("spoke/clusters/main/platform/renovate"), path)
    assert len(matches) == 1
    assert matches[0]["depName"] == "ghcr.io/renovatebot/renovate" and matches[0]["datasource"] == "docker"
    assert f"{matches[0]['currentValue']}@{matches[0]['currentDigest']}" in (ROOT / path).read_text(encoding="utf-8")


def test_renovate_tracks_pipeline_template_images():
    github = _matches(_renovate_manager("templates/pipelines/github"), "templates/pipelines/github/security.yml")
    text = (ROOT / "templates/pipelines/github/security.yml").read_text(encoding="utf-8")
    assert github and len(github) == len(re.findall(r"^\s+[A-Z0-9_]+_IMAGE:", text, re.MULTILINE))
    path = "templates/pipelines/woodpecker/catalog.yaml"
    catalog = _matches(_renovate_manager("templates/pipelines/woodpecker/catalog"), path)
    assert catalog and len(catalog) == len(re.findall(r"^\s+image:", (ROOT / path).read_text(encoding="utf-8"), re.MULTILINE))


def test_renovate_artifact_annotation_format():
    manager = _renovate_manager("security/artifacts")
    sample = '  # renovate: datasource=github-releases depName=jdx/mise\n    version: "2026.12.19"\n'
    matches = [m.groupdict() for rx in manager["matchStrings"] for m in _py_regex(rx).finditer(sample)]
    assert matches == [{"datasource": "github-releases", "depName": "jdx/mise", "currentValue": "2026.12.19"}]

    real = _matches(manager, "security/artifacts.lock.yaml")
    deps = [m["depName"] for m in real]
    expected = [
        "k3s-io/k3s",
        "jdx/mise",
        "argoproj/argo-cd",
        "cli/cli",
        "sigstore/cosign",
        "gitleaks/gitleaks",
        "restic/restic",
        "can1357/oh-my-pi",
        "herdrdev/herdr",
    ]
    assert deps == expected, f"unexpected annotated artifacts: {deps}"
    assert all(m["datasource"] == "github-releases" and m["currentValue"] for m in real)
