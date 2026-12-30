import json
import os
import shutil
import subprocess
import sys
import tempfile
from concurrent.futures import ThreadPoolExecutor
from copy import deepcopy
from pathlib import Path
from textwrap import dedent

KIT = Path(__file__).resolve().parents[1]
VALIDATE = ("uv", "run", "--no-project", "--script", str(KIT / "schema/validate.py"), "--json", ".")


def run(project, *command, env=None):
    return subprocess.run(
        command,
        cwd=project,
        env={
            **os.environ,
            "MISE_TRUSTED_CONFIG_PATHS": str(project),
            "MISE_OVERRIDE_CONFIG_FILENAMES": "mise.toml",
            **(env or {}),
        },
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        timeout=900,
    )


def require(result, code=0, message=""):
    if result.returncode != code or message not in result.stdout:
        raise RuntimeError(
            f"{' '.join(result.args)} exited {result.returncode}; "
            f"expected {code} and {message!r}\n{result.stdout}"
        )


def check_example(project):
    contract = run(project, *VALIDATE)
    require(contract)
    require(run(project, "mise", "install"))
    verify = run(project, "mise", "run", "verify")
    require(verify)
    print(f"{project.name}: valid contract and passing verify\n{verify.stdout}", flush=True)
    # uv may print install notices first on a cold cache: the contract is the last line.
    contract = json.loads(contract.stdout.strip().splitlines()[-1])
    if contract["integration"]:
        integration = run(project, "mise", "run", "verify:integration")
        require(integration, message="received reindex")
        print(f"{project.name}: passed verify:integration with both images", flush=True)
    return contract


def check_negative(project):
    manifest = project / "factory.yaml"
    manifest.write_text("kind: invalid\ndelivery: none\n")
    require(run(project, *VALIDATE), 1, "'invalid' is not one of")
    print("invalid factory.yaml: validator exited 1")

    shutil.copyfile(KIT / "examples/python/factory.yaml", manifest)
    tests = project / "test_app.py"
    tests.write_text(tests.read_text().replace("(200,", "(201,"))
    require(run(project, "mise", "run", "verify"), 1, "FAIL: test_health")
    print("broken health assertion: mise run verify exited 1")


def check_images(project, outside, contract):
    manifest = project / "factory.yaml"
    original = manifest.read_text()
    images = [
        {key: image[key] for key in ("name", "context", "dockerfile")}
        for image in contract["images"]
    ]
    base = {"kind": "service", "delivery": "compose", "images": images}
    (outside / "Dockerfile").touch()
    (project / "external").symlink_to(outside, target_is_directory=True)

    for field, value, error in (
        ("name", "api", "image names must be unique"),
        ("name", "Bad/Name", "does not match"),
        ("dockerfile", "../Dockerfile", "does not match"),
        ("dockerfile", str(outside / "Dockerfile"), "does not match"),
        ("dockerfile", "external/Dockerfile", "must stay inside the project"),
        ("dockerfile", "services/api", "must be a regular file"),
        ("dockerfile", "services/worker/missing", "must be a regular file"),
        ("context", "../", "is not valid under any of the given schemas"),
        ("context", "external", "must stay inside the project"),
        ("context", "services/api/Dockerfile", "must be a directory"),
    ):
        invalid = deepcopy(base)
        invalid["images"][1][field] = value
        manifest.write_text(json.dumps(invalid))
        require(run(project, *VALIDATE), 1, error)

    for invalid, error in (
        (dict(base, images=[]), "should be non-empty"),
        (dict(base, images=[{"name": "api", "dockerfile": "services/api/Dockerfile"}]), "'context' is a required property"),
        (dict(base, delivery="none"), "'compose' was expected"),
        ({key: value for key, value in base.items() if key != "images"}, "regular file: Dockerfile"),
    ):
        manifest.write_text(json.dumps(invalid))
        require(run(project, *VALIDATE), 1, error)
    manifest.write_text(original)
    print("image validation rejected duplicate, malformed, missing and escaping inputs")


def check_codeowners(project):
    codeowners = project / ".github/CODEOWNERS"
    original = codeowners.read_text()
    codeowners.unlink()
    require(run(project, *VALIDATE), 1, ".github/CODEOWNERS must be a regular repository file")
    for rule in original.splitlines():
        if rule and not rule.startswith("#"):
            codeowners.write_text(original.replace(rule + "\n", ""))
            require(run(project, *VALIDATE), 1, rule.split()[0])
    for override, error in (
        ("/.github/workflows/", "one @user or @org/team"),
        ("/.github/workflows/ @example-org/agents", "final rules must cover"),
        ("/.github/workflows/ @example-org/agents#invalid", "one @user or @org/team"),
    ):
        codeowners.write_text(original + override + "\n")
        require(run(project, *VALIDATE), 1, error)
    codeowners.write_text("* @example-org/factory-owners\n")
    require(run(project, *VALIDATE))
    codeowners.write_text(original)
    print("CODEOWNERS validation rejected missing and overridden protections")


def check_mise_sensitive_warning(project):
    manifest = project / "factory.yaml"
    codeowners = project / ".github/CODEOWNERS"
    original_manifest = manifest.read_text()
    original_codeowners = codeowners.read_text()
    try:
        without_mise = subprocess.run(
            VALIDATE, cwd=project, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120
        )
        if without_mise.returncode != 0:
            raise RuntimeError(f"validate.py failed without mise.toml in sensitive_paths: {without_mise.stderr}")
        json.loads(without_mise.stdout.strip().splitlines()[-1])
        if "mise.toml is not listed in sensitive_paths" not in without_mise.stderr:
            raise RuntimeError(f"expected mise.toml warning on stderr, got: {without_mise.stderr!r}")

        manifest.write_text(original_manifest + "  - mise.toml\n")
        codeowners.write_text(original_codeowners + "/mise.toml @example-org/factory-owners\n")
        with_mise = subprocess.run(
            VALIDATE, cwd=project, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120
        )
        if with_mise.returncode != 0:
            raise RuntimeError(f"validate.py failed with mise.toml in sensitive_paths: {with_mise.stderr}")
        json.loads(with_mise.stdout.strip().splitlines()[-1])
        if "mise.toml is not listed in sensitive_paths" in with_mise.stderr:
            raise RuntimeError(f"unexpected mise.toml warning on stderr: {with_mise.stderr!r}")
    finally:
        manifest.write_text(original_manifest)
        codeowners.write_text(original_codeowners)
    print("validator warned without failing when mise.toml is omitted from sensitive_paths")


def check_collection(root, matrix):
    artifacts = root / "artifacts"
    artifacts.mkdir()
    output = root / "images.json"
    repository = "example-org/project"
    expected = {
        "api": f"ghcr.io/{repository}/api@sha256:" + "a" * 64,
        "worker": f"ghcr.io/{repository}/worker@sha256:" + "b" * 64,
    }
    command = (
        sys.executable, str(KIT / "delivery/collect.py"), str(artifacts), repository,
        json.dumps(matrix), str(output),
    )
    def write_artifact(name, ref):
        directory = artifacts / f"factory-image-{name}"
        directory.mkdir(exist_ok=True)
        (directory / f"{directory.name}.txt").write_text(ref + "\n")

    for name, ref in expected.items():
        write_artifact(name, ref)
    collected = run(root, *command)
    require(collected)
    if json.loads(collected.stdout) != expected or json.loads(output.read_text()) != expected:
        raise RuntimeError("compose image collection lost a digest")
    write_artifact("worker", expected["api"])
    require(run(root, *command), 1, "does not contain a valid digest")
    impostor = artifacts / "factory-image-impostor"
    impostor.mkdir()
    (impostor / "factory-image-worker.txt").write_text(expected["worker"] + "\n")
    require(run(root, *command), 1, "extra: factory-image-impostor")
    shutil.rmtree(impostor)
    shutil.rmtree(artifacts / "factory-image-worker")
    require(run(root, *command), 1, "missing: factory-image-worker")
    shutil.rmtree(artifacts / "factory-image-api")
    default_ref = f"ghcr.io/{repository}@sha256:" + "c" * 64
    (artifacts / "factory-image-app.txt").write_text(default_ref + "\n")
    single = [{"name": "app", "repository_suffix": ""}]
    collected = run(root, *command[:4], json.dumps(single), str(output))
    require(collected, message=default_ref)
    print("digest collection preserved both references and rejected wrong and missing references")


def check_integration_gate(project):
    workflow = (KIT / "workflows/verify.yml").read_text()
    gate = dedent(workflow.rsplit("        run: |\n", 1)[1])
    checks_passed = {"CONTRACT": "success", "UNIT": "success"}
    for exists, result, exit_code in (
        ("false", "skipped", 0),
        ("true", "skipped", 1),
        ("true", "success", 0),
        ("true", "failure", 1),
    ):
        require(
            run(project, "bash", "-eo", "pipefail", "-c", gate,
                env={**checks_passed, "HAS_INTEGRATION": exists, "INTEGRATION": result}),
            exit_code,
        )

    api = project / "services/api/api.py"
    api.write_text(api.read_text().replace('b"reindex\\n"', 'b"unknown\\n"'))
    require(run(project, "mise", "run", "verify:integration"), 1, "unexpected job: unknown")
    print("failed Docker integration returned 1 and the required gate rejected it")


def main():
    examples = sorted(path for path in (KIT / "examples").iterdir() if path.is_dir())
    if len(examples) < 6:
        raise SystemExit("Expected at least six project examples")
    with tempfile.TemporaryDirectory(prefix="factory-examples-") as tmp:
        projects = [shutil.copytree(example, Path(tmp) / example.name) for example in examples]
        with ThreadPoolExecutor(max_workers=3) as pool:
            contracts = dict(zip((project.name for project in projects), pool.map(check_example, projects)))
        default = {"name": "app", "dockerfile": "Dockerfile", "context": ".", "repository_suffix": ""}
        if contracts["python"]["images"] != [default] or contracts["python"]["integration"]:
            raise RuntimeError("defaults changed for a project without images or integration")
        multi = Path(tmp) / "multi-image"
        outside = Path(tmp) / "outside-project"
        outside.mkdir()
        check_images(multi, outside, contracts["multi-image"])
        check_codeowners(multi)
        check_mise_sensitive_warning(multi)
        check_collection(outside, contracts["multi-image"]["images"])
        check_integration_gate(multi)
        check_negative(Path(tmp) / "python")


if __name__ == "__main__":
    main()
