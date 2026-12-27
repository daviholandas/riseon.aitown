#!/usr/bin/env python3
"""Install, update and verify the AI Town factory Hermes profiles.

Source of truth: this repository
  profiles/<name>/          native Hermes profile distributions
  factory/profiles.yaml     per-profile governance mode (config replace|merge, ...)
  factory/config-policy/    config overlays for merge-mode profiles
  factory/plugins.yaml      plugins per profile, pinned by 40-char SHA
  factory/home.yaml         root home (dispatcher) policy

Only the public Hermes CLI is used (`profile install`, `plugins install --ref`,
`config set`); no Hermes internals.

    install_profiles.py apply [--profiles a,b] [--adopt NAME]
    install_profiles.py check [--profiles a,b]
    install_profiles.py paths              # JSON for the infra repo (protect / ReadOnlyPaths)

`apply` is idempotent: it only installs, writes or restarts what drifted and
prints one `CHANGED ...` line per change (Ansible keys `changed_when` on it).
A profile that exists but was not installed from a distribution is refused
unless named in --adopt, so a hand-built live profile is never overwritten by
accident. Credentials (auth.json, .env), memories and sessions are never
touched: Hermes hard-excludes them from distribution installs.
"""
from __future__ import annotations

import argparse
from contextlib import contextmanager
import copy
import hashlib
import io
import json
import os
import pwd
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

import yaml

REPO = Path(__file__).resolve().parent.parent
PROFILES_DIR = REPO / "profiles"
FACTORY = REPO / "config"
DEFAULT_TOOLCHAINS_DIR = Path("/toolchains")
IDENTITY_FILES = ["SOUL.md", "profile.yaml"]
# Keys Hermes itself maintains inside a config.yaml; never treated as drift.
HERMES_OWNED_KEYS = {"_config_version", "_left_core_installed"}
# Optional hermes-agent extras baked into /opt/venv (hub/images/hermes/lock.sh).
# When Hermes PM creates an install venv in hermes-home/installs/, activate_dependencies()
# replaces /opt/venv on sys.path with that PM venv, so apply must explicitly sync these extras.
REQUIRED_PM_EXTRAS: tuple[str, ...] = ("anthropic", "telegram", "firecrawl", "mcp")


# ---------------------------------------------------------------- helpers

def load_yaml(path: Path):
    with path.open(encoding="utf-8") as fh:
        return yaml.safe_load(fh)


def registry() -> dict:
    return load_yaml(FACTORY / "profiles.yaml")["profiles"]


def execution_config() -> dict:
    cfg = load_yaml(FACTORY / "execution.yaml") or {}
    if not isinstance(cfg, dict):
        raise ValueError("invalid config/execution.yaml: expected mapping")
    mode = cfg.get("sandbox_mode")
    if mode != "docker-gvisor":
        raise ValueError(f"invalid sandbox_mode in config/execution.yaml: {mode!r} (only 'docker-gvisor' is supported)")
    if "toolchains_hostpath" in cfg:
        raise ValueError(
            "toolchains_hostpath is forbidden in config/execution.yaml"
        )
    if "k8s" in cfg:
        raise ValueError("k8s sandbox backend is retired in config/execution.yaml; use Hub docker-gvisor containers")
    docker_gvisor = cfg.get("docker_gvisor")
    if docker_gvisor is not None and not isinstance(docker_gvisor, dict):
        raise ValueError(f"invalid docker_gvisor section in config/execution.yaml: {docker_gvisor!r}")
    return cfg


def effective_sandbox_mode() -> str:
    """Resolve sandbox_mode from the canonical execution configuration."""
    return str(execution_config()["sandbox_mode"])


def retired_profiles() -> list[str]:
    data = load_yaml(FACTORY / "profiles.yaml")
    names = data["retired_profiles"]
    if (not isinstance(names, list) or len(names) != len(set(names))
            or any(not isinstance(n, str) or not re.fullmatch(r"[a-z0-9]+(?:-[a-z0-9]+)*", n)
                   or n == "default" or n in data["profiles"] for n in names)):
        raise ValueError("invalid retired profile list")
    return names


def remove_retired_profiles(h: "Hermes") -> list[str]:
    changes = []
    for name in retired_profiles():
        path = h.profile_dir(name)
        if path.is_symlink():
            raise RuntimeError(f"{name}: refusing to delete symlinked profile")
        if path.exists():
            if not path.is_dir():
                raise RuntimeError(f"{name}: retired profile is not a directory")
            try:
                h.run("profile", "delete", name, "--yes")
            except HermesCommandError as exc:
                pending = (f"Error: Profile '{name}' was deleted, but its session/routing "
                           f"identity settlement is still pending — run: hermes profile purge-identity {name}")
                if pending not in (exc.stdout + "\n" + exc.stderr).splitlines() or path.exists() or path.is_symlink():
                    raise
                h.run("profile", "purge-identity", name)
            if path.exists() or path.is_symlink():
                raise RuntimeError(f"{name}: profile deletion did not remove directory")
            changes.append(f"{name}: retired profile deleted")
        else:
            # A previous delete may have removed the directory before settlement.
            h.run("profile", "purge-identity", name)
    return changes

def is_subset(expected, actual) -> bool:
    """Every key/value of `expected` is present in `actual` (lists compared whole)."""
    if isinstance(expected, dict):
        return isinstance(actual, dict) and all(k in actual and is_subset(v, actual[k]) for k, v in expected.items())
    return expected == actual


def plain(value):
    """ruamel/PyYAML structures -> plain dict/list/scalars, for comparisons."""
    if isinstance(value, dict):
        return {str(k): plain(v) for k, v in value.items()}
    if isinstance(value, list):
        return [plain(v) for v in value]
    return value


def _walk(data: dict, dotted: str, create: bool):
    *parents, leaf = dotted.split(".")
    node = data
    for key in parents:
        if not isinstance(node.get(key), dict):
            if not create:
                return None, leaf
            node[key] = {}
        node = node[key]
    return node, leaf


# ---------------------------------------------------------------- config policy

def apply_policy(data: dict, policy: dict) -> dict:
    """Return a copy of `data` with the merge-mode policy overlay applied."""
    out = copy.deepcopy(data) if data else {}

    def enforce(target: dict, src: dict):
        for key, value in src.items():
            if isinstance(value, dict):
                if not isinstance(target.get(key), dict):
                    target[key] = {}
                enforce(target[key], value)
            else:
                target[key] = copy.deepcopy(value)

    def defaults(target: dict, src: dict):
        for key, value in src.items():
            if key not in target:
                target[key] = copy.deepcopy(value)
            elif isinstance(value, dict) and isinstance(target[key], dict):
                defaults(target[key], value)

    enforce(out, policy.get("enforce", {}))
    for dotted, items in policy.get("union", {}).items():
        node, leaf = _walk(out, dotted, create=True)
        current = node.get(leaf)
        if isinstance(current, str):
            current = [current]
        if not isinstance(current, list):
            current = []
        for item in items:
            if item not in current:
                current.append(item)
        node[leaf] = current
    defaults(out, policy.get("defaults", {}))
    for dotted, values in policy.get("remove_values", {}).items():
        node, leaf = _walk(out, dotted, create=False)
        if node is not None and leaf in node and ("*" in values or node[leaf] in values):
            del node[leaf]
    for dotted, values in policy.get("remove_from_list", {}).items():
        node, leaf = _walk(out, dotted, create=False)
        if node is not None and isinstance(node.get(leaf), list):
            node[leaf] = [item for item in node[leaf] if item not in values]
    if policy.get("disable_unpinned_npx_mcp"):
        for server in (out.get("mcp_servers") or {}).values():
            args = server.get("args") if isinstance(server, dict) else None
            if isinstance(args, list) and server.get("command") == "npx" and "-y" in args:
                server["enabled"] = False
    return out


def read_config(path: Path):
    """(ruamel round-trip data or None, plain dict)."""
    if not path.is_file():
        return None, {}
    text = path.read_text(encoding="utf-8")
    try:
        from ruamel.yaml import YAML

        rt = YAML()
        rt.preserve_quotes = True
        data = rt.load(text) or {}
    except ImportError:
        data = yaml.safe_load(text) or {}
    return data, plain(data)


def dump_config(path: Path, data) -> None:
    try:
        from ruamel.yaml import YAML

        rt = YAML()
        rt.preserve_quotes = True
        buf = io.StringIO()
        rt.dump(data, buf)
        text = buf.getvalue()
    except ImportError:
        text = yaml.safe_dump(plain(data), sort_keys=False, allow_unicode=True)
    path.write_text(text, encoding="utf-8")
    os.chmod(path, 0o600)


def desired_config(name: str, live_plain: dict, home: Path | None = None) -> dict:
    spec = registry()[name]
    if spec["config"] == "replace":
        cfg = copy.deepcopy(load_yaml(PROFILES_DIR / name / "config.yaml"))
        if name == "engineer":
            mode = effective_sandbox_mode()
            if mode != "docker-gvisor":
                raise ValueError(f"unsupported sandbox_mode {mode!r}: only 'docker-gvisor' is supported")
            terminal = cfg.setdefault("terminal", {})
            plugins = cfg.setdefault("plugins", {})
            enabled = list(plugins.get("enabled") or [])
            disabled = list(plugins.get("disabled") or [])
            terminal["backend"] = "aitown-sandbox"
            terminal["cwd"] = "/workspaces"
            if "aitown-sandbox" not in enabled:
                enabled.append("aitown-sandbox")
            disabled = [p for p in disabled if p != "aitown-sandbox"]
            plugins["enabled"] = enabled
            plugins["disabled"] = disabled
        live_enabled = list(((live_plain or {}).get("plugins") or {}).get("enabled") or [])
        if "tokeneconomizer" in live_enabled:
            plugins = cfg.setdefault("plugins", {})
            enabled = list(plugins.get("enabled") or [])
            if "tokeneconomizer" not in enabled:
                enabled.append("tokeneconomizer")
            plugins["enabled"] = enabled
        return cfg
    return apply_policy(live_plain, load_yaml(REPO / spec["policy"]))


def config_drift(name: str, cfg_path: Path, home: Path | None = None) -> bool:
    _, live = read_config(cfg_path)
    want = plain(desired_config(name, live, home=home))
    strip = lambda d: {k: v for k, v in d.items() if k not in HERMES_OWNED_KEYS}
    return strip(live) != strip(want)


# ---------------------------------------------------------------- Hermes CLI

class HermesCommandError(RuntimeError):
    def __init__(self, cmd: list[str], returncode: int, stdout: str, stderr: str):
        self.stdout = stdout
        self.stderr = stderr
        tail = (stdout + stderr).strip().splitlines()[-15:]
        super().__init__(f"{' '.join(cmd)} -> exit {returncode}\n" + "\n".join(tail))


class Hermes:
    def __init__(self, binary: str, home: Path):
        self.binary = binary
        self.env = dict(
            os.environ,
            HERMES_HOME=str(home),
            HERMES_HOME_MODE="0750",
            HERMES_DISABLE_LAZY_INSTALLS="1",
        )
        self.home = home

    def run(self, *args: str, timeout: int = 600) -> str:
        cmd = [self.binary, *args]
        proc = subprocess.run(cmd, env=self.env, capture_output=True, text=True, timeout=timeout)
        if proc.returncode != 0:
            raise HermesCommandError(cmd, proc.returncode, proc.stdout, proc.stderr)
        return proc.stdout

    def profile_dir(self, name: str) -> Path:
        return self.home if name == "default" else self.home / "profiles" / name


# ---------------------------------------------------------------- profile files

def shipped_skill_dirs(name: str) -> list[str]:
    base = PROFILES_DIR / name / "skills"
    return sorted(p.name for p in base.iterdir() if p.is_dir()) if base.is_dir() else []


def skill_files(root: Path, only: list[str] | None = None) -> dict[str, bytes]:
    base = root / "skills"
    if not base.is_dir():
        return {}
    files = {}
    for top in only if only is not None else [p.name for p in base.iterdir() if p.is_dir()]:
        for p in (base / top).rglob("*"):
            if p.is_file():
                files[str(p.relative_to(base))] = p.read_bytes()
    return files


def files_drift(h: Hermes, name: str) -> list[str]:
    src, dst = PROFILES_DIR / name, h.profile_dir(name)
    if not dst.is_dir():
        return [f"{name}: profile missing"]
    drift = []
    for rel in IDENTITY_FILES:
        if not (dst / rel).is_file() or (src / rel).read_bytes() != (dst / rel).read_bytes():
            drift.append(f"{name}: {rel} differs")
    # Hermes rewrites distribution.yaml on install (normalised + source/installed_at).
    want = load_yaml(src / "distribution.yaml")
    have = load_yaml(dst / "distribution.yaml") if (dst / "distribution.yaml").is_file() else {}
    if (want["name"], want["version"]) != ((have or {}).get("name"), (have or {}).get("version")):
        drift.append(f"{name}: not installed from distribution {want['name']}@{want['version']}")
    installed = skill_files(dst, shipped_skill_dirs(name))
    for rel, data in skill_files(src).items():
        if installed.get(rel) != data:
            drift.append(f"{name}: skills/{rel} differs")
    for skill in registry()[name].get("remove_skills", []):
        if (dst / "skills" / skill).exists():
            drift.append(f"{name}: legacy skill {skill} present")
    return drift


def stage_tree(src: Path, *, exclude: tuple[str, ...] = ()) -> Path:
    """Copy `src` to a private temp dir with plain 0755/0644 modes (see stage_source)."""
    stage_root = Path(tempfile.mkdtemp(prefix="riseon-stage-", dir="/tmp" if os.access("/tmp", os.W_OK) else None))
    stage = stage_root / src.name
    stage.mkdir(mode=0o755)
    for path in sorted(src.rglob("*")):
        rel = path.relative_to(src)
        if "__pycache__" in rel.parts or any(part in exclude for part in rel.parts):
            continue
        target = stage / rel
        if path.is_dir():
            target.mkdir(parents=True, exist_ok=True)
            os.chmod(target, 0o755)
        elif path.is_file():
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(path, target)
            os.chmod(target, 0o644)
    return stage


def stage_source(name: str) -> Path:
    """Copy a profile distribution into a private temp dir with plain modes.

    `hermes profile install` copies with shutil.copytree/copystat. When the
    checkout lives in a setgid directory and the caller runs under systemd
    `RestrictSUIDSGID=yes` (hermes-gateway, hermes-dashboard), copystat's chmod
    with S_ISGID is denied (EPERM). Staging with fresh 0755/0644 modes avoids it.
    """
    src = PROFILES_DIR / name
    stage_root = Path(tempfile.mkdtemp(prefix="riseon-dist-", dir="/tmp" if os.access("/tmp", os.W_OK) else None))
    stage = stage_root / name
    for path in sorted(src.rglob("*")):
        target = stage / path.relative_to(src)
        if path.is_dir():
            target.mkdir(parents=True, exist_ok=True)
            os.chmod(target, 0o755)
        elif path.is_file():
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(path, target)
            os.chmod(target, 0o644)
    os.chmod(stage, 0o755)
    return stage


# ---------------------------------------------------------------- apply

def sync_managed_dotnet_root() -> list[str]:
    """Converge an existing managed toolchain as the sandbox service account."""
    tc = Path(os.environ.get("RISEON_TOOLCHAINS_DIR") or DEFAULT_TOOLCHAINS_DIR).expanduser()
    if not tc.is_dir():
        return []

    # The checkout is root-owned and the installer may run outside the repo.
    # -B prevents bytecode writes in that checkout.
    code = (
        "import json, sys; from pathlib import Path; "
        "sys.path.insert(0, sys.argv[1]); "
        "from plugin.project_contract import sync_dotnet_multiversion_root; "
        "print(json.dumps(sync_dotnet_multiversion_root(Path(sys.argv[2]))))"
    )
    command = [sys.executable, "-B", "-c", code, str(REPO), str(tc)]
    if os.geteuid() != pwd.getpwnam("aitown-agent").pw_uid:
        command = ["sudo", "-u", "aitown-agent", "--", *command]
    try:
        result = subprocess.run(command, check=True, capture_output=True, text=True)
    except subprocess.CalledProcessError as exc:
        raise RuntimeError(f"managed .NET toolchain convergence failed: {exc.stderr.strip()}") from exc
    return ["managed .NET toolchain converged"] if json.loads(result.stdout)["changed"] else []


def converge_profile_config(h: Hermes, name: str) -> list[str]:
    spec = registry()[name]
    cfg_path = h.profile_dir(name) / "config.yaml"
    if not config_drift(name, cfg_path, home=h.home):
        return []
    if spec["config"] == "replace":
        _, live_plain = read_config(cfg_path)
        dump_config(cfg_path, desired_config(name, live_plain, home=h.home))
    else:
        live, live_plain = read_config(cfg_path)
        new = apply_policy(live if live is not None else {}, load_yaml(REPO / spec["policy"]))
        dump_config(cfg_path, new)
    return [f"{name}: config.yaml converged ({spec['config']})"]


def tighten_profile_home_mode(dst: Path, name: str) -> list[str]:
    """Strip group/other write and special bits from a profile home dir and normalize runtime subdirs."""
    if not dst.is_dir():
        return []
    changes: list[str] = []
    mode = dst.stat().st_mode & 0o7777
    if mode & 0o6022:
        tightened = mode & ~0o6022
        os.chmod(dst, tightened)
        changes.append(f"{name}: profile home mode tightened ({mode:04o} -> {tightened:04o})")
    uid = os.getuid()
    mutable_subdirs = (
        "sessions", "cache", "logs", "runtime", "sandboxes",
        "workspace", "home", "backups", "memories", "plans", "state-snapshots",
    )
    for sub in mutable_subdirs:
        root = dst / sub
        if not root.is_dir() or root.is_symlink():
            continue
        for cur_root, dirs, files in os.walk(root, followlinks=False):
            cur_p = Path(cur_root)
            try:
                st = cur_p.lstat()
                if st.st_uid == uid and (st.st_mode & 0o6000):
                    os.chmod(cur_p, (st.st_mode & 0o7777) & ~0o6000)
            except OSError:
                pass
            for fname in files:
                fp = cur_p / fname
                try:
                    fst = fp.lstat()
                    if fst.st_uid == uid and not os.path.islink(fp) and (fst.st_mode & 0o600) != 0o600:
                        os.chmod(fp, (fst.st_mode & 0o7777) | 0o600)
                except OSError:
                    pass
    return changes


def normalize_shared_permissions(
    home: Path,
    workspaces_root: Path | None = None,
    toolchains_root: Path | None = None,
) -> list[str]:
    """Strip setuid/setgid and ensure shared rw permissions on workspaces, toolchains, and kanban."""
    changes: list[str] = []
    uid = os.getuid()
    ws_root = workspaces_root or Path(os.environ.get("HERMES_KANBAN_WORKSPACES_ROOT", "/var/lib/aitown-agent/workspaces"))
    tc_root = toolchains_root or Path(os.environ.get("RISEON_TOOLCHAINS_DIR", "/var/lib/aitown-agent/toolchains"))

    if tc_root.is_dir():
        for sub in ("cache", "dotnet-home", "nuget-packages", "npm-cache", "uv-cache", "shims", "xdg-cache", "xdg-config", "xdg-state", "installs"):
            sub_dir = tc_root / sub
            try:
                sub_dir.mkdir(parents=True, exist_ok=True)
                os.chmod(sub_dir, 0o770)
            except OSError:
                pass

    targets: list[tuple[str, Path, bool]] = [
        ("workspaces", ws_root, True),
        ("toolchains", tc_root, True),
        ("kanban", home / "kanban", False),
    ]
    for label, root, group_writable in targets:
        if not root.is_dir() or root.is_symlink():
            continue
        fixed = 0
        for cur_root, _dirs, files in os.walk(root, followlinks=False):
            cur_p = Path(cur_root)
            try:
                st = cur_p.lstat()
                if st.st_uid == uid:
                    m = st.st_mode & 0o7777
                    want = ((m & ~0o6000) | (0o770 if group_writable else 0o750)) & ~0o007
                    if m != want:
                        os.chmod(cur_p, want)
                        fixed += 1
            except OSError:
                pass
            for fname in files:
                fp = cur_p / fname
                if fname.endswith(("-wal", "-shm", "-journal")):
                    continue
                try:
                    fst = fp.lstat()
                    if fst.st_uid == uid and not os.path.islink(fp):
                        fm = fst.st_mode & 0o7777
                        add_bits = 0o660 if group_writable else 0o600
                        want_f = ((fm & ~0o6000) | add_bits) & ~0o007
                        if fm != want_f:
                            os.chmod(fp, want_f)
                            fixed += 1
                except OSError:
                    pass
        if fixed:
            changes.append(f"{label}: normalized permissions on {fixed} item(s)")
    return changes


def apply_profile(h: Hermes, name: str, adopt: set[str]) -> list[str]:
    spec = registry()[name]
    dst = h.profile_dir(name)
    changes: list[str] = []
    managed = (dst / "distribution.yaml").is_file()
    if dst.is_dir() and not managed and name not in adopt:
        raise RuntimeError(f"{name}: exists and is not distribution-managed; pass --adopt {name} to take it over")

    cfg_path = dst / "config.yaml"
    if files_drift(h, name):
        # `install --force` overwrites config.yaml: keep the live one for merge mode.
        saved = cfg_path.read_bytes() if spec["config"] == "merge" and cfg_path.is_file() else None
        stage = stage_source(name)
        try:
            h.run("profile", "install", str(stage), "--yes", *(["--force"] if dst.is_dir() else []))
        finally:
            shutil.rmtree(stage.parent, ignore_errors=True)
        if saved is not None:
            cfg_path.write_bytes(saved)
            os.chmod(cfg_path, 0o600)
        changes.append(f"{name}: distribution installed")

    changes += tighten_profile_home_mode(dst, name)

    for skill in spec.get("remove_skills", []):
        target = dst / "skills" / skill
        if target.exists():
            shutil.rmtree(target)
            changes.append(f"{name}: legacy skill {skill} removed")

    changes += converge_profile_config(h, name)
    return changes


def plugin_specs() -> dict:
    return load_yaml(FACTORY / "plugins.yaml")["plugins"]


def retired_plugins() -> list[str]:
    """Return retired plugin names declared in factory/plugins.yaml."""
    data = load_yaml(FACTORY / "plugins.yaml") or {}
    names = data.get("retired_plugins") or []
    active = set(data.get("plugins") or {})
    if (
        not isinstance(names, list)
        or len(names) != len(set(names))
        or any(
            not isinstance(n, str)
            or not re.fullmatch(r"[a-z0-9]+(?:-[a-z0-9]+)*", n)
            or n in active
            for n in names
        )
    ):
        raise ValueError("invalid retired plugin list")
    return names


def _retired_plugin_cache_markers(pdir: Path, plugin: str) -> list[Path]:
    """Return stale default/left-core installer cache markers for a retired plugin."""
    cache_dir = pdir / "cache"
    return [
        cache_dir / f"default-plugins.placed-{plugin}",
        cache_dir / f"default-plugins.installing-{plugin}",
        cache_dir / f"left-core-default-{plugin}.failed",
    ]


def remove_retired_plugins(h: Hermes, names: list[str]) -> list[str]:
    """Remove retired plugin trees, install metadata, cache markers, and config entries across default and managed profiles."""
    retired = retired_plugins()
    if not retired:
        return []
    changes: list[str] = []
    targets = list(dict.fromkeys(["default", *names]))
    for p in targets:
        pdir = h.profile_dir(p)
        plugins_dir = pdir / "plugins"
        meta_path = plugins_dir / ".install-metadata.json"
        meta: dict | None = None
        meta_changed = False
        if meta_path.is_file():
            try:
                loaded_meta = json.loads(meta_path.read_text(encoding="utf-8"))
                if isinstance(loaded_meta, dict):
                    meta = loaded_meta
            except (OSError, ValueError):
                meta = None

        cfg_path = pdir / "config.yaml"
        rt_data, _ = read_config(cfg_path)
        cfg_changed = False

        for plugin in retired:
            plugin_path = plugins_dir / plugin
            if plugin_path.is_symlink() or plugin_path.is_file():
                plugin_path.unlink()
                changes.append(f"{p}: retired plugin {plugin} removed")
            elif plugin_path.is_dir():
                shutil.rmtree(plugin_path)
                changes.append(f"{p}: retired plugin {plugin} removed")

            for marker in _retired_plugin_cache_markers(pdir, plugin):
                if marker.is_symlink() or marker.exists():
                    marker.unlink()
                    changes.append(f"{p}: retired plugin {plugin} marker {marker.name} removed")

            if meta is not None and plugin in meta:
                del meta[plugin]
                meta_changed = True
                changes.append(f"{p}: retired plugin {plugin} metadata removed")

            if isinstance(rt_data, dict):
                plugins_cfg = rt_data.get("plugins")
                if isinstance(plugins_cfg, dict):
                    removed_cfg = False
                    for list_key in ("enabled", "disabled"):
                        entries = plugins_cfg.get(list_key)
                        if isinstance(entries, list) and plugin in entries:
                            plugins_cfg[list_key] = [item for item in entries if item != plugin]
                            removed_cfg = True
                            cfg_changed = True
                    if removed_cfg:
                        changes.append(f"{p}: retired plugin {plugin} removed from config.yaml")
                default_installed = rt_data.get("_default_plugins_installed")
                if isinstance(default_installed, list) and plugin in default_installed:
                    rt_data["_default_plugins_installed"] = [item for item in default_installed if item != plugin]
                    cfg_changed = True
                    changes.append(f"{p}: retired plugin {plugin} removed from _default_plugins_installed")

        if meta_changed and meta is not None:
            meta_path.write_text(json.dumps(meta, indent=2) + "\n", encoding="utf-8")
        if cfg_changed and rt_data is not None:
            dump_config(cfg_path, rt_data)
    return changes


def unlisted_pinned_plugins(h: Hermes, profile: str) -> list[str]:
    """Pinned factory plugins installed in a managed profile that plugins.yaml does not list for it.

    Only factory-pinned plugins are considered (never operator plugins), and only managed profiles, so a plugin
    narrowed to fewer profiles (e.g. Lead-only memory, ADR-0009) is withdrawn from the others on the next sync.
    """
    if profile == "default":
        return []
    plugins_dir = h.profile_dir(profile) / "plugins"
    return [
        plugin for plugin, spec in plugin_specs().items()
        if profile not in spec["profiles"] and ((plugins_dir / plugin).is_symlink() or (plugins_dir / plugin).exists())
    ]


def remove_unlisted_plugins(h: Hermes, names: list[str]) -> list[str]:
    """Remove pinned plugins from managed profiles that plugins.yaml no longer lists them for."""
    changes: list[str] = []
    for p in names:
        stale = unlisted_pinned_plugins(h, p)
        if not stale:
            continue
        pdir = h.profile_dir(p)
        meta_path = pdir / "plugins" / ".install-metadata.json"
        meta: dict | None = None
        if meta_path.is_file():
            try:
                loaded = json.loads(meta_path.read_text(encoding="utf-8"))
                meta = loaded if isinstance(loaded, dict) else None
            except (OSError, ValueError):
                meta = None
        cfg_path = pdir / "config.yaml"
        rt_data, _ = read_config(cfg_path)
        meta_changed = cfg_changed = False
        for plugin in stale:
            plugin_path = pdir / "plugins" / plugin
            if plugin_path.is_symlink() or plugin_path.is_file():
                plugin_path.unlink()
            else:
                shutil.rmtree(plugin_path)
            changes.append(f"{p}: plugin {plugin} removed (not listed for this profile)")
            if meta is not None and plugin in meta:
                del meta[plugin]
                meta_changed = True
            plugins_cfg = rt_data.get("plugins") if isinstance(rt_data, dict) else None
            if isinstance(plugins_cfg, dict):
                for list_key in ("enabled", "disabled"):
                    entries = plugins_cfg.get(list_key)
                    if isinstance(entries, list) and plugin in entries:
                        plugins_cfg[list_key] = [item for item in entries if item != plugin]
                        cfg_changed = True
        if meta_changed and meta is not None:
            meta_path.write_text(json.dumps(meta, indent=2) + "\n", encoding="utf-8")
        if cfg_changed and rt_data is not None:
            dump_config(cfg_path, rt_data)
    return changes


LOCAL_PREFIX = "local:"
DESKTOP_PLUGIN_PACKAGE_MARKER = ".hermes-package.json"
RETIRED_DESKTOP_PLUGINS: tuple[str, ...] = ("riseon-governance",)


def tree_digest(root: Path, *, exclude: tuple[str, ...] = ()) -> str | None:
    """sha256 over relative paths + bytes (ignores __pycache__ and excluded dirs)."""
    if not root.is_dir():
        return None
    h = hashlib.sha256()
    for p in sorted(root.rglob("*")):
        if not p.is_file():
            continue
        rel = p.relative_to(root)
        if "__pycache__" in rel.parts or any(part in exclude for part in rel.parts):
            continue
        h.update(str(rel).encode() + b"\0" + p.read_bytes() + b"\0")
    return h.hexdigest()


def _local_plugin_desktop_bundle(spec: dict) -> Path | None:
    """Return the desktop `plugin.js` path for a local plugin that ships one."""
    source = str(spec.get("source", ""))
    if not source.startswith(LOCAL_PREFIX):
        return None
    candidate = REPO / source[len(LOCAL_PREFIX):] / "desktop" / "plugin.js"
    return candidate if candidate.is_file() else None


def _local_plugin_exclude(spec: dict) -> tuple[str, ...]:
    """Subtrees omitted from profile `plugins/` dirs when installed standalone under `desktop-plugins/`."""
    return ("desktop",) if _local_plugin_desktop_bundle(spec) is not None else ()


def plugin_want(spec: dict) -> str:
    if spec["source"].startswith(LOCAL_PREFIX):
        return tree_digest(REPO / spec["source"][len(LOCAL_PREFIX):], exclude=_local_plugin_exclude(spec)) or "missing"
    return spec["ref"]


def runtime_checkout_root(h: Hermes, spec: dict) -> Path:
    env_override = os.environ.get("TOKENECONOMIZER_HOME", "").strip()
    if env_override:
        return Path(env_override)
    if type(h) is not Hermes:
        return h.home / ".tokeneconomizer"
    raw = str(spec.get("runtime_checkout") or "~/.tokeneconomizer")
    if raw.startswith("~/"):
        return Path(h.env.get("HOME", str(Path.home()))) / raw[2:]
    return Path(raw).expanduser()


_TE_SCRUB_ENV_PREFIXES = ("HERMES_KANBAN_",)
_TE_SCRUB_ENV_KEYS = (
    "HERMES_SESSION_SOURCE",
    "HERMES_SESSION_SOURCE_EXPLICIT",
    "HERMES_TURN_AUTHOR",
    "HERMES_TENANT",
    "HERMES_SINGLE_QUERY_SESSION",
    "HERMES_INTERACTIVE",
    "HERMES_GATEWAY_SESSION",
    "HERMES_EPHEMERAL_SYSTEM_PROMPT",
    "HERMES_PREFILL_MESSAGES_FILE",
    "HERMES_TUI_CLIENT_ENV",
    "TERMINAL_CWD",
    "TERMINAL_TIMEOUT",
    "TERMINAL_MAX_FOREGROUND_TIMEOUT",
)

_TE_INIT_ENV_HELPER = (
    '_TE_KANBAN_SCRUB_PREFIXES = ("' + '", "'.join(_TE_SCRUB_ENV_PREFIXES) + '",)\n'
    "_TE_WORKER_SCRUB_KEYS = frozenset({\n"
    + "".join(f'    "{k}",\n' for k in _TE_SCRUB_ENV_KEYS)
    + "})\n\n\n"
    "def _clean_hermes_env(base=None, **overrides):\n"
    '    """Strip HERMES_KANBAN_* and session/worker markers from TokenEconomizer subprocesses."""\n'
    "    src = os.environ if base is None else base\n"
    "    env = {\n"
    "        k: v for k, v in src.items()\n"
    "        if not k.startswith(_TE_KANBAN_SCRUB_PREFIXES) and k not in _TE_WORKER_SCRUB_KEYS\n"
    "    }\n"
    "    env.update(overrides)\n"
    "    return env\n\n\n"
)

_TE_SIDECALL_DROP_BLOCK = (
    "    drop_keys = (\n"
    '        "TE_SIDECALL", "TE_HERMES_MODE", "PYTHONPATH",\n'
    + "".join(f'        "{k}",\n' for k in _TE_SCRUB_ENV_KEYS)
    + "    )\n"
    "    env = {\n"
    "        key: val for key, val in os.environ.items()\n"
    '        if not key.startswith("HERMES_KANBAN_") and key not in drop_keys\n'
    "    }\n"
    "    return env"
)


def _tokeneconomizer_paths(target: Path, *, init_py: Path | None = None) -> tuple[Path, Path, Path]:
    if init_py is None and target.name == "__init__.py":
        init_path = target
        src_dir = target.parents[2] if len(target.parents) >= 3 else target.parent
    else:
        src_dir = target
        init_path = init_py or (src_dir / "plugin" / "hermes" / "__init__.py")
    sidecall_py = src_dir / "tokeneconomizer" / "plugin" / "sidecall.py"
    return src_dir, init_path, sidecall_py


def _tokeneconomizer_init_sources_patched(text: str) -> bool:
    gw_match = re.search(r"GATEWAY_SOURCES\s*=\s*\((.*?)\)", text, re.DOTALL)
    sch_match = re.search(r"SCHEDULED_SOURCES\s*=\s*\((.*?)\)", text, re.DOTALL)
    has_desktop = bool(gw_match and re.search(r"""["']desktop["']""", gw_match.group(1)))
    has_kanban = bool(sch_match and re.search(r"""["']kanban["']""", sch_match.group(1)))
    return has_desktop and has_kanban


def _tokeneconomizer_init_env_patched(text: str) -> bool:
    has_helper = "def _clean_hermes_env(" in text and '"HERMES_KANBAN_"' in text and '"HERMES_SESSION_SOURCE"' in text
    has_unpatched = bool(re.search(r"\bdict\(\s*os\.environ\s*,\s*PYTHONUTF8\s*=", text))
    return has_helper and "_clean_hermes_env(" in text and not has_unpatched


def _tokeneconomizer_sidecall_env_patched(text: str) -> bool:
    return (
        'not key.startswith("HERMES_KANBAN_")' in text
        and '"HERMES_SESSION_SOURCE"' in text
        and '"TE_SIDECALL"' in text
        and 'for key in ("TE_SIDECALL", "TE_HERMES_MODE", "PYTHONPATH"):' not in text
    )


def _tokeneconomizer_patch_applied(target: Path, *, init_py: Path | None = None) -> bool:
    _, init_path, sidecall_py = _tokeneconomizer_paths(target, init_py=init_py)
    if not init_path.is_file() or not sidecall_py.is_file():
        return False
    init_text = init_path.read_text(encoding="utf-8")
    sc_text = sidecall_py.read_text(encoding="utf-8")
    return (
        _tokeneconomizer_init_sources_patched(init_text)
        and _tokeneconomizer_init_env_patched(init_text)
        and _tokeneconomizer_sidecall_env_patched(sc_text)
    )


def _apply_tokeneconomizer_patch(target: Path, *, init_py: Path | None = None) -> bool:
    _, init_path, sidecall_py = _tokeneconomizer_paths(target, init_py=init_py)
    if not init_path.is_file():
        return False
    if not sidecall_py.is_file():
        raise RuntimeError(f"missing {sidecall_py} for kanban env isolation patch")

    changed = False
    init_text = init_path.read_text(encoding="utf-8")
    init_updated = init_text

    if not _tokeneconomizer_init_sources_patched(init_updated):
        after_sources = re.sub(
            r'(GATEWAY_SOURCES\s*=\s*\([^)]*?)(["\']webhook["\']\s*)\)',
            lambda m: m.group(0) if re.search(r"""["']desktop["']""", m.group(1)) else f'{m.group(1)}{m.group(2)}, "desktop")',
            init_updated,
            count=1,
            flags=re.DOTALL,
        )
        after_sources = re.sub(
            r'(SCHEDULED_SOURCES\s*=\s*\([^)]*?["\']cron["\']\s*,?\s*)\)',
            lambda m: m.group(0) if re.search(r"""["']kanban["']""", m.group(1)) else 'SCHEDULED_SOURCES = ("cron", "kanban")',
            after_sources,
            count=1,
            flags=re.DOTALL,
        )
        if not _tokeneconomizer_init_sources_patched(after_sources):
            raise RuntimeError(f"unable to patch GATEWAY_SOURCES/SCHEDULED_SOURCES in {init_path}")
        init_updated = after_sources

    if not _tokeneconomizer_init_env_patched(init_updated):
        if "def _clean_hermes_env(" not in init_updated:
            after_helper, n_helper = re.subn(
                r"^(?=def\s+dispatch\s*\()",
                _TE_INIT_ENV_HELPER,
                init_updated,
                count=1,
                flags=re.MULTILINE,
            )
            if n_helper != 1:
                raise RuntimeError(f"unable to inject _clean_hermes_env helper in {init_path}")
            init_updated = after_helper
        after_calls, n_calls = re.subn(
            r'\bdict\(\s*os\.environ\s*,\s*(PYTHONUTF8\s*=\s*"1"(?:\([^)]*\)|[^()])*)\)',
            r"_clean_hermes_env(\1)",
            init_updated,
        )
        if n_calls < 1 or not _tokeneconomizer_init_env_patched(after_calls):
            raise RuntimeError(f"unable to patch subprocess env calls in {init_path}")
        init_updated = after_calls

    if init_updated != init_text:
        init_path.write_text(init_updated, encoding="utf-8")
        changed = True

    sc_text = sidecall_py.read_text(encoding="utf-8")
    if not _tokeneconomizer_sidecall_env_patched(sc_text):
        sc_updated, n_sc = re.subn(
            r"    env\s*=\s*dict\(os\.environ\)\r?\n"
            r'    for\s+key\s+in\s+\("TE_SIDECALL"\s*,\s*"TE_HERMES_MODE"\s*,\s*"PYTHONPATH"\s*\):\r?\n'
            r"        env\.pop\(key,\s*None\)\r?\n"
            r"    return\s+env",
            _TE_SIDECALL_DROP_BLOCK,
            sc_text,
            count=1,
        )
        if n_sc != 1 or not _tokeneconomizer_sidecall_env_patched(sc_updated):
            raise RuntimeError(f"unable to patch _hermes_env() in {sidecall_py}")
        sidecall_py.write_text(sc_updated, encoding="utf-8")
        changed = True

    return changed


def _tokeneconomizer_wrapper_text(src_dir: Path) -> str:
    target = src_dir / "plugin" / "scripts" / "te"
    return f'#!/bin/sh\nexec "{target}" "$@"\n'


def _git_head(repo_dir: Path) -> str | None:
    if not (repo_dir / ".git").exists():
        return None
    proc = subprocess.run(
        ["git", "-C", str(repo_dir), "rev-parse", "HEAD"],
        capture_output=True,
        text=True,
        check=False,
    )
    return proc.stdout.strip() if proc.returncode == 0 else None


def _tokeneconomizer_state_ok(h: Hermes, spec: dict) -> tuple[bool, str | None]:
    te_root = runtime_checkout_root(h, spec)
    src_dir = te_root / "src"
    subdir = str(spec.get("subdir") or "plugin/hermes")
    plugin_dir = src_dir / subdir
    if not plugin_dir.is_dir():
        return False, "missing-src"

    head = _git_head(src_dir)
    if head is None and type(h) is not Hermes:
        stub_marker = src_dir / ".tokeneconomizer-stub-ref"
        head = stub_marker.read_text(encoding="utf-8").strip() if stub_marker.is_file() else None
    if head != spec["ref"]:
        return False, head or "unpinned"

    init_py = plugin_dir / "__init__.py"
    if not _tokeneconomizer_patch_applied(src_dir, init_py=init_py):
        return False, "unpatched"

    wrapper = te_root / "bin" / "te"
    if not wrapper.is_file() or wrapper.is_symlink() or not os.access(wrapper, os.X_OK):
        return False, "missing-wrapper"
    if wrapper.read_text(encoding="utf-8", errors="replace") != _tokeneconomizer_wrapper_text(src_dir):
        return False, "wrapper-drift"

    cfg_path = te_root / "config.json"
    try:
        cfg_data = json.loads(cfg_path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return False, "missing-config"
    want_cfg = spec.get("config") or {}
    if not is_subset(want_cfg, cfg_data):
        return False, "config-drift"
    return True, head


def installed_plugin_ref(h: Hermes, profile: str, plugin: str) -> str | None:
    """Pinned revision recorded by `hermes plugins install` (plugins/.install-metadata.json);
    for local plugins, the content digest of the installed tree."""
    spec = plugin_specs().get(plugin, {})
    if str(spec.get("source", "")).startswith(LOCAL_PREFIX):
        return tree_digest(h.profile_dir(profile) / "plugins" / plugin)
    if spec.get("runtime_checkout"):
        te_root = runtime_checkout_root(h, spec)
        want_dir = (te_root / "src" / str(spec.get("subdir") or "plugin/hermes")).resolve()
        link = h.profile_dir(profile) / "plugins" / plugin
        if not (link.is_symlink() and want_dir.is_dir() and link.resolve() == want_dir):
            return "unlinked"
        ok, status = _tokeneconomizer_state_ok(h, spec)
        return spec["ref"] if ok else status
    meta = h.profile_dir(profile) / "plugins" / ".install-metadata.json"
    try:
        entry = json.loads(meta.read_text(encoding="utf-8")).get(plugin) or {}
    except (OSError, ValueError):
        return None
    return entry.get("revision") if entry.get("pinned") else None


def _ensure_plugin_symlink_and_enable(
    h: Hermes, profile: str, plugin: str, target_dir: Path, *, enable: bool
) -> list[str]:
    changes: list[str] = []
    plugins_dir = h.profile_dir(profile) / "plugins"
    plugins_dir.mkdir(parents=True, exist_ok=True)
    link = plugins_dir / plugin
    desired = target_dir.resolve()
    if not (link.is_symlink() and link.resolve() == desired):
        if link.is_symlink() or link.is_file():
            link.unlink()
        elif link.is_dir():
            shutil.rmtree(link)
        link.symlink_to(desired)
        changes.append(f"{profile}: plugin {plugin} linked -> {desired}")
    if enable:
        _, cfg = read_config(h.profile_dir(profile) / "config.yaml")
        if plugin not in ((cfg.get("plugins") or {}).get("enabled") or []):
            h.run("-p", profile, "plugins", "enable", plugin)
            changes.append(f"{profile}: plugin {plugin} enabled")
    return changes


def apply_runtime_checkout_plugin(
    h: Hermes,
    plugin: str,
    spec: dict,
    names: list[str],
    disabled_by_profile: dict[str, set[str]],
) -> list[str]:
    changes: list[str] = []
    te_root = runtime_checkout_root(h, spec)
    te_root.mkdir(parents=True, exist_ok=True)
    os.chmod(te_root, 0o700)

    src_dir = te_root / "src"
    subdir = str(spec.get("subdir") or "plugin/hermes")
    plugin_dir = src_dir / subdir
    init_py = plugin_dir / "__init__.py"
    want_ref = spec["ref"]

    use_git = (type(h) is Hermes) or (src_dir / ".git").exists() or Path(str(spec["source"])).is_dir()
    if not use_git:
        plugin_dir.mkdir(parents=True, exist_ok=True)
        if not init_py.is_file():
            init_py.write_text(
                'import os\n'
                'GATEWAY_SOURCES = ("webhook", "desktop")\n'
                'SCHEDULED_SOURCES = ("cron", "kanban")\n\n\n'
                + _TE_INIT_ENV_HELPER
                + "def dispatch():\n"
                + '    return _clean_hermes_env(PYTHONUTF8="1")\n',
                encoding="utf-8",
            )
        sidecall_py = src_dir / "tokeneconomizer" / "plugin" / "sidecall.py"
        sidecall_py.parent.mkdir(parents=True, exist_ok=True)
        if not sidecall_py.is_file():
            sidecall_py.write_text(
                "import os\n\n\ndef _hermes_env():\n" + _TE_SIDECALL_DROP_BLOCK + "\n",
                encoding="utf-8",
            )
        scripts_dir = src_dir / "plugin" / "scripts"
        scripts_dir.mkdir(parents=True, exist_ok=True)
        for script_name in ("te", "te_bootstrap.py"):
            sp = scripts_dir / script_name
            if not sp.is_file():
                sp.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            os.chmod(sp, 0o755)
        marker = src_dir / ".tokeneconomizer-stub-ref"
        if not marker.is_file() or marker.read_text(encoding="utf-8").strip() != want_ref:
            marker.write_text(want_ref + "\n", encoding="utf-8")
            changes.append(f"{plugin}: stub checkout @ {want_ref[:12]}")
    else:
        source = str(spec["source"])
        if not (src_dir / ".git").exists():
            subprocess.run(["git", "clone", source, str(src_dir)], check=True, capture_output=True, text=True)
            subprocess.run(["git", "-C", str(src_dir), "checkout", "--force", want_ref], check=True, capture_output=True, text=True)
            changes.append(f"{plugin}: cloned @ {want_ref[:12]}")
        elif _git_head(src_dir) != want_ref:
            subprocess.run(["git", "-C", str(src_dir), "fetch", "origin"], check=True, capture_output=True, text=True)
            subprocess.run(["git", "-C", str(src_dir), "checkout", "--force", want_ref], check=True, capture_output=True, text=True)
            changes.append(f"{plugin}: checked out @ {want_ref[:12]}")

        if _apply_tokeneconomizer_patch(src_dir, init_py=init_py):
            changes.append(f"{plugin}: patched desktop+kanban + kanban env isolation")
        for script_name in ("te", "te_bootstrap.py"):
            sp = src_dir / "plugin" / "scripts" / script_name
            if sp.is_file() and (sp.stat().st_mode & 0o111) != 0o111:
                os.chmod(sp, 0o755)
                changes.append(f"{plugin}: chmod +x {script_name}")

    bin_dir = te_root / "bin"
    bin_dir.mkdir(parents=True, exist_ok=True)
    os.chmod(bin_dir, 0o755)
    wrapper = bin_dir / "te"
    want_wrapper = _tokeneconomizer_wrapper_text(src_dir)
    if wrapper.is_symlink() or not wrapper.is_file() or wrapper.read_text(encoding="utf-8", errors="replace") != want_wrapper or not os.access(wrapper, os.X_OK):
        if wrapper.is_symlink():
            wrapper.unlink()
        wrapper.write_text(want_wrapper, encoding="utf-8")
        os.chmod(wrapper, 0o755)
        changes.append(f"{plugin}: converged launcher wrapper {wrapper}")

    cfg_path = te_root / "config.json"
    try:
        current_cfg = json.loads(cfg_path.read_text(encoding="utf-8")) if cfg_path.is_file() else {}
    except (OSError, ValueError):
        current_cfg = {}
    if not isinstance(current_cfg, dict):
        current_cfg = {}
    want_cfg = dict(current_cfg)
    for k, v in (spec.get("config") or {}).items():
        want_cfg[k] = v
    if want_cfg != current_cfg or not cfg_path.is_file():
        cfg_path.write_text(json.dumps(want_cfg, indent=2) + "\n", encoding="utf-8")
        os.chmod(cfg_path, 0o600)
        changes.append(f"{plugin}: converged config.json")

    if spec.get("dashboard_home"):
        changes += _ensure_plugin_symlink_and_enable(
            h, "default", plugin, plugin_dir, enable=bool(spec.get("enable", True))
        )
    for p in spec["profiles"]:
        if p not in names:
            continue
        should_enable = bool(spec.get("enable", True)) and (plugin not in disabled_by_profile[p])
        changes += _ensure_plugin_symlink_and_enable(h, p, plugin, plugin_dir, enable=should_enable)
    return changes


def apply_plugins(h: Hermes, names: list[str]) -> list[str]:
    require_no_pending_publications(h.home)
    changes = []
    changes += remove_retired_plugins(h, names)
    changes += remove_unlisted_plugins(h, names)
    disabled_by_profile: dict[str, set[str]] = {}
    for p in names:
        _, live = read_config(h.profile_dir(p) / "config.yaml")
        want_cfg = desired_config(p, live, home=h.home)
        disabled_by_profile[p] = set(((want_cfg.get("plugins") or {}).get("disabled")) or [])
    for plugin, s in plugin_specs().items():
        if s.get("runtime_checkout"):
            changes += apply_runtime_checkout_plugin(h, plugin, s, names, disabled_by_profile)
            continue
        if s.get("dashboard_home"):
            should_enable_home = bool(s.get("enable", True))
            if str(s["source"]).startswith(LOCAL_PREFIX):
                changes += apply_local_plugin(
                    h,
                    "default",
                    plugin,
                    REPO / s["source"][len(LOCAL_PREFIX):],
                    enable=should_enable_home,
                    exclude=_local_plugin_exclude(s),
                )
            elif installed_plugin_ref(h, "default", plugin) != s["ref"]:
                enable_flag = "--enable" if should_enable_home else "--no-enable"
                h.run("-p", "default", "plugins", "install", s["source"], "--ref", s["ref"], "--force", enable_flag, "--yes-deps", timeout=900)
                changes.append(f"default: plugin {plugin} @ {s['ref'][:12]}")
            elif should_enable_home:
                _, home_cfg = read_config(h.home / "config.yaml")
                if plugin not in ((home_cfg.get("plugins") or {}).get("enabled") or []):
                    h.run("-p", "default", "plugins", "enable", plugin)
                    changes.append(f"default: plugin {plugin} enabled")
        for p in s["profiles"]:
            if p not in names:
                continue
            should_enable = bool(s.get("enable", True)) and (plugin not in disabled_by_profile[p])
            if s["source"].startswith(LOCAL_PREFIX):
                changes += apply_local_plugin(
                    h,
                    p,
                    plugin,
                    REPO / s["source"][len(LOCAL_PREFIX):],
                    enable=should_enable,
                    exclude=_local_plugin_exclude(s),
                )
                continue
            if installed_plugin_ref(h, p, plugin) == s["ref"]:
                continue
            enable = "--enable" if should_enable else "--no-enable"
            h.run("-p", p, "plugins", "install", s["source"], "--ref", s["ref"], "--force", enable, "--yes-deps", timeout=900)
            changes.append(f"{p}: plugin {plugin} @ {s['ref'][:12]}")
    changes += apply_desktop_plugin(h.home)
    require_no_pending_publications(h.home)
    return changes


def _load_pm_module():
    """Return Hermes's `pm` package manager when running inside the Hermes image, else None."""
    try:
        import pm  # type: ignore[import-not-found]
    except ImportError:
        return None
    return pm


@contextmanager
def _scoped_hermes_home(home: Path):
    """Temporarily bind HERMES_HOME so in-process pm calls inspect or mutate *home*."""
    prev = os.environ.get("HERMES_HOME")
    os.environ["HERMES_HOME"] = str(home)
    try:
        yield
    finally:
        if prev is None:
            os.environ.pop("HERMES_HOME", None)
        else:
            os.environ["HERMES_HOME"] = prev


def _missing_pm_extras(home: Path) -> list[str]:
    """Return required extras absent from *home*'s PM venv, or [] when no PM venv is active."""
    if not (home / "installs").is_dir():
        return []
    pm = _load_pm_module()
    if pm is None:
        return []
    with _scoped_hermes_home(home):
        enabled = set(pm.enabled_extras() or ())
    return [extra for extra in REQUIRED_PM_EXTRAS if extra not in enabled]


def sync_pm_extras(home: Path) -> list[str]:
    """Ensure *home*'s PM venv carries every factory extra whenever plugins initialized PM."""
    missing = _missing_pm_extras(home)
    if not missing:
        return []
    pm = _load_pm_module()
    if pm is None:
        return []
    with _scoped_hermes_home(home):
        pm.sync_venv(list(REQUIRED_PM_EXTRAS), explicit=True)
    return [f"pm: synced required extras ({', '.join(missing)})"]


def pm_extras_drift(home: Path) -> list[str]:
    """Report required extras missing from an active PM venv in *home*."""
    missing = _missing_pm_extras(home)
    if not missing:
        return []
    return [f"pm: missing required extras: {', '.join(missing)}"]


def apply_local_plugin(
    h: Hermes,
    profile: str,
    plugin: str,
    src: Path,
    *,
    enable: bool = True,
    exclude: tuple[str, ...] = (),
) -> list[str]:
    changes = []
    dst = h.profile_dir(profile) / "plugins" / plugin
    if tree_digest(dst) != tree_digest(src, exclude=exclude):
        stage = stage_tree(src, exclude=exclude)
        try:
            if dst.is_symlink():
                dst.unlink()
            elif dst.exists():
                shutil.rmtree(dst)
            dst.parent.mkdir(parents=True, exist_ok=True)
            shutil.copytree(stage, dst, copy_function=shutil.copyfile)  # plain modes, no copystat
        finally:
            shutil.rmtree(stage.parent, ignore_errors=True)
        changes.append(f"{profile}: plugin {plugin} @ {tree_digest(dst)[:12]}")
    if enable:
        _, cfg = read_config(h.profile_dir(profile) / "config.yaml")
        if plugin not in ((cfg.get("plugins") or {}).get("enabled") or []):
            h.run("-p", profile, "plugins", "enable", plugin)
            changes.append(f"{profile}: plugin {plugin} enabled")
    return changes


def require_no_pending_publications(home: Path) -> None:
    """Refuse mutations while publication recovery may be pending."""
    def entries(directory: Path):
        try:
            with os.scandir(directory) as scan:
                return list(scan)
        except FileNotFoundError:
            return []

    pending = [home / entry.name for entry in entries(home) if entry.name.startswith(".publish-")]
    for install in entries(home / "installs"):
        if install.is_dir():
            journal = home / "installs" / install.name / "publication.json"
            try:
                journal.lstat()
            except FileNotFoundError:
                continue
            pending.append(journal)
    for profile in entries(home / "profiles"):
        if profile.is_dir():
            directory = home / "profiles" / profile.name
            pending.extend(directory / entry.name for entry in entries(directory)
                           if entry.name.startswith(".publish-"))
    pending.sort()
    if pending:
        paths = ", ".join(str(path) for path in pending)
        raise RuntimeError(
            f"Pending Hermes publication artifacts: {paths}. "
            "Stop workers and perform Hermes publication maintenance outside the worker "
            "before retrying; artifacts have not been modified."
        )


def flatten(data: dict, prefix: str = "") -> dict:
    out = {}
    for key, value in data.items():
        dotted = f"{prefix}{key}"
        if isinstance(value, dict):
            out.update(flatten(value, dotted + "."))
        else:
            out[dotted] = value
    return out


def dirty_scalars(data) -> list[str]:
    """Dotted paths of string scalars carrying leading/trailing whitespace.

    A governed value like `' /path'` silently changes behaviour (the terminal
    cwd resolves to a directory that does not exist) and the merge policy keeps
    it: `defaults` only fills *missing* keys, so a wrong operator-set value is
    neither corrected nor reported. Surface it as drift instead of trusting the
    merge result.
    """
    bad: list[str] = []

    def walk(node, dotted: str) -> None:
        if isinstance(node, dict):
            for key, value in node.items():
                walk(value, f"{dotted}{key}.")
        elif isinstance(node, list):
            if any(isinstance(v, str) and v != v.strip() for v in node):
                bad.append(dotted.rstrip("."))
        elif isinstance(node, str) and node != node.strip():
            bad.append(dotted.rstrip("."))

    walk(data, "")
    return bad


# Root home keys seeded as defaults only (editable live from the Control Panel).
HOME_DEFAULT_KEYS = (
    "auxiliary.triage_specifier.",
    "auxiliary.kanban_decomposer.",
)


# On the Hub, Hermes holds no Telegram token and has no route to api.telegram.org: the Bot API is reached through the
# credential gateway, which injects the real token into the path (hub/compose.yaml, ADR-0010). Anywhere else the
# variable is unset and Hermes talks to api.telegram.org directly.
TELEGRAM_BOT_API_ENV = "AITOWN_TELEGRAM_BOT_API_URL"


def home_policy() -> dict:
    """Flattened root-home policy: factory/home.yaml plus deployment overlays derived from the environment."""
    policy = flatten(load_yaml(FACTORY / "home.yaml"))
    api = os.environ.get(TELEGRAM_BOT_API_ENV, "").strip().rstrip("/")
    if api:
        if not re.match(r"^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$", api):
            raise SystemExit(f"ERROR: {TELEGRAM_BOT_API_ENV}={api!r} is not a plain http(s) base URL")
        # PTB appends the token to these; the gateway swaps the placeholder token for the real one.
        policy["platforms.telegram.extra.base_url"] = f"{api}/bot"
        policy["platforms.telegram.extra.base_file_url"] = f"{api}/file/bot"
    return policy


def home_drift_keys(h: Hermes) -> dict:
    _, have = read_config(h.home / "config.yaml")
    drift = {}
    for dotted, value in home_policy().items():
        node, leaf = _walk(have, dotted, create=False)
        if dotted.startswith(HOME_DEFAULT_KEYS):
            if node is None or leaf not in node:
                drift[dotted] = value
        elif node is None or leaf not in node or node[leaf] != value:
            drift[dotted] = value
    return drift


def converge_kanban_workspaces_links(home: Path, target_root: Path | None = None) -> list[str]:
    """Ensure Kanban scratch workspace roots symlink to the bubblewrap-writable root."""
    if target_root is None:
        raw = os.environ.get("HERMES_KANBAN_WORKSPACES_ROOT", "/var/lib/aitown-agent/workspaces").strip()
        target_root = Path(raw) if raw else Path("/var/lib/aitown-agent/workspaces")
    if not target_root.is_dir():
        return []
    resolved_target = target_root.resolve()
    candidates: list[Path] = []
    if (home / "kanban").is_dir():
        candidates.append(home / "kanban" / "workspaces")
    boards_dir = home / "kanban" / "boards"
    if boards_dir.is_dir():
        for board_dir in sorted(boards_dir.iterdir()):
            if board_dir.is_dir():
                candidates.append(board_dir / "workspaces")

    changes: list[str] = []
    for ws_dir in candidates:
        if ws_dir.is_symlink() and ws_dir.resolve() == resolved_target:
            continue
        if ws_dir.is_symlink() or ws_dir.is_file():
            ws_dir.unlink()
        elif ws_dir.is_dir():
            for child in list(ws_dir.iterdir()):
                dest = target_root / child.name
                if not dest.exists():
                    shutil.move(str(child), str(dest))
                elif child.is_dir() and dest.is_dir():
                    for item in list(child.iterdir()):
                        sub_dest = dest / item.name
                        if not sub_dest.exists():
                            shutil.move(str(item), str(sub_dest))
                        else:
                            shutil.rmtree(item) if item.is_dir() else item.unlink()
                    child.rmdir()
                else:
                    shutil.rmtree(child) if child.is_dir() else child.unlink()
            ws_dir.rmdir()
        ws_dir.symlink_to(target_root)
        changes.append(f"kanban: linked {ws_dir.relative_to(home)} -> {target_root}")
    return changes


def apply_home(h: Hermes) -> list[str]:
    changes = []
    for dotted, value in home_drift_keys(h).items():
        arg = value if isinstance(value, str) else json.dumps(value)
        h.run("-p", "default", "config", "set", dotted, arg)
        changes.append(f"default: {dotted} = {json.dumps(value)}")
    root_cfg_path = h.home / "config.yaml"
    if root_cfg_path.is_file():
        rt_data, live_root = read_config(root_cfg_path)
        model_cfg = (live_root or {}).get("model") if isinstance(live_root, dict) else None
        if isinstance(model_cfg, dict) and model_cfg.get("provider") == "openai-codex":
            if "api_mode" in model_cfg or "base_url" in model_cfg:
                if isinstance(rt_data, dict) and isinstance(rt_data.get("model"), dict):
                    rt_data["model"].pop("api_mode", None)
                    rt_data["model"].pop("base_url", None)
                    dump_config(root_cfg_path, rt_data)
                    changes.append("default: cleared conflicting model.api_mode/base_url for openai-codex")
    lead_soul = PROFILES_DIR / "architect-lead" / "SOUL.md"
    root_soul = h.home / "SOUL.md"
    if lead_soul.is_file():
        want_soul = lead_soul.read_bytes()
        try:
            have_soul = root_soul.read_bytes() if root_soul.is_file() else b""
            if have_soul != want_soul:
                root_soul.write_bytes(want_soul)
                os.chmod(root_soul, 0o640)
                changes.append("default: SOUL.md mirrored from architect-lead")
        except (PermissionError, OSError):
            pass
    mem_dir = h.home / "memory"
    if not mem_dir.is_dir():
        mem_dir.mkdir(mode=0o750, parents=True, exist_ok=True)
        changes.append("default: created shared memory directory")
    else:
        os.chmod(mem_dir, 0o750)
    changes += converge_kanban_workspaces_links(h.home)
    changes += normalize_shared_permissions(h.home)
    return changes


_SHARED_ENV_KEYS = ("GITHUB_TOKEN", "RISEON_GITHUB_TOKEN", "RISEON_GITHUB_READ_TOKEN", "FIRECRAWL_API_KEY", "KILOCODE_API_KEY")
_PROFILE_ENV_TARGETS: dict[str, tuple[str, ...]] = {
    "default": ("GITHUB_TOKEN", "RISEON_GITHUB_READ_TOKEN", "RISEON_GITHUB_TOKEN", "FIRECRAWL_API_KEY", "KILOCODE_API_KEY"),
    "architect-lead": ("GITHUB_TOKEN", "RISEON_GITHUB_READ_TOKEN", "RISEON_GITHUB_TOKEN", "FIRECRAWL_API_KEY", "KILOCODE_API_KEY"),
    "engineer": ("GITHUB_TOKEN", "RISEON_GITHUB_TOKEN", "FIRECRAWL_API_KEY", "KILOCODE_API_KEY"),
    "reviewer": ("GITHUB_TOKEN", "RISEON_GITHUB_READ_TOKEN", "FIRECRAWL_API_KEY", "KILOCODE_API_KEY"),
}
_SYNC_AUTH_PROVIDERS = ("openai-codex", "anthropic", "kilocode", "nous")


def _parse_dotenv(path: Path) -> dict[str, str]:
    parsed: dict[str, str] = {}
    if not path.is_file():
        return parsed
    for line in path.read_text(encoding="utf-8", errors="replace").splitlines():
        s = line.strip()
        if not s or s.startswith("#") or "=" not in s:
            continue
        k, v = s.split("=", 1)
        k = k.strip()
        if k.startswith("export "):
            k = k[7:].strip()
        val = v.strip().strip("\"'")
        if re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", k) and val:
            parsed[k] = val
    return parsed


def _profile_path(home: Path, name: str) -> Path:
    return home if name == "default" else home / "profiles" / name


def _upsert_dotenv_keys(env_path: Path, updates: dict[str, str]) -> None:
    """Update or append env keys in *env_path* with 0600 permissions without printing values."""
    prior = env_path.read_text(encoding="utf-8", errors="replace") if env_path.is_file() else "# Per-profile secrets\n"
    out_lines: list[str] = []
    written: set[str] = set()
    for line in prior.splitlines():
        stripped = line.strip()
        matched_key = None
        if stripped and not stripped.startswith("#") and "=" in stripped:
            raw_k = stripped.split("=", 1)[0].strip()
            if raw_k.startswith("export "):
                raw_k = raw_k[7:].strip()
            if raw_k in updates:
                matched_key = raw_k
        if matched_key is not None:
            if matched_key not in written:
                out_lines.append(f"{matched_key}={updates[matched_key]}")
                written.add(matched_key)
        else:
            out_lines.append(line)
    for k, v in updates.items():
        if k not in written:
            out_lines.append(f"{k}={v}")
            written.add(k)
    env_path.write_text("\n".join(out_lines) + "\n", encoding="utf-8")
    os.chmod(env_path, 0o600)


def _load_gateway_env():
    """Load pure-stdlib plugin/gateway_env.py without importing the full governance plugin."""
    import importlib.util

    for mod_name in ("plugin.gateway_env", "gateway_env", "aitown_gateway_env"):
        mod = sys.modules.get(mod_name)
        if mod is not None:
            return mod
    path = REPO / "plugin" / "gateway_env.py"
    spec = importlib.util.spec_from_file_location("aitown_gateway_env", path)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"unable to load {path}")
    mod = importlib.util.module_from_spec(spec)
    sys.modules["aitown_gateway_env"] = mod
    spec.loader.exec_module(mod)
    return mod


def _has_codex_oauth(home: Path, pdir: Path) -> bool:
    """Return True when profile or root auth.json contains an openai-codex OAuth entry."""
    for base in (pdir, home):
        af = base / "auth.json"
        if not af.is_file():
            continue
        try:
            data = json.loads(af.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            continue
        if not isinstance(data, dict):
            continue
        providers = data.get("providers")
        if isinstance(providers, dict):
            entry = providers.get("openai-codex")
            if isinstance(entry, dict) and any(bool(v) for v in entry.values()):
                return True
        pool = data.get("credential_pool")
        if isinstance(pool, dict):
            entries = pool.get("openai-codex")
            if isinstance(entries, list):
                for item in entries:
                    if not isinstance(item, dict):
                        continue
                    if str(item.get("auth_type") or "").lower() == "oauth":
                        return True
                    if item.get("access_token") or item.get("refresh_token"):
                        return True
    return False


REQUIRED_KANBAN_SKILLS: dict[str, tuple[str, ...]] = {
    "reviewer": ("sdlc-review",),
}

# Model-family prefixes, matching `model_families` in factory/evals/contracts.yaml. A model id belongs to the
# family of the first prefix its last `/` segment starts with (case-insensitive). Unknown prefixes fail closed.
MODEL_FAMILY_PREFIXES: dict[str, str] = {
    "gpt": "openai",
    "claude": "anthropic",
    "gemini": "google",
    "minimax": "minimax",
    "glm": "zhipu",
    "deepseek": "deepseek",
    "kimi": "moonshot",
    "mimo": "xiaomi",
    "qwen": "qwen",
}
INDEPENDENCE_ROLES: tuple[str, str] = ("engineer", "reviewer")


def model_family(model: str) -> str | None:
    """Model family for a model id, or None when no known prefix matches."""
    base = str(model).split("/")[-1].lower()
    for prefix, family in MODEL_FAMILY_PREFIXES.items():
        if base.startswith(prefix):
            return family
    return None


def profile_model_routes(cfg: dict) -> list[str]:
    """Every model id a profile config can route to: primary, fallbacks, delegation options and auxiliaries."""
    models: list[str] = []

    def add_fallbacks(chain: object) -> None:
        for fb in chain if isinstance(chain, list) else []:
            if isinstance(fb, dict) and fb.get("model"):
                models.append(str(fb["model"]))

    model_cfg = cfg.get("model")
    if isinstance(model_cfg, dict) and model_cfg.get("default"):
        models.append(str(model_cfg["default"]))
    add_fallbacks(cfg.get("fallback_providers"))

    delegation = cfg.get("delegation")
    backends = delegation.get("backends") if isinstance(delegation, dict) else None
    model_map = backends.get("model_map") if isinstance(backends, dict) else None
    options = model_map.get("options") if isinstance(model_map, dict) else None
    for opt in options if isinstance(options, list) else []:
        if isinstance(opt, dict):
            if opt.get("model"):
                models.append(str(opt["model"]))
            add_fallbacks(opt.get("fallback_providers"))

    auxiliary = cfg.get("auxiliary")
    for aux in auxiliary.values() if isinstance(auxiliary, dict) else []:
        if isinstance(aux, dict):
            if aux.get("model"):
                models.append(str(aux["model"]))
            add_fallbacks(aux.get("fallback_chain"))
    return models


def model_family_independence(home: Path, names: list[str]) -> dict[str, object]:
    """Deterministic check that engineer and reviewer route through disjoint model families.

    `ok` is True only when both configs are readable and non-empty, no family is shared, and every routed model
    maps to a known family. When either role is not among `names`, the check is skipped and reports `ok: True`.
    """
    report: dict[str, object] = {
        "ok": True,
        "skipped": True,
        "engineer_families": [],
        "reviewer_families": [],
        "shared_families": [],
        "unknown_models": [],
    }
    if not set(INDEPENDENCE_ROLES) <= set(names):
        return report

    families: dict[str, set[str]] = {}
    unknown: set[str] = set()
    readable = True
    for role in INDEPENDENCE_ROLES:
        try:
            cfg = load_yaml(_profile_path(home, role) / "config.yaml") or {}
        except (OSError, yaml.YAMLError):
            cfg = None
        if not isinstance(cfg, dict):
            readable = False
            cfg = {}
        families[role] = set()
        for model in profile_model_routes(cfg):
            family = model_family(model)
            if family is None:
                unknown.add(model)
            else:
                families[role].add(family)

    engineer, reviewer = families["engineer"], families["reviewer"]
    shared = engineer & reviewer
    ok = readable and bool(engineer) and bool(reviewer) and not shared and not unknown
    report.update({
        "ok": ok,
        "skipped": False,
        "engineer_families": sorted(engineer),
        "reviewer_families": sorted(reviewer),
        "shared_families": sorted(shared),
        "unknown_models": sorted(unknown),
    })
    return report


def check_runtime(home: Path, names: list[str]) -> dict[str, object]:
    """Read-only verification of multiplexed profile gateway env and route resolution."""
    gw_env = _load_gateway_env()
    env = os.environ
    all_profiles = list(dict.fromkeys(["default", *names]))
    gw_drift = gw_env.gateway_env_drift(home, environ=env, profiles=all_profiles)
    desired_gw = gw_env.extract_gateway_env(env)
    active_gw_providers = sorted(
        prov
        for prov, keys in gw_env.GATEWAY_PROVIDER_ENV_MAP.items()
        if any(k in desired_gw for k in keys)
    )
    firecrawl_expected = "FIRECRAWL_API_KEY" in desired_gw
    independence = model_family_independence(home, names)

    try:
        from agent import secret_scope
        from hermes_cli.runtime_provider import resolve_runtime_provider
    except ImportError:
        profile_results: list[dict[str, object]] = []
        for name in names:
            pdir = _profile_path(home, name)
            cfg_ok = pdir.is_dir() and (pdir / "config.yaml").is_file()
            profile_results.append({
                "name": name,
                "ok": cfg_ok,
                "routes": [],
                "firecrawl_ok": None,
                "skills_ok": None,
                "missing_skills": [],
                "error": None if cfg_ok else "missing_profile_or_config",
            })
        overall_ok = (
            len(gw_drift) == 0
            and len(profile_results) == len(names)
            and all(bool(p["ok"]) for p in profile_results)
            and bool(independence["ok"])
        )
        return {
            "ok": overall_ok,
            "runtime_probe": "skipped_no_hermes_runtime",
            "gateway_env_drift": gw_drift,
            "active_gateway_providers": active_gw_providers,
            "model_family_independence": independence,
            "profiles": profile_results,
        }

    try:
        from agent.skill_commands import build_preloaded_skills_prompt, reload_skills
    except ImportError:
        build_preloaded_skills_prompt = None
        reload_skills = None

    prev_multiplex = secret_scope.is_multiplex_active()
    prev_hermes_home = os.environ.get("HERMES_HOME")
    profile_results = []
    secret_scope.set_multiplex_active(True)
    try:
        for name in names:
            pdir = _profile_path(home, name)
            cfg_path = pdir / "config.yaml"
            if not pdir.is_dir() or not cfg_path.is_file():
                profile_results.append({
                    "name": name,
                    "ok": False,
                    "routes": [],
                    "firecrawl_ok": False if firecrawl_expected else None,
                    "skills_ok": False,
                    "missing_skills": list(REQUIRED_KANBAN_SKILLS.get(name, ())),
                    "error": "missing_profile_or_config",
                })
                continue
            cfg = load_yaml(cfg_path) or {}
            routes: list[tuple[str, str, str]] = []
            model_cfg = cfg.get("model") if isinstance(cfg.get("model"), dict) else {}
            if model_cfg.get("provider") and model_cfg.get("default"):
                routes.append(("primary", str(model_cfg["provider"]), str(model_cfg["default"])))
            for idx, fb in enumerate(cfg.get("fallback_providers") or []):
                if isinstance(fb, dict) and fb.get("provider") and fb.get("model"):
                    routes.append((f"fallback[{idx}]", str(fb["provider"]), str(fb["model"])))

            auto_load = [
                str(s)
                for s in ((cfg.get("skills") or {}).get("auto_load") or [])
                if str(s).strip()
            ]
            required_skills = list(dict.fromkeys([*auto_load, *REQUIRED_KANBAN_SKILLS.get(name, ())]))

            os.environ["HERMES_HOME"] = str(pdir)
            scope = secret_scope.build_profile_secret_scope(pdir)
            tok = secret_scope.set_secret_scope(scope, profile_home=str(pdir))
            route_results: list[dict[str, object]] = []
            firecrawl_ok: bool | None = None
            skills_ok: bool | None = None
            missing_skills: list[str] = []
            try:
                for role, prov, mod in routes:
                    try:
                        resolve_runtime_provider(requested=prov, target_model=mod)
                        route_results.append({
                            "role": role,
                            "provider": prov,
                            "model": mod,
                            "ok": True,
                            "error_type": None,
                        })
                    except Exception as exc:
                        route_results.append({
                            "role": role,
                            "provider": prov,
                            "model": mod,
                            "ok": False,
                            "error_type": type(exc).__name__,
                        })
                if firecrawl_expected:
                    firecrawl_ok = (
                        secret_scope.get_secret("FIRECRAWL_API_KEY") == gw_env.GATEWAY_PLACEHOLDER
                        and secret_scope.get_secret("FIRECRAWL_API_URL") == gw_env.FIRECRAWL_GATEWAY_URL
                    )
                if build_preloaded_skills_prompt is not None and required_skills:
                    if reload_skills is not None:
                        reload_skills()
                    _prompt, loaded, missing = build_preloaded_skills_prompt(
                        required_skills,
                        task_id="check-runtime",
                    )
                    missing_skills = list(missing)
                    skills_ok = (len(missing_skills) == 0) and all(s in loaded for s in required_skills)
            finally:
                secret_scope.reset_secret_scope(tok)

            any_route_ok = any(bool(r["ok"]) for r in route_results)
            primary_entry = next((r for r in route_results if r["role"] == "primary"), None)
            primary_required = bool(
                primary_entry
                and (
                    primary_entry["provider"] in active_gw_providers
                    or (primary_entry["provider"] == "openai-codex" and _has_codex_oauth(home, pdir))
                )
            )
            primary_ok = (not primary_required) or bool(primary_entry and primary_entry["ok"])
            active_gw_routes_ok = all(
                bool(r["ok"]) for r in route_results if r["provider"] in active_gw_providers
            )
            routes_ok = any_route_ok and primary_ok and active_gw_routes_ok and (firecrawl_ok is not False)
            prof_ok = routes_ok and (skills_ok is not False)
            err_code = None if prof_ok else ("route_resolution_failed" if not routes_ok else "missing_required_skills")
            profile_results.append({
                "name": name,
                "ok": prof_ok,
                "routes": route_results,
                "firecrawl_ok": firecrawl_ok,
                "skills_ok": skills_ok,
                "missing_skills": missing_skills,
                "error": err_code,
            })
    finally:
        if prev_hermes_home is None:
            os.environ.pop("HERMES_HOME", None)
        else:
            os.environ["HERMES_HOME"] = prev_hermes_home
        secret_scope.set_multiplex_active(prev_multiplex)

    overall_ok = (
        len(gw_drift) == 0
        and len(profile_results) == len(names)
        and all(bool(p["ok"]) for p in profile_results)
        and bool(independence["ok"])
    )
    return {
        "ok": overall_ok,
        "runtime_probe": "multiplex",
        "gateway_env_drift": gw_drift,
        "active_gateway_providers": active_gw_providers,
        "model_family_independence": independence,
        "profiles": profile_results,
    }


def sync_profile_credentials(home: Path) -> list[str]:
    """Propagate non-empty shared API env keys & OAuth/pool entries without printing secrets."""
    changes: list[str] = []
    shared_env: dict[str, str] = {}
    per_profile_env: dict[str, dict[str, str]] = {}
    for src_name in ("reviewer", "engineer", "default", "architect-lead"):
        env_map = _parse_dotenv(_profile_path(home, src_name) / ".env")
        per_profile_env[src_name] = env_map
        for k in _SHARED_ENV_KEYS:
            if env_map.get(k):
                shared_env[k] = env_map[k]

    lead_env = per_profile_env.get("architect-lead") or {}
    eng_env = per_profile_env.get("engineer") or {}
    rev_env = per_profile_env.get("reviewer") or {}
    default_env = per_profile_env.get("default") or {}
    lead_gh = lead_env.get("GITHUB_TOKEN", "")
    default_gh = default_env.get("GITHUB_TOKEN", "")

    read_gh = (
        lead_env.get("RISEON_GITHUB_READ_TOKEN")
        or rev_env.get("RISEON_GITHUB_READ_TOKEN")
        or lead_gh
        or shared_env.get("RISEON_GITHUB_READ_TOKEN")
        or shared_env.get("GITHUB_TOKEN")
        or ""
    )
    eng_write_candidates = (
        eng_env.get("RISEON_GITHUB_TOKEN", ""),
        eng_env.get("GITHUB_TOKEN", ""),
        lead_env.get("RISEON_GITHUB_TOKEN", ""),
    )
    write_gh = next((tok for tok in eng_write_candidates if tok and tok != default_gh), "") or lead_gh or read_gh

    if read_gh:
        shared_env["RISEON_GITHUB_READ_TOKEN"] = read_gh
    if write_gh:
        shared_env["RISEON_GITHUB_TOKEN"] = write_gh

    app_ro = (
        lead_env.get("RISEON_GITHUB_APP_TOKEN")
        or rev_env.get("RISEON_GITHUB_APP_TOKEN")
        or default_env.get("RISEON_GITHUB_APP_TOKEN")
        or ""
    )
    default_app = default_env.get("RISEON_GITHUB_APP_TOKEN", "")
    eng_app = eng_env.get("RISEON_GITHUB_APP_TOKEN", "")
    app_write = (eng_app if (eng_app and eng_app != default_app) else "") or app_ro or eng_app

    ro_token_file = next(
        (
            p.get("RISEON_GITHUB_APP_TOKEN_FILE", "")
            for p in (lead_env, default_env, rev_env)
            if p.get("RISEON_GITHUB_APP_TOKEN_FILE", "").endswith("/readonly/token")
        ),
        "",
    )
    eng_token_file = (
        (ro_token_file[: -len("/readonly/token")] + "/engineer/token") if ro_token_file else ""
    )

    for target, keys in _PROFILE_ENV_TARGETS.items():
        pdir = _profile_path(home, target)
        if not pdir.is_dir():
            continue
        env_path = pdir / ".env"
        existing = _parse_dotenv(env_path)
        updates: dict[str, str] = {}
        if target in {"engineer", "reviewer"}:
            ex = execution_config()
            mode = str(ex.get("sandbox_mode") or "docker-gvisor")
            if mode != "docker-gvisor":
                raise ValueError(f"unsupported sandbox_mode {mode!r}: only 'docker-gvisor' is supported")
            if existing.get("AITOWN_SANDBOX_MODE") != mode:
                updates["AITOWN_SANDBOX_MODE"] = mode
        target_gh = write_gh if target == "engineer" else (read_gh or write_gh)
        for k in keys:
            if k == "GITHUB_TOKEN":
                desired = target_gh
            elif k == "RISEON_GITHUB_TOKEN":
                desired = write_gh
            elif k == "RISEON_GITHUB_READ_TOKEN":
                desired = read_gh
            else:
                desired = shared_env.get(k, "")
            if not desired:
                continue
            cur = existing.get(k, "")
            if not cur or (k in {"GITHUB_TOKEN", "RISEON_GITHUB_TOKEN", "RISEON_GITHUB_READ_TOKEN"} and cur != desired):
                updates[k] = desired
        target_app = app_write if target == "engineer" else app_ro
        if target_app and existing.get("RISEON_GITHUB_APP_TOKEN", "") != target_app:
            updates["RISEON_GITHUB_APP_TOKEN"] = target_app
        if not existing.get("RISEON_GITHUB_APP_TOKEN_FILE"):
            desired_file = eng_token_file if target == "engineer" else ro_token_file
            if desired_file:
                updates["RISEON_GITHUB_APP_TOKEN_FILE"] = desired_file
        if updates:
            _upsert_dotenv_keys(env_path, updates)
            changes.append(f"{target}: synced .env key(s): {', '.join(sorted(updates))}")

    # Sync missing provider/pool entries from architect-lead + default into existing profiles
    merged_providers: dict[str, object] = {}
    merged_pool: dict[str, object] = {}
    for src_name in ("default", "architect-lead"):
        af = _profile_path(home, src_name) / "auth.json"
        if not af.is_file():
            continue
        try:
            data = json.loads(af.read_text(encoding="utf-8"))
        except Exception:
            continue
        if not isinstance(data, dict):
            continue
        for p in _SYNC_AUTH_PROVIDERS:
            pv = (data.get("providers") or {}).get(p)
            if pv:
                merged_providers[p] = copy.deepcopy(pv)
            cv = (data.get("credential_pool") or {}).get(p)
            if cv:
                merged_pool[p] = copy.deepcopy(cv)

    for target in ("default", "architect-lead", "engineer", "reviewer"):
        pdir = _profile_path(home, target)
        if not pdir.is_dir():
            continue
        af = pdir / "auth.json"
        if af.is_file():
            try:
                cur = json.loads(af.read_text(encoding="utf-8"))
            except Exception:
                continue
        else:
            cur = {"version": 1, "providers": {}, "credential_pool": {}}
        if not isinstance(cur, dict):
            continue
        cur_provs = cur.setdefault("providers", {})
        cur_pool = cur.setdefault("credential_pool", {})
        added: list[str] = []
        for p in _SYNC_AUTH_PROVIDERS:
            if p in merged_providers and not cur_provs.get(p):
                cur_provs[p] = copy.deepcopy(merged_providers[p])
                added.append(f"providers.{p}")
            if p in merged_pool and not cur_pool.get(p):
                cur_pool[p] = copy.deepcopy(merged_pool[p])
                added.append(f"pool.{p}")
        if added:
            af.write_text(json.dumps(cur, indent=2) + "\n", encoding="utf-8")
            os.chmod(af, 0o600)
            changes.append(f"{target}: synced auth.json ({', '.join(added)})")
    changes += _load_gateway_env().sync_gateway_env_to_profiles(home)
    return changes


# ---------------------------------------------------------------- check / paths

def drift_report(h: Hermes, names: list[str], skip_plugins: bool) -> list[str]:
    drift = [f"default: {k} differs from factory/home.yaml" for k in home_drift_keys(h)]
    drift += _load_gateway_env().gateway_env_drift(h.home, profiles=list(dict.fromkeys(["default", *names])))
    drift += [f"{name}: retired profile present" for name in retired_profiles()
              if h.profile_dir(name).exists() or h.profile_dir(name).is_symlink()]
    for name in names:
        spec = registry()[name]
        dst = h.profile_dir(name)
        drift += files_drift(h, name)
        if dst.is_dir():
            if config_drift(name, dst / "config.yaml", home=h.home):
                drift.append(f"{name}: config.yaml differs from policy ({spec['config']})")
            _, live_plain = read_config(dst / "config.yaml")
            dirty = dirty_scalars(live_plain)
            if dirty:
                drift.append(f"{name}: config.yaml has whitespace-padded value(s): {', '.join(sorted(set(dirty)))}")
        drift += [f"{name}: legacy skill {s} present" for s in spec.get("remove_skills", []) if (dst / "skills" / s).exists()]
    if not skip_plugins:
        for p in list(dict.fromkeys(["default", *names])):
            pdir = h.profile_dir(p)
            _, live_p = read_config(pdir / "config.yaml")
            plugins_cfg = (live_p.get("plugins") or {}) if isinstance(live_p, dict) else {}
            enabled_list = plugins_cfg.get("enabled") if isinstance(plugins_cfg.get("enabled"), list) else []
            disabled_list = plugins_cfg.get("disabled") if isinstance(plugins_cfg.get("disabled"), list) else []
            default_installed = (
                live_p.get("_default_plugins_installed")
                if isinstance(live_p, dict) and isinstance(live_p.get("_default_plugins_installed"), list)
                else []
            )
            for plugin in retired_plugins():
                plugin_path = pdir / "plugins" / plugin
                has_marker = any(m.is_symlink() or m.exists() for m in _retired_plugin_cache_markers(pdir, plugin))
                if (
                    plugin_path.is_symlink()
                    or plugin_path.exists()
                    or plugin in enabled_list
                    or plugin in disabled_list
                    or plugin in default_installed
                    or has_marker
                ):
                    drift.append(f"{p}: retired plugin {plugin} present")
            drift += [f"{p}: plugin {plugin} present but not listed for this profile" for plugin in unlisted_pinned_plugins(h, p)]
        drift += [
            f"{p}: plugin {plugin} at {(installed_plugin_ref(h, p, plugin) or 'none')[:12]} (want {plugin_want(s)[:12]})"
            for plugin, s in plugin_specs().items() for p in s["profiles"]
            if p in names and installed_plugin_ref(h, p, plugin) != plugin_want(s)
        ]
        _, live_home = read_config(h.home / "config.yaml")
        home_enabled = set(((live_home.get("plugins") or {}).get("enabled")) or [])
        for plugin, s in plugin_specs().items():
            if not s.get("dashboard_home"):
                continue
            have_ref = installed_plugin_ref(h, "default", plugin)
            want_ref = plugin_want(s)
            if have_ref != want_ref:
                drift.append(f"default: plugin {plugin} at {(have_ref or 'none')[:12]} (want {want_ref[:12]})")
            if bool(s.get("enable", True)) and plugin not in home_enabled:
                drift.append(f"default: plugin {plugin} not enabled in config.yaml")
        drift += desktop_plugin_drift(h.home)
        drift += pm_extras_drift(h.home)
    return drift


def governed_paths(home: Path) -> dict:
    """Paths the infra repo protects (root-owned) and mounts read-only at runtime."""
    managed, readonly = [], []
    for name, spec in registry().items():
        pdir = home / "profiles" / name
        skills = [f"skills/{d}" for d in shipped_skill_dirs(name)]
        local_plugins = [f"plugins/{n}" for n, s in plugin_specs().items()
                         if str(s["source"]).startswith(LOCAL_PREFIX) and name in s["profiles"]]
        # Local plugins stay owned by the Hermes user (the installer updates them);
        # runtime immutability comes from ReadOnlyPaths only. Keeping them out of
        # `managed` keeps the infra repo's file/dir protection filters unchanged.
        managed += [str(pdir / rel) for rel in [*IDENTITY_FILES, "distribution.yaml", *skills]]
        for rel in spec["runtime_readonly"]:
            readonly += [str(pdir / s) for s in skills] if rel == "managed_skills" else [str(pdir / rel)]
        readonly += [str(pdir / rel) for rel in local_plugins]
    readonly += [
        str(home / "plugins" / n)
        for n, s in plugin_specs().items()
        if s.get("dashboard_home") and str(s["source"]).startswith(LOCAL_PREFIX)
    ]
    return {"profiles": list(registry()), "managed": managed, "readonly": readonly}


def _remove_path(path: Path) -> bool:
    """Remove a symlink, regular file, or directory tree if present; return True when removed."""
    if path.is_symlink() or path.is_file():
        path.unlink()
        return True
    if path.is_dir():
        shutil.rmtree(path)
        return True
    return False


def _standalone_desktop_plugins() -> list[tuple[str, Path]]:
    """Return `(plugin_name, src_plugin_js)` pairs for `dashboard_home` local plugins with a desktop UI."""
    entries: list[tuple[str, Path]] = []
    for plugin, spec in plugin_specs().items():
        if not spec.get("dashboard_home"):
            continue
        src = _local_plugin_desktop_bundle(spec)
        if src is not None:
            entries.append((plugin, src))
    return entries


def desktop_plugin_drift(home: Path) -> list[str]:
    """Report missing, outdated, marker-tainted, or retired standalone desktop plugins."""
    drift: list[str] = []
    desktop_root = Path(home) / "desktop-plugins"
    for retired in RETIRED_DESKTOP_PLUGINS:
        retired_path = desktop_root / retired
        if retired_path.is_symlink() or retired_path.exists():
            drift.append(f"default: retired desktop-plugin {retired} present")
    for plugin, src in _standalone_desktop_plugins():
        dest_dir = desktop_root / plugin
        dest = dest_dir / "plugin.js"
        marker = dest_dir / DESKTOP_PLUGIN_PACKAGE_MARKER
        if not dest.is_file() or dest.is_symlink():
            drift.append(f"default: desktop-plugin {plugin} missing or symlinked")
        else:
            want_bytes = src.read_bytes()
            have_bytes = dest.read_bytes()
            if have_bytes != want_bytes:
                want_sha = hashlib.sha256(want_bytes).hexdigest()[:12]
                have_sha = hashlib.sha256(have_bytes).hexdigest()[:12]
                drift.append(f"default: desktop-plugin {plugin} at {have_sha} (want {want_sha})")
        if marker.is_symlink() or marker.exists():
            drift.append(f"default: desktop-plugin {plugin} has package marker {DESKTOP_PLUGIN_PACKAGE_MARKER}")
    return drift


def apply_desktop_plugin(home: Path) -> list[str]:
    """Converge standalone desktop plugin bundles in `<home>/desktop-plugins/` without package markers."""
    changes: list[str] = []
    desktop_root = Path(home) / "desktop-plugins"
    for retired in RETIRED_DESKTOP_PLUGINS:
        if _remove_path(desktop_root / retired):
            changes.append(f"default: retired desktop-plugin {retired} removed")
    for plugin, src in _standalone_desktop_plugins():
        dest_dir = desktop_root / plugin
        dest = dest_dir / "plugin.js"
        marker = dest_dir / DESKTOP_PLUGIN_PACKAGE_MARKER
        want_bytes = src.read_bytes()
        needs_copy = not dest.is_file() or dest.is_symlink() or dest.read_bytes() != want_bytes
        has_marker = marker.is_symlink() or marker.exists()
        if needs_copy or has_marker:
            install_desktop_plugin(home, link=False, plugin_name=plugin, src=src)
            if needs_copy:
                sha12 = hashlib.sha256(want_bytes).hexdigest()[:12]
                changes.append(f"default: desktop-plugin {plugin} @ {sha12}")
            if has_marker:
                changes.append(f"default: desktop-plugin {plugin} cleared package marker")
    return changes


def install_desktop_plugin(
    home: Path,
    *,
    link: bool = False,
    plugin_name: str = "aitown-governance",
    src: Path | None = None,
) -> dict[str, str]:
    """Install only `plugin/desktop/plugin.js` as a standalone Desktop plugin.

    Omitting `.hermes-package.json` ensures Hermes Desktop and the Webapp treat this
    directory as a manually installed plugin (auto-enabled per `defaultEnabled` and
    preserved across rescans), while cleaning retired legacy desktop plugins.
    """
    src_path = src if src is not None else (REPO / "plugin" / "desktop" / "plugin.js")
    if not src_path.is_file():
        raise FileNotFoundError(f"missing desktop plugin bundle: {src_path}")
    desktop_root = Path(home) / "desktop-plugins"
    for retired in RETIRED_DESKTOP_PLUGINS:
        _remove_path(desktop_root / retired)
    dest_dir = desktop_root / plugin_name
    dest_dir.mkdir(parents=True, exist_ok=True)
    _remove_path(dest_dir / DESKTOP_PLUGIN_PACKAGE_MARKER)
    dest = dest_dir / "plugin.js"
    _remove_path(dest)
    if link:
        dest.symlink_to(src_path.resolve())
    else:
        shutil.copyfile(src_path, dest)
        os.chmod(dest, 0o644)
    return {
        "action": "desktop-install",
        "mode": "symlink" if link else "copy",
        "source": str(src_path),
        "dest": str(dest),
    }


def main(argv: list[str] | None = None) -> int:
    raw_argv = sys.argv[1:] if argv is None else list(argv)
    if raw_argv and raw_argv[0] == "rotate-github-tokens":
        scripts_dir = str(Path(__file__).resolve().parent)
        if scripts_dir not in sys.path:
            sys.path.insert(0, scripts_dir)
        import rotate_github_tokens
        return rotate_github_tokens.main(raw_argv[1:])

    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("action", choices=["apply", "check", "paths", "desktop-install", "rotate-github-tokens", "sync-gateway-env", "check-runtime"])
    ap.add_argument("--json", action="store_true", help="emit JSON output for sync-gateway-env or check-runtime")
    ap.add_argument("--link", action="store_true", help="desktop-install: symlink instead of copying plugin.js")
    ap.add_argument("--profiles", default="", help="comma-separated (default: every profile in factory/profiles.yaml)")
    ap.add_argument("--adopt", default="", help="comma-separated existing non-distribution profiles to take over")
    ap.add_argument("--hermes-home", default=os.environ.get("HERMES_HOME", str(Path.home() / ".hermes")))
    ap.add_argument("--hermes", default=shutil.which("hermes") or "hermes")
    ap.add_argument("--skip-plugins", action="store_true", help="do not install/verify plugins")
    args = ap.parse_args(raw_argv)

    home = Path(args.hermes_home)
    if args.action == "paths":
        print(json.dumps(governed_paths(home), indent=2))
        return 0
    if args.action == "desktop-install":
        print(json.dumps(install_desktop_plugin(home, link=bool(args.link)), indent=2))
        return 0
    if args.action == "sync-gateway-env":
        if args.profiles:
            selected = [n for n in args.profiles.split(",") if n]
        else:
            selected = list(_load_gateway_env().DEFAULT_PROFILES)
        changes = _load_gateway_env().sync_gateway_env_to_profiles(home, profiles=selected)
        if args.json:
            print(json.dumps({"ok": True, "changes": changes}, indent=2))
        else:
            for line in changes:
                print(f"CHANGED {line}")
            if not changes:
                print("OK: no gateway env changes")
        return 0

    names = [n for n in args.profiles.split(",") if n] or list(registry())
    unknown = [n for n in names if n not in registry() or not (PROFILES_DIR / n / "distribution.yaml").is_file()]
    if unknown:
        ap.error(f"unknown profiles: {unknown}")
    if args.action == "check-runtime":
        report = check_runtime(home, names)
        if args.json:
            print(json.dumps(report, indent=2))
        else:
            for item in report["gateway_env_drift"]:
                print(f"DRIFT {item}")
            for prof in report["profiles"]:
                status = "OK" if prof["ok"] else "FAIL"
                print(f"{status} {prof['name']} ({len(prof['routes'])} route(s))")
            mfi = report["model_family_independence"]
            if not mfi["ok"]:
                print(
                    "FAIL model-family independence: "
                    f"shared={mfi['shared_families']} unknown={mfi['unknown_models']}"
                )
            print("OK: runtime routes ready" if report["ok"] else "FAIL: runtime routes not ready")
        return 0 if report["ok"] else 1
    h = Hermes(args.hermes, home)

    if args.action == "apply":
        require_no_pending_publications(home)
        changes = []
        changes += sync_managed_dotnet_root()
        h.run("profile", "list")  # fail early if the CLI or home is unusable
        changes += apply_home(h)  # close dispatch before any worker profile exists
        changes += remove_retired_profiles(h)
        adopt = set(filter(None, args.adopt.split(",")))
        for n in names:
            changes += apply_profile(h, n, adopt)
        changes += sync_profile_credentials(h.home)
        if not args.skip_plugins:
            changes += apply_plugins(h, names)
            changes += sync_pm_extras(h.home)
            for n in names:
                if registry()[n]["config"] == "replace":
                    changes += converge_profile_config(h, n)
        for n in names:
            changes += tighten_profile_home_mode(h.profile_dir(n), n)
        for line in changes:
            print(f"CHANGED {line}")

    drift = drift_report(h, names, args.skip_plugins)
    if args.action == "apply":
        require_no_pending_publications(home)
    for line in drift:
        print(f"DRIFT {line}")
    print("OK: no drift" if not drift else f"FAIL: {len(drift)} drift item(s)")
    return 1 if drift else 0


if __name__ == "__main__":
    sys.exit(main())
