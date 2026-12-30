# /// script
# requires-python = ">=3.11"
# dependencies = ["jsonschema==4.25.1", "PyYAML==6.0.3"]
# ///

import argparse
import json
import re
import sys
import tomllib
from pathlib import Path

import yaml
from jsonschema import Draft202012Validator, ValidationError

PROTECTED_PATTERNS = {
    "/.github/",
    "/factory.yaml",
    ".gitleaks.toml",
    ".gitleaksignore",
    ".semgrepignore",
    ".trivyignore",
    ".trivyignore.yaml",
    "trivy.yaml",
    "osv-scanner.toml",
}
OWNER = re.compile(r"@[A-Za-z0-9]+(?:-[A-Za-z0-9]+)*(?:/[A-Za-z0-9][A-Za-z0-9-]*)?")


class ManifestLoader(yaml.SafeLoader):
    def construct_mapping(self, node, deep=False):
        mapping = {}
        for key_node, value_node in node.value:
            key = self.construct_object(key_node)
            if not isinstance(key, str) or key in mapping:
                raise ValueError("factory.yaml mapping keys must be unique strings")
            mapping[key] = self.construct_object(value_node, deep=deep)
        return mapping


def check_codeowners(root, sensitive_paths):
    directory = root / ".github"
    codeowners = directory / "CODEOWNERS"
    if directory.is_symlink() or codeowners.is_symlink() or not codeowners.is_file():
        raise ValueError(".github/CODEOWNERS must be a regular repository file")
    if codeowners.stat().st_size >= 3_000_000:
        raise ValueError(".github/CODEOWNERS must be under 3 MB")

    rules = [
        fields for line in codeowners.read_text(encoding="utf-8").split("\n")
        if (fields := re.split(r"(?:^|[ \t])#", line, maxsplit=1)[0].split())
    ]
    if not rules or len(rules[-1]) != 2 or not OWNER.fullmatch(rules[-1][1]):
        raise ValueError("CODEOWNERS must end with rules assigned to one @user or @org/team")

    owner = rules[-1][1]
    covered = set()
    # GitHub uses the last matching rule. Earlier rules can never override this final group.
    for fields in reversed(rules):
        if fields[1:] != [owner]:
            break
        covered.add(fields[0])

    missing = (PROTECTED_PATTERNS | {f"/{path}" for path in sensitive_paths}) - covered
    if missing and "*" not in covered:
        raise ValueError("CODEOWNERS final rules must cover " + ", ".join(sorted(missing)))


def compose_images(root, images):
    if images is None:
        images = [{"name": "app", "dockerfile": "Dockerfile", "context": "."}]
        named_images = False
    else:
        named_images = True
    names = {image["name"] for image in images}
    if len(names) != len(images):
        raise ValueError("image names must be unique")
    for image in images:
        for field in ("dockerfile", "context"):
            relative = image[field]
            path = (root / relative).resolve()
            if not path.is_relative_to(root):
                raise ValueError(f"image {field} must stay inside the project: {relative}")
            exists = path.is_file() if field == "dockerfile" else path.is_dir()
            if not exists:
                kind = "regular file" if field == "dockerfile" else "directory"
                raise ValueError(f"image {field} must be a {kind}: {relative}")
        image["repository_suffix"] = f"/{image['name']}" if named_images else ""
    return images


def validate(root):
    root = root.resolve()
    for name in ("factory.yaml", "mise.toml", "AGENTS.md"):
        path = root / name
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"{name} must be a regular file at the project root")
    specs = root / "specs"
    if specs.is_symlink() or not specs.is_dir():
        raise ValueError("specs/ must be a directory at the project root")

    schema = Path(__file__).with_name("factory.schema.json")
    manifest = yaml.load((root / "factory.yaml").read_text(encoding="utf-8"), Loader=ManifestLoader)
    Draft202012Validator(json.loads(schema.read_text(encoding="utf-8"))).validate(manifest)
    sensitive_paths = manifest.get("sensitive_paths", [])
    check_codeowners(root, sensitive_paths)
    if "mise.toml" not in sensitive_paths:
        print(
            "Warning: mise.toml is not listed in sensitive_paths; add it to protect verify from weakening without owner review.",
            file=sys.stderr,
            flush=True,
        )

    with (root / "mise.toml").open("rb") as config:
        mise = tomllib.load(config)
    if not isinstance(mise.get("tasks"), dict) or "verify" not in mise["tasks"]:
        raise ValueError("mise.toml must define tasks.verify")
    if manifest["delivery"] in ("release", "package") and "bundle" not in mise["tasks"]:
        raise ValueError("mise.toml must define tasks.bundle for release or package delivery")
    delivery = manifest["delivery"]
    return {
        "delivery": delivery,
        "images": compose_images(root, manifest.get("images")) if delivery == "compose" else [],
        "integration": "verify:integration" in mise["tasks"],
    }


def main():
    parser = argparse.ArgumentParser(description="Validate a Factory v2 project and print its delivery mode.")
    parser.add_argument("--json", action="store_true", help="Print the full validated CI contract")
    parser.add_argument("project", type=Path)
    args = parser.parse_args()
    try:
        contract = validate(args.project)
    except (OSError, RuntimeError, ValueError, ValidationError, yaml.YAMLError) as error:
        print(f"Invalid project contract: {error}", file=sys.stderr)
        return 1
    print(json.dumps(contract, separators=(",", ":")) if args.json else contract["delivery"])
    return 0


if __name__ == "__main__":
    sys.exit(main())
