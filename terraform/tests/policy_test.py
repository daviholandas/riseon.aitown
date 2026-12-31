#!/usr/bin/env python3
"""Checks Terraform protections, import completeness and worker lifecycle safety.

The plan-level proof uses `terraform test` with mocked providers and a generated
replace plan for a bucket. No credentials are read and no API is called.
"""

from __future__ import annotations

import pathlib
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parents[1]

# Resources that exist today and must be adopted through an import block.
IMPORTED_TYPES = {
    "cloudflare_dns_record",
    "cloudflare_r2_bucket",
    "github_repository_environment",
    "github_repository_environment_deployment_policy",
    "github_repository_ruleset",
}
# New configuration only: the provider does not support importing it.
NEW_ONLY_TYPES = {"cloudflare_r2_bucket_lifecycle"}
PROTECTED_TYPES = {"cloudflare_r2_bucket"}


def terraform_blocks(text: str, keyword: str):
    for match in re.finditer(rf'^{keyword}\s+"([^"]+)"\s+"([^"]+)"\s*\{{', text, re.MULTILINE):
        start = match.end() - 1
        depth = 0
        for index in range(start, len(text)):
            if text[index] == "{":
                depth += 1
            elif text[index] == "}":
                depth -= 1
                if depth == 0:
                    yield match.group(1), match.group(2), text[start : index + 1]
                    break


def check_static() -> None:
    resources = []
    imports = set()
    for path in sorted(ROOT.glob("*.tf")):
        text = path.read_text()
        if re.search(r'^\s*provider\s+"hostinger"', text, re.MULTILINE) or "hostinger/hostinger" in text:
            raise SystemExit(f"{path.name}: Terraform must not configure the Hostinger provider")
        if re.search(r'^\s*resource\s+"hostinger_', text, re.MULTILINE):
            raise SystemExit(f"{path.name}: Terraform must not manage servers")
        if "delete_objects_transition" in text or "backup_retention_days" in text:
            raise SystemExit(f"{path.name}: backup lifecycle must not delete objects")
        for kind, name, body in terraform_blocks(text, "resource"):
            resources.append((path.name, kind, name, body))
        for block in re.finditer(r"^import\s*\{(.*?)^\}", text, re.MULTILINE | re.DOTALL):
            to = re.search(r"^\s*to\s*=\s*([a-z0-9_]+)\.([a-z0-9_]+)", block.group(1), re.MULTILINE)
            if not to:
                raise SystemExit(f"{path.name}: import block without a static to address")
            imports.add((to.group(1), to.group(2)))

    for filename, kind, name, body in resources:
        address = f"{kind}.{name}"
        if kind in IMPORTED_TYPES:
            if (kind, name) not in imports:
                raise SystemExit(f"{filename}: {address} has no import block")
        elif kind not in NEW_ONLY_TYPES:
            raise SystemExit(f"{filename}: unexpected resource {address}; classify it as imported or new-only")
        if kind in PROTECTED_TYPES and not re.search(r"prevent_destroy\s*=\s*true", body):
            raise SystemExit(f"{filename}: {address} must set prevent_destroy = true")
        if kind == "cloudflare_r2_bucket_lifecycle" and "delete_objects_transition" in body:
            raise SystemExit(f"{filename}: {address} must not delete objects")
    print("static: adopted resources have imports, buckets are protected, servers are not managed, lifecycle never deletes")


def run_replace_plan(address: str) -> None:
    # Reuse the mocked providers, variables and import overrides from the plan tests.
    external = (ROOT / "tests" / "external.tftest.hcl").read_text()
    prefix_text = external.split('run "', 1)[0]
    test_file = prefix_text + f'''
run "replace_blocked" {{
  command = plan

  plan_options {{
    replace = [{address}]
  }}
}}
'''
    base = ROOT / ".terraform"
    if not base.is_dir():
        raise SystemExit("run terraform init -backend=false before this check")
    workdir = pathlib.Path(tempfile.mkdtemp(prefix="protect-", dir=base))
    try:
        (workdir / "protect.tftest.hcl").write_text(test_file)
        relative = workdir.relative_to(ROOT)
        result = subprocess.run(
            ["terraform", "test", f"-test-directory={relative}", "-no-color"],
            cwd=ROOT,
            text=True,
            capture_output=True,
        )
    finally:
        shutil.rmtree(workdir, ignore_errors=True)
    output = result.stdout + result.stderr
    if result.returncode == 0:
        raise SystemExit(f"a replace plan for {address} was accepted; prevent_destroy is not effective")
    if "prevent_destroy" not in output:
        raise SystemExit(f"replace plan for {address} failed for another reason:\n{output}")
    print(f"plan: replacing {address} is refused by prevent_destroy")


def main() -> int:
    if shutil.which("terraform") is None:
        print("terraform is not installed", file=sys.stderr)
        return 1
    check_static()
    run_replace_plan('cloudflare_r2_bucket.backup["bright"]')
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
