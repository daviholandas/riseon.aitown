"""Read-only access to the approved, digest-pinned Woodpecker CI templates bundled with `aitown-governance`.

The canonical source lives at `templates/pipelines/woodpecker/`; `TestFactoryPluginPipelineTemplatesMatchCanonical`
(Go) and `factory/tests/test_pipeline_templates.py` (Python) enforce 1:1 byte parity.
"""
from __future__ import annotations

import re
from pathlib import Path
from typing import Any

TEMPLATES_DIR = Path(__file__).resolve().parent / "pipeline_templates" / "woodpecker"
_ECOSYSTEM_RE = re.compile(r"^[a-z0-9][a-z0-9-]{0,31}$")
_IMAGE_RE = re.compile(r"^\s*image:\s*(\S+)\s*$", re.MULTILINE)
_DELIVERY_NAME = "container-delivery"
_DELIVERY_FILE = f"{_DELIVERY_NAME}.woodpecker.yaml"
_DELIVERY_TARGET = ".woodpecker/container-delivery.yaml"
_REQUIRED_CONTEXT = "ci/woodpecker/pr/security"
_CATALOG_NAME = "catalog"
_CATALOG_FILE = "catalog.yaml"
_CATALOG_IMAGE_SECTIONS = ("runtimes", "security_scanners", "services")
_CATALOG_NOTES = (
    "Compose `.woodpecker/*.yaml` from `catalog.recipes` using only the digest-pinned images listed here. "
    "Keep `labels.pool: steps`, a non-root `securityContext` on every step and service, `ports:` on every "
    "service, and all four mandatory security gates. Never use DinD or `privileged`. "
    "Paths under `.woodpecker/**` are classified as `infra`: open a Draft PR and call "
    "`kanban_block(kind=\"needs_input\")` for human merge."
)


def _read_template(filename: str) -> str:
    root = TEMPLATES_DIR.resolve()
    target = (TEMPLATES_DIR / filename).resolve()
    if target.parent != root or not target.is_file():
        raise ValueError(f"template not found: {filename}")
    return target.read_text(encoding="utf-8")


def _extract_images(content: str) -> list[str]:
    return sorted({match.group(1) for match in _IMAGE_RE.finditer(content)})


def _load_yaml(text: str) -> Any:
    """Parse YAML with PyYAML when importable, otherwise with `ruamel.yaml`.

    Hermes' own Python environment ships `ruamel.yaml` only, and `boards`/`tools`/`control_panel` import this
    module eagerly: a top-level `import yaml` makes the whole `aitown-governance` plugin fail to load, so every
    `factory_*` tool (including `factory_pipeline_template`, `factory_ci_status` and `factory_dispatch_control`)
    disappears from the runtime. Never import PyYAML at module level here.
    """
    try:
        import yaml  # type: ignore
    except ImportError:
        from ruamel.yaml import YAML  # type: ignore

        return YAML(typ="safe", pure=True).load(text)
    return yaml.safe_load(text)


def load_catalog() -> dict[str, Any]:
    """Parse the bundled catalog; a missing or malformed file raises ValueError."""
    raw = _read_template(_CATALOG_FILE)
    try:
        catalog = _load_yaml(raw)
    except Exception as exc:  # malformed YAML from PyYAML or ruamel.yaml
        raise ValueError(f"invalid {_CATALOG_FILE}: {exc}") from exc
    if not isinstance(catalog, dict):
        raise ValueError(f"invalid {_CATALOG_FILE}: expected a mapping")
    return catalog


def _extract_catalog_images(catalog: dict[str, Any]) -> list[str]:
    images: set[str] = set()
    for section in _CATALOG_IMAGE_SECTIONS:
        for entry in (catalog.get(section) or {}).values():
            image = entry.get("image") if isinstance(entry, dict) else None
            if isinstance(image, str):
                images.add(image)
    return sorted(images)


def list_ecosystems() -> list[dict[str, Any]]:
    if not TEMPLATES_DIR.is_dir():
        return []
    ecosystems: list[dict[str, Any]] = []
    for path in sorted(TEMPLATES_DIR.glob("*.woodpecker.yaml")):
        name = path.name
        if name.endswith(".security.woodpecker.yaml") or name == _DELIVERY_FILE:
            continue
        eco = name.removesuffix(".woodpecker.yaml")
        sec_file = f"{eco}.security.woodpecker.yaml"
        if not (TEMPLATES_DIR / sec_file).is_file():
            continue
        ci_text = _read_template(name)
        sec_text = _read_template(sec_file)
        ecosystems.append({
            "ecosystem": eco,
            "files": [".woodpecker/ci.yaml", ".woodpecker/security.yaml"],
            "required_status_context": _REQUIRED_CONTEXT,
            "pinned_images": sorted(set(_extract_images(ci_text)) | set(_extract_images(sec_text))),
        })
    return ecosystems


def list_templates_payload() -> dict[str, Any]:
    delivery: dict[str, Any] | None = None
    if (TEMPLATES_DIR / _DELIVERY_FILE).is_file():
        delivery = {
            "name": _DELIVERY_NAME,
            "target_path": _DELIVERY_TARGET,
            "pinned_images": _extract_images(_read_template(_DELIVERY_FILE)),
        }
    catalog_summary: dict[str, Any] | None = None
    if (TEMPLATES_DIR / _CATALOG_FILE).is_file():
        catalog = load_catalog()
        catalog_summary = {
            "name": _CATALOG_NAME,
            "runtimes": sorted(catalog.get("runtimes") or {}),
            "services": sorted(catalog.get("services") or {}),
            "recipes": sorted(catalog.get("recipes") or {}),
            "pinned_image_count": len(_extract_catalog_images(catalog)),
            "usage": f'factory_pipeline_template(ecosystem="{_CATALOG_NAME}")',
        }
    return {
        "forge": "woodpecker",
        "ecosystems": list_ecosystems(),
        "catalog": catalog_summary,
        "delivery_template": delivery,
        "usage": (
            "Call factory_pipeline_template(ecosystem='<name>') to fetch verbatim digest-pinned YAML files "
            "to install in the repository."
        ),
    }


def get_template_bundle(ecosystem: str, *, include_delivery: bool = False) -> dict[str, Any]:
    eco = (ecosystem or "").strip().lower()
    available = [item["ecosystem"] for item in list_ecosystems()]
    if (TEMPLATES_DIR / _DELIVERY_FILE).is_file():
        available.append(_DELIVERY_NAME)
    if (TEMPLATES_DIR / _CATALOG_FILE).is_file():
        available.append(_CATALOG_NAME)
    if not _ECOSYSTEM_RE.fullmatch(eco):
        raise ValueError(f"invalid ecosystem {ecosystem!r}; available: {', '.join(available)}")
    if eco not in available:
        raise ValueError(f"unknown ecosystem {eco!r}; available: {', '.join(available)}")

    if eco == _CATALOG_NAME:
        catalog = load_catalog()
        return {
            "forge": "woodpecker",
            "ecosystem": eco,
            "catalog": catalog,
            "raw_yaml": _read_template(_CATALOG_FILE),
            "pinned_images": _extract_catalog_images(catalog),
            "notes": _CATALOG_NOTES,
        }

    notes = (
        "Paths under `.woodpecker/**` are classified as `infra`: open a Draft PR and call "
        "`kanban_block(kind=\"needs_input\")` for human merge. Keep every `@sha256:` image digest "
        "and all four mandatory security gates intact."
    )
    if eco == _DELIVERY_NAME:
        content = _read_template(_DELIVERY_FILE)
        return {
            "forge": "woodpecker",
            "ecosystem": eco,
            "files": {_DELIVERY_TARGET: content},
            "pinned_images": _extract_images(content),
            "notes": notes,
        }

    ci_content = _read_template(f"{eco}.woodpecker.yaml")
    sec_content = _read_template(f"{eco}.security.woodpecker.yaml")
    files = {
        ".woodpecker/ci.yaml": ci_content,
        ".woodpecker/security.yaml": sec_content,
    }
    images = set(_extract_images(ci_content)) | set(_extract_images(sec_content))
    if include_delivery and (TEMPLATES_DIR / _DELIVERY_FILE).is_file():
        delivery_content = _read_template(_DELIVERY_FILE)
        files[_DELIVERY_TARGET] = delivery_content
        images |= set(_extract_images(delivery_content))
    return {
        "forge": "woodpecker",
        "ecosystem": eco,
        "required_status_context": _REQUIRED_CONTEXT,
        "files": files,
        "pinned_images": sorted(images),
        "notes": notes,
    }


def format_onboarding_template_note() -> str:
    ecosystems = [item["ecosystem"] for item in list_ecosystems()]
    eco_list = ", ".join(f"`{name}`" for name in ecosystems) if ecosystems else "(none)"
    return (
        "Templates CI aprovados (Woodpecker):\n"
        f"- Ecossistemas disponíveis: {eco_list} (+ opcional `{_DELIVERY_NAME}`).\n"
        "- Destinos padrão: `.woodpecker/ci.yaml`, `.woodpecker/security.yaml` "
        f"(e opcional `{_DELIVERY_TARGET}`).\n"
        "- Chame `factory_pipeline_template(ecosystem=\"<nome>\")` para obter os YAMLs literais fixados por digest "
        "e instalá-los diretamente no Draft PR (em repos `.NET` com frontend JS/TS, consulte também `node-app` "
        "para combinar o passo frontend e as regras `javascript`/`typescript` sem remover nenhum gate).\n"
        f"- Para compor workflows multi-stack (ex.: Node 22 + .NET + docs/coverage) e `services:` PSA-`restricted` "
        f"(`postgres-17`, `redis-7`, zero DinD), chame `factory_pipeline_template(ecosystem=\"{_CATALOG_NAME}\")`."
    )
