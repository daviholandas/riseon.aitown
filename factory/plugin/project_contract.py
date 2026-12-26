"""Repository contract (`mise.toml`/`Makefile`/`AGENTS.md` + `.riseon/factory.yaml`), executor capability probes and structural card checks."""
from __future__ import annotations

import datetime as dt
import filecmp
import fcntl
import json
import os
import re
import shlex
import shutil
import subprocess
import tarfile
import tempfile
import uuid
from pathlib import Path
from typing import Any, Callable

try:
    from . import factory_platform as fp
except ImportError:
    import factory_platform as fp  # type: ignore


def _load_yaml_text(text: str) -> Any:
    try:
        from ruamel.yaml import YAML

        return YAML(typ="safe", pure=True).load(text)
    except ImportError:
        import yaml  # type: ignore

        return yaml.safe_load(text)


def _deep_merge(base: dict[str, Any], override: dict[str, Any]) -> dict[str, Any]:
    out = dict(base)
    for k, v in (override or {}).items():
        if isinstance(v, dict) and isinstance(out.get(k), dict):
            out[k] = _deep_merge(out[k], v)
        else:
            out[k] = v
    return out


MISE_FILES = ("mise.toml", ".mise.toml")
CONTRACT_FILES = (Path(".riseon") / "factory.yaml", Path(".factory") / "project.yaml", Path(".factory.yaml"))
MAKE_COMMAND_TARGETS = ("setup", "build", "test", "lint", "ci")
_MAKE_TARGET_RE = re.compile(r"^([A-Za-z0-9][A-Za-z0-9_.-]*)\s*:(?!=)", re.MULTILINE)


def _load_toml(path: Path) -> dict[str, Any]:
    try:
        import tomllib
    except ImportError:  # Python < 3.11
        return {}
    try:
        data = tomllib.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {}
    return data if isinstance(data, dict) else {}


def detect_project_stack(workspace_dir: str | Path) -> dict[str, Any]:
    """Read the repository's executable contract: `mise.toml` toolchains/tasks, `Makefile` targets and `AGENTS.md`.

    No per-stack guesswork: toolchains come only from `mise.toml` `[tools]`, commands only from `Makefile`
    targets (`make <target>`) or `mise.toml` `[tasks]` (`mise run <task>`). Integration evidence always comes
    from the GitHub Actions checks on the PR head SHA.
    """
    root = Path(workspace_dir)
    if not root.is_dir():
        raise FileNotFoundError(f"workspace não encontrado: {root}")

    detected_files: list[str] = []
    versions: dict[str, str] = {}
    commands: dict[str, str] = {}

    mise_doc: dict[str, Any] = {}
    for name in MISE_FILES:
        if (root / name).is_file():
            detected_files.append(name)
            mise_doc = _load_toml(root / name)
            break
    tools = mise_doc.get("tools") if isinstance(mise_doc.get("tools"), dict) else {}
    for tool, ver in tools.items():
        if isinstance(ver, list):
            ver = ver[0] if ver else ""
        if isinstance(ver, dict):
            ver = ver.get("version", "")
        versions[str(tool)] = str(ver)

    makefile = root / "Makefile"
    make_targets: list[str] = []
    if makefile.is_file():
        detected_files.append("Makefile")
        try:
            make_targets = sorted(set(_MAKE_TARGET_RE.findall(makefile.read_text(encoding="utf-8", errors="replace"))))
        except OSError:
            make_targets = []
    mise_tasks = mise_doc.get("tasks") if isinstance(mise_doc.get("tasks"), dict) else {}
    for key in MAKE_COMMAND_TARGETS:
        if key in make_targets:
            commands[key] = f"make {key}"
        elif key in mise_tasks:
            commands[key] = f"mise run {key}"

    if (root / "AGENTS.md").is_file():
        detected_files.append("AGENTS.md")

    local_checks = [commands[k] for k in ("lint", "test") if k in commands]
    return {
        "stacks": sorted(versions),
        "versions": versions,
        "detected_files": detected_files,
        "make_targets": make_targets,
        "instructions": "AGENTS.md" if (root / "AGENTS.md").is_file() else None,
        "integration_evidence": "github_actions",
        "toolchain": {"manager": "mise", "use_flock": True, "extras": []},
        "commands": commands,
        "validation": {
            "local": local_checks,
            "ci": ["github-actions-required-checks"],
        },
        "autonomy": {
            "agent_writable": ["src/**", "tests/**", "docs/**"],
            # Instruction files are `sensitive`; CI/pipeline, compose and mise files are `infra`: agents may
            # propose them in a Draft PR (kanban_block needs_input) but a human always merges them.
            "human_merge_paths": ["AGENTS.md", "**/SOUL.md", "**/SKILL.md", "**/prompts/**", "Makefile", "mise.toml", ".mise.toml",
                                  ".woodpecker/**", ".forgejo/**", ".github/workflows/**", "**/compose*.y*ml", "**/Dockerfile*", ".riseon/factory.yaml"],
            "human_only": ["merge", "release", "deploy", "secrets"],
        },
        "credentials": {
            "github_required": ["contents:write", "pull_requests:write", "workflows:write", "actions:read", "statuses:read"],
            "github_app_preferred": ["checks:read"],
        },
    }


def load_project_contract(workspace_dir: str | Path) -> dict[str, Any]:
    """Repository contract (`mise.toml`/`Makefile`/`AGENTS.md`) overlaid by `.riseon/factory.yaml` when present.

    Legacy `.factory/project.yaml` / `.factory.yaml` are still honoured when `.riseon/factory.yaml` is absent.
    """
    root = Path(workspace_dir)
    base = detect_project_stack(root)
    contract_path = next((root / rel for rel in CONTRACT_FILES if (root / rel).is_file()), None)
    if contract_path is None:
        return {**base, "source": "repo-contract", "contract_path": None}

    raw = _load_yaml_text(contract_path.read_text(encoding="utf-8")) or {}
    if not isinstance(raw, dict):
        raise ValueError(f"{contract_path}: contrato do projeto deve ser um mapeamento YAML")

    merged = _deep_merge(base, raw)
    if isinstance(raw.get("stack"), list):
        merged["stacks"] = [str(s) for s in raw["stack"]]
    elif isinstance(raw.get("stacks"), list):
        merged["stacks"] = [str(s) for s in raw["stacks"]]
    return {**merged, "source": "project-contract", "contract_path": str(contract_path)}


def reconcile_hermes_publications(hermes_root: Path | None) -> dict[str, Any]:
    """Report pending Hermes publications without modifying their recovery state."""
    journals: list[str] = []
    temps: list[str] = []
    error: OSError | None = None
    if hermes_root:
        home = Path(hermes_root)

        def entries(directory: Path, *, optional: bool = False) -> list[os.DirEntry]:
            try:
                with os.scandir(directory) as scan:
                    return list(scan)
            except FileNotFoundError:
                if optional:
                    return []
                raise

        try:
            for entry in entries(home, optional=True):
                if entry.name.startswith(".publish-"):
                    temps.append(entry.path)
            for install in entries(home / "installs", optional=True):
                if install.is_dir():
                    for entry in entries(Path(install.path)):
                        if entry.name == "publication.json":
                            journals.append(entry.path)
            for profile in entries(home / "profiles", optional=True):
                if profile.is_dir():
                    for entry in entries(Path(profile.path)):
                        if entry.name.startswith(".publish-"):
                            temps.append(entry.path)
        except OSError as exc:
            error = exc

    journals.sort()
    temps.sort()
    pending = bool(journals or temps)
    return {
        "ok": not pending and error is None,
        "cleaned_journals": [],
        "cleaned_temp_files": [],
        "pending_journals": journals,
        "pending_temp_files": temps,
        "detail": (
            f"Não foi possível inspecionar publicação Hermes: {error}"
            if error is not None else
            "Publicação Hermes pendente; operador deve realizar manutenção fora do worker "
            "usando o procedimento oficial de recuperação do Hermes."
            if pending else "clean"
        ),
    }


def _semver_key(ver: str) -> tuple[int, ...]:
    nums = [int(x) for x in re.findall(r"[0-9]+", ver)]
    return tuple(nums) if nums else (0,)


def cleanup_broken_toolchain_installs(toolchains_dir: Path) -> list[str]:
    """Remove partial/empty SDK extractions under `<toolchains_dir>/installs` so installs can recover."""
    cleaned: list[str] = []
    dotnet_installs = toolchains_dir / "installs" / "dotnet"
    if dotnet_installs.is_dir():
        for ver_dir in sorted(dotnet_installs.iterdir()):
            if not ver_dir.is_dir():
                continue
            sdk_dir = ver_dir / "sdk"
            has_sdk = sdk_dir.is_dir() and any(p.is_dir() for p in sdk_dir.iterdir())
            if not has_sdk:
                shutil.rmtree(ver_dir, ignore_errors=True)
                cleaned.append(str(ver_dir))
    return cleaned


def _symlink_tree_entries(src_dir: Path, dst_dir: Path) -> bool:
    if not src_dir.is_dir():
        return False
    changed = False
    if not dst_dir.is_dir():
        dst_dir.mkdir(parents=True, exist_ok=True)
        changed = True
    for item in sorted(src_dir.iterdir()):
        target = dst_dir / item.name
        if target.is_symlink():
            if target.exists():
                continue
            target.unlink()
        elif target.exists():
            continue
        target.symlink_to(item)
        changed = True
    return changed


def _merge_dotnet_packs(dotnet_root: Path, roots: list[Path]) -> bool:
    """Mescla packs por nome e versão, sem escrever nos diretórios de origem."""
    sources: dict[str, list[Path]] = {}
    for root in roots:
        packs = root / "packs"
        if packs.is_dir():
            for pack in sorted(packs.iterdir()):
                if pack.is_dir():
                    sources.setdefault(pack.name, []).append(pack)
    destination = dotnet_root / "packs"
    if destination.is_symlink():
        raise RuntimeError(f"Pack root must be a real directory: {destination}")
    if destination.is_dir():
        for pack in sorted(destination.iterdir()):
            if pack.is_symlink():
                sources.setdefault(pack.name, [])
    if not sources:
        return False
    changed = not destination.is_dir()
    destination.mkdir(parents=True, exist_ok=True)
    for name, pack_sources in sources.items():
        target = destination / name
        if not pack_sources and not target.is_dir():
            raise RuntimeError(f"Legacy pack source is unavailable: {target}")
        if not target.is_symlink() and target.is_dir():
            for source in pack_sources:
                changed |= _symlink_pack_versions(source, target)
            continue
        if target.exists() and not target.is_symlink():
            raise RuntimeError(f"Pack destination is not a directory: {target}")
        stage = Path(tempfile.mkdtemp(prefix=f".{name}.", dir=destination))
        try:
            for source in pack_sources:
                _symlink_pack_versions(source, stage)
            # Preserve versions from a legacy source no longer selected, if accessible.
            if target.is_symlink() and target.is_dir():
                _symlink_pack_versions(target, stage)
            legacy_link = os.readlink(target) if target.is_symlink() else None
            if legacy_link is not None:
                target.unlink()
            try:
                os.rename(stage, target)
            except OSError:
                if legacy_link is not None:
                    target.symlink_to(legacy_link)
                raise
            changed = True
        finally:
            if stage.exists():
                shutil.rmtree(stage)
    return changed


def _symlink_pack_versions(source: Path, destination: Path) -> bool:
    changed = False
    for version in sorted(source.iterdir()):
        if not version.is_dir():
            continue
        link = destination / version.name
        if link.is_symlink():
            if link.exists():
                continue
            link.unlink()
        elif link.exists():
            continue
        link.symlink_to(version.resolve(strict=True))
        changed = True
    return changed


def _copy_sdk_payload(source: Path, destination: Path) -> None:
    """Copy the payload without retaining links to an isolated SDK installation."""
    cp = shutil.which("cp")
    if cp:
        result = subprocess.run(
            [cp, "-RL", "--reflink=auto", str(source) + "/.", str(destination)],
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False,
        )
        if result.returncode != 0:
            shutil.rmtree(destination)
            destination.mkdir()
        else:
            for directory, _, _ in os.walk(destination):
                path = Path(directory)
                path.chmod(path.stat().st_mode | 0o700)
            return
    shutil.copytree(source, destination, dirs_exist_ok=True, symlinks=False, copy_function=shutil.copy)
    for directory, _, _ in os.walk(destination):
        path = Path(directory)
        path.chmod(path.stat().st_mode | 0o700)


def _atomic_file(path: Path, *, source: Path | None = None, text: str | None = None) -> bool:
    if not path.is_symlink() and path.is_file():
        same = filecmp.cmp(source, path, shallow=False) if source else path.read_text(encoding="utf-8") == text
        if same and (path.stat().st_mode & 0o777) == 0o755:
            return False
    fd, name = tempfile.mkstemp(prefix=f".{path.name}.", dir=path.parent)
    try:
        with os.fdopen(fd, "wb") as out:
            if source:
                with source.open("rb") as src:
                    shutil.copyfileobj(src, out)
            else:
                out.write((text or "").encode("utf-8"))
        os.chmod(name, 0o755)
        os.replace(name, path)
    finally:
        if os.path.exists(name):
            os.unlink(name)
    return True


def sync_dotnet_multiversion_root(
    toolchains_dir: Path,
    *,
    system_dotnet_roots: tuple[Path, ...] = (Path("/usr/lib/dotnet"),),
) -> dict[str, Any]:
    """Unifica SDKs fisicamente; restaura o shim gerenciado após `mise reshim`.

    `mise exec dotnet` pode ignorar o shim e selecionar uma instalação isolada.
    """
    tc = Path(toolchains_dir)
    candidate_roots: list[Path] = []
    for sys_root in system_dotnet_roots:
        if (sys_root / "sdk").is_dir() and any(p.is_dir() for p in (sys_root / "sdk").iterdir()):
            candidate_roots.append(sys_root)

    tc_dotnet = tc / "installs" / "dotnet"
    if tc_dotnet.is_dir():
        for ver_dir in sorted(tc_dotnet.iterdir(), key=lambda p: _semver_key(p.name)):
            if ver_dir.is_dir() and (ver_dir / "sdk").is_dir() and any(p.is_dir() for p in (ver_dir / "sdk").iterdir()):
                candidate_roots.append(ver_dir)

    if not candidate_roots:
        return {"ok": False, "dotnet_root": None, "sdks": [], "changed": False}

    tc.mkdir(parents=True, exist_ok=True)
    # Lock outside the published root, including migration from the legacy layout.
    with (tc / ".dotnet-sync.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        return _sync_dotnet_roots_locked(tc, candidate_roots)


def _sync_dotnet_roots_locked(tc: Path, candidate_roots: list[Path]) -> dict[str, Any]:
    dotnet_root = tc / "dotnet-root"

    # Sort candidate roots from highest SDK version to lowest so muxer/host files come from newest SDK.
    scored_roots: list[tuple[tuple[int, ...], Path, list[str]]] = []
    for root in candidate_roots:
        sdks = sorted([p.name for p in (root / "sdk").iterdir() if p.is_dir()], key=_semver_key)
        max_ver = max((_semver_key(v) for v in sdks), default=(0,))
        scored_roots.append((max_ver, root, sdks))
    scored_roots.sort(key=lambda r: r[0], reverse=True)
    primary_bin = scored_roots[0][1] / "dotnet"
    if not primary_bin.is_file():
        raise RuntimeError(f".NET muxer is missing: {primary_bin}")
    changed = not dotnet_root.is_dir()
    dotnet_root.mkdir(parents=True, exist_ok=True)

    all_sdks: list[str] = []
    sdk_root = dotnet_root / "sdk"
    if not sdk_root.is_dir():
        sdk_root.mkdir(parents=True, exist_ok=True)
        changed = True
    for _mv, root, sdks in scored_roots:
        for v in sdks:
            if v in all_sdks:
                continue
            all_sdks.append(v)
            target = sdk_root / v
            if not target.is_symlink() and target.is_dir():
                # Preserve existing real directories; the legacy layout linked only versions.
                continue
            if target.exists() and not target.is_symlink():
                raise RuntimeError(f"SDK destination is not a directory: {target}")
            stage = Path(tempfile.mkdtemp(prefix=f".{v}.", dir=sdk_root))
            try:
                _copy_sdk_payload(root / "sdk" / v, stage)
                def fail_walk(error: OSError) -> None:
                    raise error
                for directory, dirs, files in os.walk(stage, onerror=fail_walk):
                    if any(Path(directory, name).is_symlink() for name in dirs + files):
                        raise RuntimeError(f"SDK staging directory contains symlinks: {stage}")
                # Migrar somente sem execuções ativas: há uma breve janela sem o nome.
                legacy_link = os.readlink(target) if target.is_symlink() else None
                if legacy_link is not None:
                    target.unlink()
                try:
                    os.rename(stage, target)
                except OSError:
                    if legacy_link is not None:
                        target.symlink_to(legacy_link)
                    raise
                changed = True
            finally:
                if stage.exists():
                    shutil.rmtree(stage)

        changed |= _symlink_tree_entries(root / "sdk-manifests", dotnet_root / "sdk-manifests")
        changed |= _symlink_tree_entries(root / "templates", dotnet_root / "templates")
        changed |= _symlink_tree_entries(root / "host" / "fxr", dotnet_root / "host" / "fxr")
        if (root / "shared").is_dir():
            for fw in sorted((root / "shared").iterdir()):
                if fw.is_dir():
                    changed |= _symlink_tree_entries(fw, dotnet_root / "shared" / fw.name)
    changed |= _merge_dotnet_packs(dotnet_root, [root for _, root, _ in scored_roots])

    root_bin = dotnet_root / "dotnet"
    changed |= _atomic_file(root_bin, source=primary_bin)

    shims_dir = tc / "shims"
    if not shims_dir.is_dir():
        shims_dir.mkdir(parents=True, exist_ok=True)
        changed = True
    shim_path = shims_dir / "dotnet"
    shim_body = (
        "#!/bin/sh\n"
        "set -e\n"
        'if [ "${TMPDIR+x}" = x ]; then\n'
        '  [ -n "$TMPDIR" ] && [ -d "$TMPDIR" ] || { echo "dotnet: TMPDIR is not a directory" >&2; exit 1; }\n'
        '  scratch=$(realpath -e -- "$TMPDIR")\n'
        '  runtime=$(realpath -e -- "${XDG_RUNTIME_DIR:-/nonexistent}" 2>/dev/null || :)\n'
        '  reuse=\n'
        '  case "$runtime" in\n'
        '    "$scratch"/*) if [ ! -L "$XDG_RUNTIME_DIR" ] && [ -d "$runtime" ] && '
        '[ "$(stat -c %u "$runtime")" = "$(id -u)" ] && '
        '[ "$(stat -c %a "$runtime")" = 700 ]; then reuse=1; fi ;;\n'
        '  esac\n'
        '  if [ -z "$reuse" ]; then\n'
        '    XDG_RUNTIME_DIR=$(mktemp -d "$TMPDIR/dotnet-runtime.XXXXXXXX")\n'
        '    export XDG_RUNTIME_DIR\n'
        '  fi\n'
        'fi\n'
        'export DOTNET_ROOT=' + shlex.quote(str(dotnet_root)) + '\n'
        'exec ' + shlex.quote(str(root_bin)) + ' "$@"\n'
    )
    changed |= _atomic_file(shim_path, text=shim_body)

    return {
        "ok": True,
        "dotnet_root": str(dotnet_root),
        "shim": str(shim_path),
        "sdks": sorted(all_sdks, key=_semver_key),
        "changed": changed,
    }


def prepare_project_environment(
    workspace_dir: str | Path,
    toolchains_dir: str | Path,
    *,
    runner: Callable[..., subprocess.CompletedProcess] = subprocess.run,
    install_toolchains: bool = True,
) -> dict[str, Any]:
    """Prepare isolated per-task HOME + XDG dirs and serialize mise installs with flock."""
    ws = Path(workspace_dir)
    tc = Path(toolchains_dir)
    task_home = ws / ".home"
    task_home.mkdir(parents=True, exist_ok=True)
    os.chmod(task_home, 0o700)

    for sub in ("cache", "dotnet-home", "nuget-packages", "npm-cache", "uv-cache", "shims", "xdg-cache", "xdg-config", "xdg-state", "installs"):
        d = tc / sub
        d.mkdir(parents=True, exist_ok=True)

    cleanup_broken_toolchain_installs(tc)
    dotnet_sync = sync_dotnet_multiversion_root(tc)

    env_exports = {
        "HOME": str(task_home),
        "MISE_DATA_DIR": str(tc),
        "MISE_CACHE_DIR": str(tc / "cache"),
        "MISE_YES": "1",
        "DOTNET_CLI_HOME": str(tc / "dotnet-home"),
        "DOTNET_ROOT": str(dotnet_sync.get("dotnet_root") or (tc / "dotnet-root")),
        "NUGET_PACKAGES": str(tc / "nuget-packages"),
        "NPM_CONFIG_CACHE": str(tc / "npm-cache"),
        "UV_CACHE_DIR": str(tc / "uv-cache"),
        "XDG_CACHE_HOME": str(tc / "xdg-cache"),
        "XDG_CONFIG_HOME": str(tc / "xdg-config"),
        "XDG_STATE_HOME": str(tc / "xdg-state"),
    }

    contract = load_project_contract(ws)
    mise_ran = False
    mise_ok = True
    mise_detail = "skipped"
    mise_bin = shutil.which("mise") or ("/usr/local/bin/mise" if Path("/usr/local/bin/mise").exists() else None)
    if install_toolchains and mise_bin and (any((ws / name).is_file() for name in MISE_FILES) or contract.get("versions")):
        lock_file = tc / ".install.lock"
        cmd = ["flock", str(lock_file), mise_bin, "install", "--yes"] if shutil.which("flock") else [mise_bin, "install", "--yes"]
        proc_env = {**os.environ, **env_exports}
        proc = runner(cmd, cwd=str(ws), env=proc_env, capture_output=True, text=True, timeout=300)
        mise_ran = True
        mise_ok = proc.returncode == 0
        mise_detail = "ok" if mise_ok else ((proc.stderr or proc.stdout or "").strip()[-240:] or f"rc={proc.returncode}")
        if mise_ok:
            reshim_cmd = ["flock", str(lock_file), mise_bin, "reshim"] if shutil.which("flock") else [mise_bin, "reshim"]
            runner(reshim_cmd, cwd=str(ws), env=proc_env, capture_output=True, text=True, timeout=60)
            dotnet_sync = sync_dotnet_multiversion_root(tc)

    return {
        "workspace": str(ws),
        "task_home": str(task_home),
        "contract": contract,
        "env_exports": env_exports,
        "dotnet_sdks": dotnet_sync.get("sdks", []),
        "mise_ran": mise_ran,
        "mise_ok": mise_ok,
        "mise_detail": mise_detail,
    }


def _probe_dir_writable(root: Path) -> dict[str, Any]:
    if not root.is_dir():
        return {"ok": False, "path": str(root), "detail": "diretório ausente"}
    try:
        fd, tmp = tempfile.mkstemp(prefix=".cap-probe-", dir=str(root))
        os.close(fd)
        Path(tmp).unlink()
        return {"ok": True, "path": str(root), "detail": "writable"}
    except OSError as exc:
        return {"ok": False, "path": str(root), "detail": str(exc)}


def _probe_tar_bwrap(workspaces_dir: Path, runner: Callable[..., subprocess.CompletedProcess]) -> dict[str, Any]:
    bwrap_bin = shutil.which("bwrap")
    if not bwrap_bin:
        return {"ok": False, "detail": "bwrap ausente"}
    if not workspaces_dir.is_dir():
        return {"ok": False, "detail": f"workspaces_dir ausente: {workspaces_dir}"}
    tmp_dir = Path(tempfile.mkdtemp(prefix=".tar-cap-probe-", dir=str(workspaces_dir)))
    try:
        src = tmp_dir / "src"
        dst = tmp_dir / "dst"
        (src / "a" / "b").mkdir(parents=True)
        dst.mkdir()
        (src / "a" / "b" / "f").write_text("ok", encoding="utf-8")
        tgz = tmp_dir / "probe.tgz"
        with tarfile.open(tgz, "w:gz") as tf:
            tf.add(src / "a", arcname="a")
        proc = runner(
            [
                bwrap_bin, "--unshare-all", "--ro-bind", "/", "/", "--dev", "/dev",
                "--proc", "/proc", "--tmpfs", "/tmp",
                "--bind", str(workspaces_dir), str(workspaces_dir),
                "--", "tar", "-C", str(dst), "-xzf", str(tgz),
            ],
            capture_output=True, text=True, timeout=15,
        )
        extracted = (dst / "a" / "b" / "f").is_file()
        ok = proc.returncode == 0 and extracted
        return {
            "ok": ok,
            "detail": "ok" if ok else ((proc.stderr or proc.stdout or "").strip()[-200:] or f"rc={proc.returncode}"),
        }
    except Exception as exc:
        return {"ok": False, "detail": str(exc)}
    finally:
        shutil.rmtree(tmp_dir, ignore_errors=True)


def _expanded_tool_search_path(toolchains_dir: Path | None = None) -> tuple[str, dict[str, str]]:
    extra: list[str] = []
    tc = toolchains_dir or Path("/var/lib/aitown-agent/toolchains")
    for cand in (
        tc / "shims",
        Path("/var/lib/aitown-agent/toolchains/shims"),
        Path("/home/aitown-agent/.local/share/mise/shims"),
        Path("/usr/local/bin"),
    ):
        s = str(cand)
        if s not in extra:
            extra.append(s)
    cur_path = os.environ.get("PATH", "")
    search_path = os.pathsep.join([*extra, cur_path]) if cur_path else os.pathsep.join(extra)
    env = dict(os.environ)
    env["PATH"] = search_path
    if tc.is_dir():
        env.setdefault("MISE_DATA_DIR", str(tc))
    return search_path, env


def _resolve_runtime_exe(name: str, search_path: str, toolchains_dir: Path | None = None) -> str | None:
    for d in search_path.split(os.pathsep):
        if not d:
            continue
        cand = Path(d) / name
        if cand.is_file() and os.access(cand, os.X_OK):
            return str(cand)
    exe = shutil.which(name)
    if exe:
        return exe
    install_roots = []
    if toolchains_dir:
        install_roots.append(toolchains_dir / "installs")
    install_roots.extend([
        Path("/var/lib/aitown-agent/toolchains/installs"),
        Path("/home/aitown-agent/.local/share/mise/installs"),
    ])
    tool_aliases = {
        "python3": ("python",),
        "dotnet": ("dotnet",),
        "go": ("go",),
        "node": ("node",),
        "uv": ("uv",),
        "bun": ("bun",),
    }
    for root in install_roots:
        if not root.is_dir():
            continue
        for tname in tool_aliases.get(name, (name,)):
            tdir = root / tname
            if not tdir.is_dir():
                continue
            for cand in sorted(tdir.glob(f"*/bin/{name}"), reverse=True):
                if cand.is_file() and os.access(cand, os.X_OK):
                    return str(cand)
            for cand in sorted(tdir.glob(f"*/{name}"), reverse=True):
                if cand.is_file() and os.access(cand, os.X_OK):
                    return str(cand)
    return None


def _runtime_version(
    cmd: list[str],
    runner: Callable[..., subprocess.CompletedProcess],
    *,
    toolchains_dir: Path | None = None,
) -> dict[str, Any]:
    search_path, env = _expanded_tool_search_path(toolchains_dir)
    exe = _resolve_runtime_exe(cmd[0], search_path, toolchains_dir=toolchains_dir)
    if not exe:
        return {"available": False, "version": None}
    try:
        try:
            proc = runner([exe, *cmd[1:]], capture_output=True, text=True, timeout=5, env=env)
        except TypeError:
            proc = runner([exe, *cmd[1:]], capture_output=True, text=True, timeout=5)
        out = (proc.stdout or proc.stderr or "").strip().splitlines()
        return {"available": proc.returncode == 0, "version": out[0][:120] if out else None, "path": exe}
    except Exception as exc:
        return {"available": False, "version": None, "detail": str(exc)}


_MISE_VERSION_DIR_RE = re.compile(r"^[0-9]+(?:\.[0-9]+)*$")
# Runtime key (as in `capabilities.runtimes`) -> directory under `<toolchains>/installs/`.
_MISE_INSTALL_DIRS = {"node": "node", "go": "go", "python3": "python", "uv": "uv", "bun": "bun"}
# Toolchains the engineer may install on demand with `mise install` (serialised by flock); dotnet is
# handled by its own multi-version SDK sync and is deliberately not listed.
_MISE_INSTALLABLE = frozenset(_MISE_INSTALL_DIRS)


def _installed_mise_versions(tc_dir: Path) -> dict[str, list[str]]:
    """Concrete versions present in the shared mise cache (`installs/<tool>/<version>`; aliases/symlinks ignored)."""
    found: dict[str, list[str]] = {}
    for runtime_key, dirname in _MISE_INSTALL_DIRS.items():
        root = Path(tc_dir) / "installs" / dirname
        try:
            entries = list(root.iterdir())
        except OSError:
            continue
        versions = sorted(
            (e.name for e in entries if _MISE_VERSION_DIR_RE.match(e.name) and e.is_dir() and not e.is_symlink()),
            reverse=True,
        )
        if versions:
            found[runtime_key] = versions
    return found



# Executed in a credential-free worker. No install, repair, restore, or toolchain writes.
_WORKER_TOOLCHAIN_PROBE = r'''import json, os, pathlib, re, shutil, subprocess, tempfile
os.environ["MISE_AUTO_INSTALL"] = "false"
os.environ["DOTNET_SKIP_FIRST_TIME_EXPERIENCE"] = "1"
os.environ["DOTNET_CLI_HOME"] = "/cache/dotnet-home"
os.environ["XDG_CACHE_HOME"] = "/cache/xdg"
def run(cmd):
    try:
        p = subprocess.run(cmd, capture_output=True, text=True, timeout=5)
        return p.returncode == 0, p.stdout.strip()
    except (OSError, subprocess.TimeoutExpired):
        return False, ""
runtimes = {}
for name, args in {"git": ["--version"], "gh": ["--version"], "mise": ["--version"], "dotnet": ["--version"], "node": ["--version"], "go": ["version"], "python3": ["--version"], "uv": ["--version"]}.items():
    exe = shutil.which(name)
    ok, out = run([exe, *args]) if exe else (False, "")
    runtimes[name] = {"available": ok, "version": out.splitlines()[0][:120] if out else None, "path": exe}
ok, out = run(["dotnet", "--list-sdks"])
sdks = [line.split()[0] for line in out.splitlines() if re.match(r"^\d+(?:\.\d+)+[^ ]* \[", line)] if ok else []
installed = {}
for name, directory in {"node": "node", "go": "go", "python3": "python", "uv": "uv", "bun": "bun"}.items():
    root = pathlib.Path("/toolchains/installs") / directory
    if root.is_dir():
        installed[name] = sorted(p.name for p in root.iterdir() if re.fullmatch(r"[0-9]+(?:\.[0-9]+)*", p.name) and p.is_dir() and not p.is_symlink())
def writable(path):
    try:
        root = pathlib.Path(path)
        root.mkdir(parents=True, exist_ok=True)
        fd, name = tempfile.mkstemp(prefix=".cap-probe-", dir=root)
        os.close(fd)
        os.unlink(name)
        return {"ok": True, "path": str(root), "detail": "writable; network not tested"}
    except OSError as exc:
        return {"ok": False, "path": str(path), "detail": str(exc)}
print(json.dumps({"runtimes": runtimes, "dotnet_sdks": sdks, "mise_toolchains": {"mise_available": runtimes["mise"]["available"], "installable": False, "installed": installed}, "workspaces_writable": writable(os.getcwd()), "build_caches": {name: writable(os.environ.get(name, "/nonexistent")) for name in ("NUGET_PACKAGES", "MISE_CACHE_DIR")}}))
'''


def _worker_probe_request(method: str, path: str, payload: dict | None = None, *, timeout: float = 30) -> tuple[int, Any]:
    try:
        from .sandboxes_panel import _UnixHTTPConnection, broker_socket_path
    except ImportError:
        from sandboxes_panel import _UnixHTTPConnection, broker_socket_path
    conn = _UnixHTTPConnection(broker_socket_path(), timeout=timeout)
    try:
        conn.request(method, path, body=json.dumps(payload) if payload is not None else None,
                     headers={"Content-Type": "application/json"})
        response = conn.getresponse()
        return response.status, json.loads(response.read(1024 * 1024))
    finally:
        conn.close()


def _probe_worker_toolchains() -> dict[str, Any]:
    """Bounded real-worker inventory; failures never fall back to Hermes's local SDKs."""
    task_id = "lead-capability-" + uuid.uuid4().hex
    # The unique name also permits cleanup when creation starts but its response is lost.
    ref = "aitown-sbx-" + task_id
    result: dict[str, Any] = {"ok": False, "detail": "worker probe failed"}
    try:
        status, body = _worker_probe_request("POST", "/v1/sandboxes", {
            "task_id": task_id, "memory_mb": 512, "cpus": 0.5, "ttl_seconds": 120,
        })
        if status != 201 or not isinstance(body, dict) or not body.get("id"):
            raise RuntimeError(f"worker probe create HTTP {status}")
        ref = str(body["id"])
        if not re.fullmatch(r"[A-Za-z0-9_.-]+", ref):
            raise RuntimeError("invalid worker probe id")
        status, body = _worker_probe_request("POST", f"/v1/sandboxes/{ref}/exec", {
            "command": ["python3", "-c", _WORKER_TOOLCHAIN_PROBE], "timeout_seconds": 60,
        }, timeout=95)
        if status != 200 or not isinstance(body, dict) or body.get("exit_code") != 0 or body.get("timed_out"):
            raise RuntimeError(f"worker probe exec failed (HTTP {status})")
        inventory = json.loads(body.get("stdout") or "")
        if not isinstance(inventory, dict) or not all(isinstance(inventory.get(k), t) for k, t in (
            ("dotnet_sdks", list), ("runtimes", dict), ("mise_toolchains", dict),
            ("workspaces_writable", dict), ("build_caches", dict),
        )):
            raise ValueError("invalid worker probe inventory")
        result = {**inventory, "ok": True, "detail": "credential-free docker-gvisor worker; network not tested"}
    except Exception as exc:
        result = {"ok": False, "detail": str(exc)}
    finally:
        try:
            status, _ = _worker_probe_request("DELETE", f"/v1/sandboxes/{ref}", timeout=15)
            if status not in (200, 204, 404):
                result.update(ok=False, detail=f"worker probe cleanup HTTP {status}")
        except Exception as exc:
            result.update(ok=False, detail=f"worker probe cleanup failed: {exc}; TTL 120s")
    return result


def probe_executor_capabilities(ctx: Any, *, ttl_seconds: int = 3600) -> dict[str, Any]:
    """Run deterministic executor capability probes replacing manual G01 cards."""
    runner = getattr(ctx, "runner", subprocess.run)
    tc_dir = Path(ctx.toolchains_dir)
    pub_reconcile = reconcile_hermes_publications(getattr(ctx, "hermes_root", None))
    ws_probe = _probe_dir_writable(Path(ctx.workspaces_dir))
    tc_probe = _probe_dir_writable(tc_dir)
    tar_probe = _probe_tar_bwrap(Path(ctx.workspaces_dir), runner)

    pg_helper = (
        shutil.which("factory-ephemeral-postgres")
        or ("/usr/local/bin/factory-ephemeral-postgres" if Path("/usr/local/bin/factory-ephemeral-postgres").is_file() else None)
        or shutil.which("pg_ctl")
    )
    pg_probe = {"ok": bool(pg_helper), "path": pg_helper, "detail": pg_helper or "ausente"}

    k8s_eph_helper = (
        shutil.which("factory-k8s-ephemeral")
        or ("/usr/local/bin/factory-k8s-ephemeral" if Path("/usr/local/bin/factory-k8s-ephemeral").is_file() else None)
    )
    kube_dir = Path(getattr(ctx, "kube_dir", "/home/aitown-agent/.kube"))
    k8s_sbx_kc = kube_dir / "k8s-sandbox.yaml"
    k8s_eph_ok = bool(k8s_eph_helper and k8s_sbx_kc.is_file())
    k8s_eph_probe = {
        "ok": k8s_eph_ok,
        "path": k8s_eph_helper,
        "kubeconfig_present": k8s_sbx_kc.is_file(),
        "detail": "ready" if k8s_eph_ok else ("kubeconfig k8s-sandbox.yaml ausente" if k8s_eph_helper else "helper ausente"),
    }

    runtimes = {
        "git": _runtime_version(["git", "--version"], runner, toolchains_dir=tc_dir),
        "gh": _runtime_version(["gh", "--version"], runner, toolchains_dir=tc_dir),
        "mise": _runtime_version(["mise", "--version"], runner, toolchains_dir=tc_dir),
        "dotnet": _runtime_version(["dotnet", "--version"], runner, toolchains_dir=tc_dir),
        "node": _runtime_version(["node", "--version"], runner, toolchains_dir=tc_dir),
        "go": _runtime_version(["go", "version"], runner, toolchains_dir=tc_dir),
        "python3": _runtime_version(["python3", "--version"], runner, toolchains_dir=tc_dir),
        "uv": _runtime_version(["uv", "--version"], runner, toolchains_dir=tc_dir),
    }

    mise_available = bool(runtimes["mise"]["available"])
    mise_toolchains = {
        "mise_available": mise_available,
        # Instalável sob demanda: mise presente e cache compartilhado de toolchains gravável.
        "installable": bool(mise_available and tc_probe["ok"]),
        "installed": _installed_mise_versions(tc_dir),
    }

    try:
        try:
            from .sandboxes_panel import probe_broker_health
        except ImportError:
            from sandboxes_panel import probe_broker_health  # type: ignore

        sbx_probe = probe_broker_health()
    except Exception as exc:
        sbx_probe = {"ok": False, "socket": None, "runtime": None, "max_concurrent": None, "detail": str(exc)}

    worker_probe = _probe_worker_toolchains() if sbx_probe.get("ok") else None
    dotnet_sdks: list[str] = []
    if worker_probe is not None:
        # Never promote Hermes-local runtime/cache evidence to worker capabilities.
        runtimes = worker_probe.get("runtimes", {}) if worker_probe.get("ok") else {}
        dotnet_sdks = worker_probe.get("dotnet_sdks", []) if worker_probe.get("ok") else []
        mise_toolchains = worker_probe.get("mise_toolchains", {}) if worker_probe.get("ok") else {}
        mise_toolchains["installable"] = False
        ws_probe = worker_probe.get("workspaces_writable", {"ok": False, "detail": worker_probe.get("detail", "worker probe unavailable")})
        tc_probe = {"ok": False, "path": "/toolchains", "applicable": False, "detail": "read-only worker mount; operator installs toolchains"}

    now = dt.datetime.now(dt.timezone.utc)
    valid_until = now + dt.timedelta(seconds=max(60, int(ttl_seconds)))
    gh_mode = fp.github_auth_mode() if hasattr(fp, "github_auth_mode") else "unknown"
    forge_provider = fp.forge_provider_name() if hasattr(fp, "forge_provider_name") else "forgejo"
    forge_auth_mode = fp.forge_auth_mode() if hasattr(fp, "forge_auth_mode") else gh_mode

    if sbx_probe.get("ok"):
        for legacy_probe in (tc_probe, tar_probe, pg_probe, k8s_eph_probe):
            if not legacy_probe.get("ok"):
                legacy_probe["applicable"] = False
                legacy_probe["note"] = "gerenciado dentro do sandbox docker-gvisor"
        forge_ready = bool(
            (hasattr(fp, "forge_available") and fp.forge_available())
            or (hasattr(fp, "_github_token") and fp._github_token())
            or runtimes.get("gh", {}).get("available", False)
        )
        core_ok = bool(
            ws_probe["ok"]
            and pub_reconcile.get("ok", True)
            and sbx_probe["ok"]
            and runtimes.get("git", {}).get("available", False)
            and forge_ready
        )
    else:
        core_ok = bool(
            ws_probe["ok"]
            and tc_probe["ok"]
            and tar_probe["ok"]
            and pub_reconcile.get("ok", True)
            and runtimes.get("git", {}).get("available", False)
            and runtimes.get("gh", {}).get("available", False)
        )
    report = {
        "verified_at": now.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "valid_until": valid_until.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "all_ready": core_ok,
        "sandbox_mode": "docker-gvisor",
        "forge_provider": forge_provider,
        "forge_auth_mode": forge_auth_mode,
        "github_auth_mode": gh_mode,
        "capabilities": {
            "sandbox_broker": sbx_probe,
            "workspaces_writable": ws_probe,
            "toolchains_writable": tc_probe,
            "tar_bwrap_openat2": tar_probe,
            "hermes_pm_publication_clean": pub_reconcile,
            "ephemeral_postgres": pg_probe,
            "k8s_ephemeral_containers": k8s_eph_probe,
            "dotnet_sdks": dotnet_sdks,
            "worker_toolchains": worker_probe or {"ok": False, "detail": "sandbox-broker unavailable; worker toolchains not verified"},
            "observer_available": fp.observer_available(),
            "runtimes": runtimes,
            "mise_toolchains": mise_toolchains,
        },
    }
    save_capability_cache(getattr(ctx, "hermes_root", None), report)
    return report


# ---------------------------------------------------------------- card readiness & lint
#
# Decisão arquitetural (final): testes de integração que exigem Docker/Testcontainers NÃO rodam
# no sandbox gVisor. O engineer roda testes unitários localmente; a evidência de integração vem
# dos checks do CI no head SHA do PR e o reviewer exige checks verdes. Docker/rootless/DinD
# nunca são instalados no sandbox, portanto `docker` nunca é uma capacidade do executor.

REQUIRES_VOCABULARY = (
    "github_write",
    "github_checks_read",
    "network_github",
    "writable_workspace",
    "toolchain:<nome>@<versão>",
    "ci_integration",
)
_SIMPLE_REQUIREMENTS = frozenset({"github_write", "github_checks_read", "network_github", "writable_workspace", "ci_integration"})
_LEGACY_CI_REQUIREMENTS = frozenset({"docker", "testcontainers"})
_TOOLCHAIN_RE = re.compile(r"^toolchain:([a-z][a-z0-9._+-]*)@([0-9][0-9a-z.*_+-]*)$")
DOCKER_CI_NOTE = "testes de integração com Docker são evidenciados pelo GitHub Actions no PR"
CARD_GUIDANCE = (
    "O que fazer: corrija o cartão (ajuste ou remova a exigência) ou, se a falta é da factory "
    "(credencial, ferramenta, workspace), abra um defeito no board `factory` com título `DF — <resumo>` "
    "em vez de criar este cartão."
)
CARD_ASSIGNEES = frozenset({"engineer", "reviewer"})
DEVSECOPS_TRACKS = ("routine-fix", "feature-slice", "architecture-initiative", "repo-onboarding", "baseline-remediation")
RISK_CLASSES = ("routine", "feature", "sensitive", "infra")

_REQ_HEADER_RE = re.compile(r"^[#>*_\s-]*requisitos\s+de\s+execu[cç][aã]o[*_\s]*:[*_\s]*(.*)$", re.IGNORECASE)
_BULLET_RE = re.compile(r"^\s*(?:[-*•]|\d+[.)])\s+")
_REPO_LINE_RE = re.compile(r"(?im)^[\s>*_-]*repo\s*:\s*`?([A-Za-z0-9-]+/[A-Za-z0-9._-]+)`?")
_GH_URL_REPO_RE = re.compile(r"https://github\.com/([A-Za-z0-9-]+/[A-Za-z0-9._-]+)")
_SECTION_LABEL_RE = re.compile(r"^\s*[^\s:`@]+(?:\s+[^\s:`@]+){0,3}\s*:(?:\s|$)")
_TOOLCHAIN_ALIASES = {"python": "python3", "nodejs": "node", "golang": "go"}
CAPABILITY_CACHE_REL = Path("riseon-governance") / "capabilities-cache.json"


def _resolve_hermes_root(explicit: str | Path | None = None) -> Path:
    """Same resolution order as `control_panel.resolve_hermes_root` (kept local to avoid a heavy import in guards)."""
    if explicit is not None:
        return Path(explicit)
    env_root = os.environ.get("RISEON_HERMES_ROOT", "").strip()
    if env_root:
        return Path(env_root)
    try:
        from hermes_constants import get_default_hermes_root  # type: ignore

        return Path(get_default_hermes_root())
    except Exception:
        pass
    hh = os.environ.get("HERMES_HOME", "").strip()
    if hh:
        p = Path(hh)
        return p.parent.parent if p.parent.name == "profiles" else p
    return Path.home() / ".hermes"


def load_profile_config(assignee: str, hermes_root: str | Path | None = None) -> dict[str, Any] | None:
    """Read the installed `<hermes_root>/profiles/<assignee>/config.yaml`; None when absent/unreadable."""
    name = str(assignee or "").strip()
    if not name or "/" in name or name.startswith("."):
        return None
    path = _resolve_hermes_root(hermes_root) / "profiles" / name / "config.yaml"
    try:
        doc = _load_yaml_text(path.read_text(encoding="utf-8"))
    except Exception:
        return None
    return doc if isinstance(doc, dict) else None


# -- capability cache: file `<hermes_root>/riseon-governance/capabilities-cache.json`, validity = the probe's own
# `valid_until` (default 1h). `probe_executor_capabilities` refreshes it on every run (best-effort, atomic replace),
# so the pre_tool_call guard only ever reads it and never spawns bwrap.

def capability_cache_path(hermes_root: str | Path | None = None) -> Path:
    return _resolve_hermes_root(hermes_root) / CAPABILITY_CACHE_REL


def _parse_utc(value: Any) -> dt.datetime | None:
    try:
        return dt.datetime.strptime(str(value), "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=dt.timezone.utc)
    except (TypeError, ValueError):
        return None


def save_capability_cache(hermes_root: str | Path | None, report: dict[str, Any]) -> bool:
    """Persist a capability report for cheap consumers (guards). False when the root is absent/not writable."""
    if hermes_root is None:
        return False
    root = Path(hermes_root)
    if not root.is_dir():
        return False
    path = root / CAPABILITY_CACHE_REL
    tmp_name: str | None = None
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        fd, tmp_name = tempfile.mkstemp(prefix=".cap-cache-", dir=str(path.parent))
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(report, fh, ensure_ascii=False)
        os.chmod(tmp_name, 0o644)
        os.replace(tmp_name, path)
        return True
    except (OSError, TypeError, ValueError):
        if tmp_name:
            try:
                os.unlink(tmp_name)
            except OSError:
                pass
        return False


def load_cached_capabilities(
    hermes_root: str | Path | None = None,
    *,
    max_age_seconds: int | None = None,
    now: dt.datetime | None = None,
) -> dict[str, Any] | None:
    """Return the cached capability report if still valid (`valid_until`, and `max_age_seconds` when given)."""
    try:
        report = json.loads(capability_cache_path(hermes_root).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    if not isinstance(report, dict) or not isinstance(report.get("capabilities"), dict):
        return None
    current = now or dt.datetime.now(dt.timezone.utc)
    valid_until = _parse_utc(report.get("valid_until"))
    verified_at = _parse_utc(report.get("verified_at"))
    if valid_until is None or verified_at is None or current > valid_until:
        return None
    if max_age_seconds is not None and (current - verified_at).total_seconds() > max_age_seconds:
        return None
    return report


def ensure_capabilities(
    ctx: Any,
    *,
    probe_fn: Callable[..., dict[str, Any]] | None = None,
    max_age_seconds: int | None = None,
) -> dict[str, Any]:
    """Cached report when fresh, otherwise a fresh probe (which refreshes the cache)."""
    cached = load_cached_capabilities(getattr(ctx, "hermes_root", None), max_age_seconds=max_age_seconds)
    if cached is not None:
        return cached
    return (probe_fn or probe_executor_capabilities)(ctx)


# -- requirements parsing ---------------------------------------------------------------------------

def _split_requirement_tokens(text: str) -> list[str]:
    tokens: list[str] = []
    for part in re.split(r"[;,]", text):
        cleaned = part.strip().strip("`*_ ").strip()
        cleaned = _BULLET_RE.sub("", cleaned).strip().strip("`*_ ").strip()
        if not cleaned:
            continue
        first = cleaned.split()[0].strip("`*_").rstrip(".:")
        if first:
            tokens.append(first)
    return tokens


def _requirements_section(body: str | None) -> tuple[list[str], str]:
    """Return (raw tokens declared in `Requisitos de execução:`, body without that section)."""
    lines = str(body or "").splitlines()
    tokens: list[str] = []
    kept: list[str] = []
    i = 0
    while i < len(lines):
        m = _REQ_HEADER_RE.match(lines[i])
        if not m:
            kept.append(lines[i])
            i += 1
            continue
        tokens.extend(_split_requirement_tokens(m.group(1)))
        i += 1
        while i < len(lines):
            line = lines[i]
            if not line.strip():
                break
            is_bullet = bool(_BULLET_RE.match(line))
            if not is_bullet and (line.lstrip().startswith("#") or _SECTION_LABEL_RE.match(line)):
                break
            tokens.extend(_split_requirement_tokens(line))
            i += 1
    return tokens, "\n".join(kept)


def parse_card_requirements(body: str | None, contract: dict[str, Any] | None = None) -> dict[str, Any]:
    """Parse `Requisitos de execução:` (one per line) plus `requires:` from `.factory/project.yaml`.

    Returns `{requires, invalid, notes}`. Legacy `docker`/`testcontainers` become `ci_integration` with a note.
    """
    raw_tokens, _ = _requirements_section(body)
    contract_requires = contract.get("requires") if isinstance(contract, dict) else None
    if isinstance(contract_requires, str):
        contract_requires = [contract_requires]
    if isinstance(contract_requires, (list, tuple)):
        for item in contract_requires:
            raw_tokens.extend(_split_requirement_tokens(str(item)))

    requires: list[str] = []
    invalid: list[str] = []
    notes: list[str] = []
    for raw in raw_tokens:
        token = raw.strip().lower()
        if token in _LEGACY_CI_REQUIREMENTS:
            token = "ci_integration"
            if DOCKER_CI_NOTE not in notes:
                notes.append(DOCKER_CI_NOTE)
        elif not (token in _SIMPLE_REQUIREMENTS or _TOOLCHAIN_RE.match(token)):
            if raw not in invalid:
                invalid.append(raw)
            continue
        if token not in requires:
            requires.append(token)
    return {"requires": requires, "invalid": invalid, "notes": notes}


# -- repo-scoped GitHub probe ------------------------------------------------------------------------
#
# `github_write`, `github_checks_read` and `network_github` are proven per repository with the token of the
# profile that will run the card (engineer: RISEON_GITHUB_TOKEN/GITHUB_TOKEN; reviewer: RISEON_GITHUB_READ_TOKEN/
# GITHUB_TOKEN), read in memory from `<hermes_root>/profiles/<profile>/.env`. The token is never logged, returned,
# cached or persisted. Results are cached per (profile, repo) for 1h next to the capability cache; guards only read it.

REPO_SCOPED_REQUIREMENTS = frozenset({"github_write", "github_checks_read", "network_github"})
REPO_PROBE_CACHE_REL = Path("riseon-governance") / "repo-probes.json"
REPO_PROBE_TTL_SECONDS = 3600
REPO_PROBE_NEGATIVE_TTL_SECONDS = 300
_REPO_PROBE_TOKEN_KEYS = {
    "engineer": ("RISEON_GITHUB_TOKEN", "GITHUB_TOKEN"),
    "reviewer": ("RISEON_GITHUB_READ_TOKEN", "GITHUB_TOKEN"),
}
_WRITE_PROBE_REF = "riseon-write-probe-nonexistent"
_REPO_SLUG_RE = re.compile(r"^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$")
_BRANCH_RE = re.compile(r"^[A-Za-z0-9._/-]{1,200}$")


def _short_expiry(current: dt.datetime) -> str:
    """Negative probe results expire after 5 minutes so a fixed credential is seen quickly."""
    return (current + dt.timedelta(seconds=REPO_PROBE_NEGATIVE_TTL_SECONDS)).strftime("%Y-%m-%dT%H:%M:%SZ")


def _github_get(
    path: str,
    token: str,
    *,
    timeout: int = 5,
    method: str = "GET",
    payload: dict | None = None,
) -> tuple[int, Any]:
    """GitHub REST call (GET by default); returns (status, json). Status 0 = network failure. Replaced by a fake in tests."""
    try:
        return fp._http_json(method, "https://api.github.com" + path, token, payload, timeout=timeout)
    except Exception:
        return 0, {"message": "inalcançável"}


def _repo_probe_token(profile: str, hermes_root: str | Path | None) -> str:
    keys = _REPO_PROBE_TOKEN_KEYS.get(profile)
    if not keys:
        return ""
    env_path = _resolve_hermes_root(hermes_root) / "profiles" / profile / ".env"
    return fp._read_dotenv_keys(env_path, keys)[0]


def _http_reason(status: int, body: Any, token: str) -> str:
    msg = ""
    if isinstance(body, dict):
        msg = str(body.get("message") or "").replace(token, "[redigido]")[:80]
    return f"HTTP {status}" + (f" ({msg})" if msg else "") if status else (msg or "inalcançável")


def probe_repo_github(
    repo: str,
    profile: str,
    hermes_root: str | Path | None = None,
    *,
    http_get: Callable[..., tuple[int, Any]] | None = None,
    now: dt.datetime | None = None,
) -> dict[str, Any]:
    """Prove network/write/checks access to `repo` with the `profile` token. Never assumes: failures carry the status."""
    get = http_get or _github_get
    current = now or dt.datetime.now(dt.timezone.utc)
    result: dict[str, Any] = {
        "repo": repo,
        "profile": profile,
        "verified_at": current.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "valid_until": (current + dt.timedelta(seconds=REPO_PROBE_TTL_SECONDS)).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "checks_probe_version": 2,
    }

    def fail_all(reason: str) -> dict[str, Any]:
        for key in REPO_SCOPED_REQUIREMENTS:
            result[key] = {"ok": False, "detail": reason}
        result["valid_until"] = _short_expiry(current)
        return result

    if not _REPO_SLUG_RE.match(repo or ""):
        return fail_all(f"repositório inválido: {repo!r}")
    token = _repo_probe_token(profile, hermes_root)
    if not token:
        return fail_all(f"credencial GitHub ausente no perfil `{profile}`")

    status, body = get(f"/repos/{repo}", token)
    if status != 200 or not isinstance(body, dict):
        reason = f"GET /repos/{repo} → {_http_reason(status, body, token)}"
        return fail_all(reason)
    result["network_github"] = {"ok": True, "detail": f"GET /repos/{repo} → 200"}
    push = bool((body.get("permissions") or {}).get("push"))
    if push:
        result["github_write"] = {"ok": True, "detail": "permissions.push=true"}
    else:
        # `permissions` em GET /repos descreve o usuário/colaborador; tokens de instalação de GitHub App
        # (bots, nunca colaboradores) voltam sempre `push=false` mesmo com `contents: write`. A prova real é
        # um PATCH não mutante numa ref inexistente: a autorização é checada antes da validação, então
        # 422 ("Reference does not exist") = escrita concedida; 403/404 = sem escrita. Nada é alterado.
        w_status, w_body = get(
            f"/repos/{repo}/git/refs/heads/{_WRITE_PROBE_REF}",
            token,
            method="PATCH",
            payload={"sha": "0" * 40, "force": False},
        )
        if w_status == 422:
            result["github_write"] = {
                "ok": True,
                "detail": "escrita comprovada: PATCH em ref inexistente → 422 (permissions.push não reflete tokens de GitHub App)",
            }
        else:
            result["github_write"] = {
                "ok": False,
                "detail": (
                    f"o token do perfil `{profile}` não tem push em {repo} "
                    f"(permissions.push=false; probe de escrita {_http_reason(w_status, w_body, token)})"
                ),
            }

    branch = str(body.get("default_branch") or "")
    runs_status, runs_body = get(f"/repos/{repo}/actions/runs?per_page=1", token)
    problems: list[str] = []
    if runs_status != 200:
        problems.append(f"GET actions/runs → {_http_reason(runs_status, runs_body, token)}")
    if not _BRANCH_RE.match(branch):
        problems.append("branch padrão desconhecida para GET commits/<branch>/status")
    else:
        st_status, st_body = get(f"/repos/{repo}/commits/{branch}/status", token)
        if st_status != 200:
            problems.append(f"GET commits/{branch}/status → {_http_reason(st_status, st_body, token)}")
        else:
            sha = st_body.get("sha") if isinstance(st_body, dict) else None
            if not isinstance(sha, str) or not re.fullmatch(r"[0-9a-fA-F]{40}", sha):
                problems.append("SHA do commit padrão desconhecido para GET check-runs")
            else:
                checks_status, checks_body = get(f"/repos/{repo}/commits/{sha}/check-runs?per_page=1", token)
                if checks_status != 200:
                    problems.append(f"GET commits/{sha}/check-runs → {_http_reason(checks_status, checks_body, token)}")
    result["github_checks_read"] = {
        "ok": not problems,
        "detail": "actions/runs, commits/status e check-runs → 200" if not problems else "; ".join(problems),
    }
    if not all(result[k]["ok"] for k in REPO_SCOPED_REQUIREMENTS):
        result["valid_until"] = _short_expiry(current)
    return result


def _repo_probe_key(profile: str, repo: str) -> str:
    return f"{profile}:{repo.lower()}"


def load_cached_repo_probe(
    hermes_root: str | Path | None,
    repo: str,
    profile: str,
    *,
    now: dt.datetime | None = None,
) -> dict[str, Any] | None:
    """Cached per-repo probe result while valid (1h); None otherwise. Never spawns anything."""
    try:
        doc = json.loads((_resolve_hermes_root(hermes_root) / REPO_PROBE_CACHE_REL).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    entry = doc.get(_repo_probe_key(profile, repo)) if isinstance(doc, dict) else None
    if not isinstance(entry, dict):
        return None
    valid_until = _parse_utc(entry.get("valid_until"))
    if valid_until is None or (now or dt.datetime.now(dt.timezone.utc)) > valid_until:
        return None
    if entry.get("checks_probe_version") != 2 and (entry.get("github_checks_read") or {}).get("ok"):
        entry["github_checks_read"] = {"ok": False, "detail": "não verificável: probe anterior não verificou a API check-runs"}
    return entry


def save_repo_probe(hermes_root: str | Path | None, result: dict[str, Any]) -> bool:
    """Persist one per-repo probe result (best-effort, atomic); expired entries are pruned. No secrets inside."""
    if hermes_root is None:
        return False
    root = Path(hermes_root)
    if not root.is_dir():
        return False
    path = root / REPO_PROBE_CACHE_REL
    now = dt.datetime.now(dt.timezone.utc)
    tmp_name: str | None = None
    try:
        try:
            doc = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            doc = {}
        if not isinstance(doc, dict):
            doc = {}
        doc = {
            k: v for k, v in doc.items()
            if isinstance(v, dict) and (_parse_utc(v.get("valid_until")) or now) >= now
        }
        doc[_repo_probe_key(str(result["profile"]), str(result["repo"]))] = result
        path.parent.mkdir(parents=True, exist_ok=True)
        fd, tmp_name = tempfile.mkstemp(prefix=".repo-probe-", dir=str(path.parent))
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(doc, fh, ensure_ascii=False)
        os.chmod(tmp_name, 0o644)
        os.replace(tmp_name, path)
        return True
    except (OSError, TypeError, ValueError, KeyError):
        if tmp_name:
            try:
                os.unlink(tmp_name)
            except OSError:
                pass
        return False


def ensure_repo_probe(
    hermes_root: str | Path | None,
    repo: str,
    profile: str,
    *,
    http_get: Callable[..., tuple[int, Any]] | None = None,
    needed: Any = None,
) -> dict[str, Any]:
    """Cached per-repo probe when fresh, otherwise probe now and cache it.

    A cached result where any `needed` requirement (default: all repo-scoped) failed is not reused,
    so a fixed credential is noticed on the next card.
    """
    cached = load_cached_repo_probe(hermes_root, repo, profile)
    wanted = [k for k in (needed or REPO_SCOPED_REQUIREMENTS) if k in REPO_SCOPED_REQUIREMENTS]
    if cached is not None and all((cached.get(k) or {}).get("ok") for k in wanted):
        return cached
    result = probe_repo_github(repo, profile, hermes_root, http_get=http_get)
    save_repo_probe(hermes_root, result)
    return result


# -- readiness ---------------------------------------------------------------------------------------

def _version_matches(found: str, wanted: str) -> bool:
    wanted_parts = [p for p in wanted.split(".") if p not in {"*", "x"}]
    found_parts = found.split(".")
    return bool(wanted_parts) and found_parts[: len(wanted_parts)] == wanted_parts


def _first_version(text: Any) -> str | None:
    m = re.search(r"\d+(?:\.\d+)*", str(text or ""))
    return m.group(0) if m else None


def _check_toolchain(name: str, wanted: str, caps: dict[str, Any]) -> tuple[bool, str]:
    runtime_key = _TOOLCHAIN_ALIASES.get(name, name)
    worker = caps.get("worker_toolchains")
    if isinstance(worker, dict):
        if not worker.get("ok"):
            return False, f"worker probe failed: {worker.get('detail', 'unavailable')}"
        if runtime_key == "dotnet":
            nuget = (worker.get("build_caches") or {}).get("NUGET_PACKAGES", {})
            if not nuget.get("ok"):
                return False, f"NuGet cache not writable: {nuget.get('detail', 'not verified')}"
    runtimes = caps.get("runtimes") if isinstance(caps.get("runtimes"), dict) else {}
    rt = runtimes.get(runtime_key)
    sdks = [str(v) for v in (caps.get("dotnet_sdks") or [])] if runtime_key == "dotnet" else []
    mise = caps.get("mise_toolchains") if isinstance(caps.get("mise_toolchains"), dict) else {}
    installed = [str(v) for v in ((mise.get("installed") or {}).get(runtime_key) or [])]
    installable = runtime_key in _MISE_INSTALLABLE and bool(mise.get("installable"))
    if not isinstance(rt, dict) and not sdks and not installed and not installable:
        return False, f"não verificável: o probe do executor não cobre o toolchain `{name}`"
    if any(_version_matches(v, wanted) for v in sdks):
        return True, f"SDK {name} {wanted} presente ({', '.join(sdks)})"
    found = _first_version(rt.get("version")) if isinstance(rt, dict) and rt.get("available") else None
    if found and _version_matches(found, wanted):
        return True, f"{name} {found} presente"
    cached = next((v for v in installed if _version_matches(v, wanted)), None)
    if cached:
        return True, f"{name} {cached} instalado no cache compartilhado de toolchains (ativar com `mise exec`/`mise use`)"
    if installable:
        active = f"ativo: {found}" if found else "nenhuma versão ativa"
        return True, (
            f"{name} {wanted} instalável sob demanda via mise ({active}; mise disponível e toolchains gravável); "
            "instalar com flock em `.install.lock`"
        )
    if found:
        extra = f"; SDKs instalados: {', '.join(sdks)}" if sdks else ""
        return False, f"toolchain `{name}` na versão {found}, requerida {wanted}{extra}"
    if sdks:
        return False, f"toolchain `{name}` {wanted} ausente; SDKs instalados: {', '.join(sdks)}"
    return False, f"toolchain `{name}` ausente no executor (requerido {wanted})"


def evaluate_card_readiness(
    requires: list[str] | None,
    capabilities: dict[str, Any] | None,
    *,
    repo_probe: dict[str, Any] | None = None,
    now: dt.datetime | None = None,
) -> dict[str, Any]:
    """Map card requirements to proof: the executor capability report and the per-repo GitHub probe.

    A requirement that cannot be proven is `missing` with reason 'não verificável' (never assumed):
    `github_write`/`github_checks_read`/`network_github` need `repo_probe` (from `probe_repo_github`),
    `writable_workspace`/`toolchain:*` need the capability report.
    `ci_integration` is satisfied by GitHub Actions evidence on the PR head SHA, never by a local capability.
    """
    report = capabilities if isinstance(capabilities, dict) else None
    caps: dict[str, Any] = {}
    if report is not None:
        inner = report.get("capabilities")
        caps = inner if isinstance(inner, dict) else report

    missing: list[dict[str, str]] = []
    ci_evidence: list[dict[str, str]] = []
    satisfied: list[dict[str, str]] = []

    def fail(req: str, reason: str) -> None:
        missing.append({"requirement": req, "reason": reason})

    for req in requires or []:
        if req == "ci_integration":
            ci_evidence.append({
                "requirement": req,
                "evidence": "checks do GitHub Actions no head SHA do PR (o reviewer exige checks verdes)",
            })
            continue
        if req in REPO_SCOPED_REQUIREMENTS:
            proof = repo_probe.get(req) if isinstance(repo_probe, dict) else None
            if not isinstance(proof, dict):
                fail(req, "não verificável: sem probe GitHub do repositório")
            elif proof.get("ok"):
                satisfied.append({"requirement": req, "evidence": str(proof.get("detail") or "ok")})
            else:
                fail(req, str(proof.get("detail") or "sem detalhe"))
            continue
        if not caps:
            fail(req, "não verificável: sem relatório de capacidades do executor")
            continue
        if req == "writable_workspace":
            probe = caps.get("workspaces_writable")
            if not isinstance(probe, dict):
                fail(req, "não verificável: o probe não reporta escrita no workspace")
            elif probe.get("ok"):
                satisfied.append({"requirement": req, "evidence": str(probe.get("path") or "workspace gravável")})
            else:
                fail(req, f"workspace não gravável: {probe.get('detail') or 'sem detalhe'}")
        else:
            m = _TOOLCHAIN_RE.match(req)
            if not m:
                fail(req, "requisito desconhecido (fora do vocabulário)")
                continue
            ok, detail = _check_toolchain(m.group(1), m.group(2), caps)
            if ok:
                satisfied.append({"requirement": req, "evidence": detail})
            else:
                fail(req, detail)

    return {
        "ready": not missing,
        "missing": missing,
        "satisfied": satisfied,
        "ci_evidence": ci_evidence,
        "report_verified_at": (report or {}).get("verified_at"),
        "repo_probe_verified_at": (repo_probe or {}).get("verified_at"),
        "checked_at": (now or dt.datetime.now(dt.timezone.utc)).strftime("%Y-%m-%dT%H:%M:%SZ"),
    }


# -- lint ---------------------------------------------------------------------------------------------

def normalize_repo_ref(value: Any) -> str | None:
    """`owner/repo` from an exact slug or a github.com repo/PR URL; None for anything else (e.g. `local-only`)."""
    text = str(value or "").strip()
    if not text:
        return None
    if re.fullmatch(r"[A-Za-z0-9-]+/[A-Za-z0-9._-]+", text):
        return text
    m = _GH_URL_REPO_RE.search(text)
    if m:
        slug = m.group(1)
        return slug[:-4] if slug.endswith(".git") else slug
    return None


def lint_card(
    title: str | None,
    body: str | None,
    assignee: str | None,
    policy: Any = None,
    profile_config: dict[str, Any] | None = None,
    *,
    repo: str | None = None,
    contract: dict[str, Any] | None = None,
    track: str | None = None,
    risk: str | None = None,
) -> dict[str, list[str]]:
    """Structural checks for engineer/reviewer cards. Returns `{errors, warnings}` (pt-BR messages).

    Only structure is validated: a target `repo` (card field / `completion_contract` / `Repo:` line), a known
    DevSecOps track and risk class when given, and the declared `Requisitos de execução:` vocabulary.
    No prose-vocabulary linting: the repository contract (`mise.toml`/`Makefile`/`AGENTS.md`) and the
    policy engine on the PR diff are the authorities. `policy`/`profile_config` are accepted for API compatibility.
    """
    errors: list[str] = []
    warnings: list[str] = []
    who = str(assignee or "").strip()
    if who not in CARD_ASSIGNEES:
        return {"errors": errors, "warnings": warnings}
    body_s = str(body or "")

    repos = {m.group(1) for m in _REPO_LINE_RE.finditer(body_s)} | {m.group(1) for m in _GH_URL_REPO_RE.finditer(body_s)}
    declared_repo = str(repo or "").strip() or next(iter(sorted(repos)), "")
    if not declared_repo:
        errors.append("repositório ausente: informe `Repo: owner/repo` no corpo do cartão")
    if track is not None and str(track).strip() and str(track).strip() not in DEVSECOPS_TRACKS:
        errors.append(f"trilha DevSecOps desconhecida: `{track}` (válidas: {', '.join(DEVSECOPS_TRACKS)})")
    if risk is not None and str(risk).strip() and str(risk).strip() not in RISK_CLASSES:
        errors.append(f"classe de risco desconhecida: `{risk}` (válidas: {', '.join(RISK_CLASSES)})")

    parsed = parse_card_requirements(body_s, contract)
    for tok in parsed["invalid"]:
        errors.append(f"requisito de execução inválido: `{tok}` (vocabulário: {', '.join(REQUIRES_VOCABULARY)})")
    warnings.extend(f"requisito normalizado: {n}" for n in parsed["notes"])
    return {"errors": errors, "warnings": warnings}


def evaluate_card(
    *,
    title: str | None,
    body: str | None,
    assignee: str | None,
    repo: str | None = None,
    policy: Any = None,
    profile_config: dict[str, Any] | None = None,
    capabilities: dict[str, Any] | None = None,
    contract: dict[str, Any] | None = None,
    hermes_root: str | Path | None = None,
    probe_repo: bool = False,
    http_get: Callable[..., tuple[int, Any]] | None = None,
    track: str | None = None,
    risk: str | None = None,
) -> dict[str, Any]:
    """Structural checks plus readiness for one card.

    Local requirements (`writable_workspace`, `toolchain:*`) are evaluated only when `capabilities` is given.
    Repo-scoped GitHub requirements use the per-repo probe of the assignee profile: the cached result, plus a
    fresh probe when `probe_repo=True`. With neither available they are not evaluated (guards never block on them).
    """
    lint = lint_card(
        title, body, assignee, policy=policy, profile_config=profile_config, repo=repo, contract=contract, track=track, risk=risk
    )
    who = str(assignee or "")
    requires = parse_card_requirements(body, contract)["requires"] if who in CARD_ASSIGNEES else []

    declared_repo = str(repo or "").strip()
    if not declared_repo:
        found = _REPO_LINE_RE.search(str(body or "")) or _GH_URL_REPO_RE.search(str(body or ""))
        declared_repo = found.group(1) if found else ""
    repo_probe: dict[str, Any] | None = None
    repo_needed = [r for r in requires if r in REPO_SCOPED_REQUIREMENTS]
    if declared_repo and repo_needed:
        if probe_repo:
            repo_probe = ensure_repo_probe(hermes_root, declared_repo, who, http_get=http_get, needed=repo_needed)
        else:
            repo_probe = load_cached_repo_probe(hermes_root, declared_repo, who)

    evaluable = [
        r for r in requires
        if (r in REPO_SCOPED_REQUIREMENTS and repo_probe is not None)
        or (r not in REPO_SCOPED_REQUIREMENTS and r != "ci_integration" and capabilities is not None)
        or r == "ci_integration"
    ]
    readiness = evaluate_card_readiness(evaluable, capabilities, repo_probe=repo_probe) if evaluable else None
    problems = list(lint["errors"])
    if readiness:
        problems.extend(f"requisito `{m['requirement']}` indisponível no executor: {m['reason']}" for m in readiness["missing"])
    return {
        "ok": not problems,
        "errors": lint["errors"],
        "warnings": lint["warnings"],
        "requires": requires,
        "readiness": readiness,
        "problems": problems,
    }


def format_card_problems(problems: list[str], *, title: str | None = None) -> str:
    """pt-BR message: what is missing and what to do."""
    head = f"cartão{f' `{title}`' if title else ''} não pode ser criado — o executor não conseguiria concluí-lo:"
    return head + "\n" + "\n".join(f"- {p}" for p in problems) + "\n" + CARD_GUIDANCE
