import base64
import hashlib
import json
import os
import re
import subprocess
import sys
from pathlib import Path


CALLER = ".github/workflows/project.yml"
WORKFLOWS = ("verify", "security", "delivery")
RECEIPT = re.compile(r"\d{4}-\d\d-\d\dT[0-9:.]+Z FACTORY_DELIVERY_RECEIPT_V1=(\{.*\})")
SHA = re.compile(r"[a-f0-9]{40}")
REPOSITORY = re.compile(r"[a-z0-9_.-]+/[a-z0-9_.-]+")
IMAGE_NAME = re.compile(r"[a-z0-9][a-z0-9-]{0,62}")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def gh(endpoint, *options):
    return subprocess.check_output(["gh", "api", endpoint, *options], text=True)


def page(endpoint):
    return [item for batch in json.loads(gh(endpoint, "--paginate", "--slurp")) for item in batch]


def approved_merge(endpoint, sha, branch, reviewer):
    pulls = page(f"{endpoint}/commits/{sha}/pulls?per_page=100")
    for pr in pulls:
        if (
            pr.get("merge_commit_sha") != sha
            or not pr.get("merged_at")
            or pr["base"]["ref"] != branch
            or pr["base"]["repo"]["full_name"].lower() != endpoint.removeprefix("repos/")
        ):
            continue
        reviews = page(f"{endpoint}/pulls/{pr['number']}/reviews?per_page=100")
        decisions = [
            review for review in reviews
            if review["user"]["login"].lower() == reviewer.lower()
            and (review.get("submitted_at") or "") <= pr["merged_at"]
            and review["state"] in ("APPROVED", "CHANGES_REQUESTED", "DISMISSED")
        ]
        if decisions:
            latest = max(decisions, key=lambda review: (review.get("submitted_at") or "", review["id"]))
            if latest["state"] == "APPROVED" and latest["commit_id"] == pr["head"]["sha"]:
                return
    raise ValueError("the commit has no merged default-branch PR approved at its final head by the trusted reviewer")


def verified_images(repo, run_id, signer_repo, allowlist):
    require(REPOSITORY.fullmatch(repo) and repo in allowlist, "repository is outside the signing allowlist")
    require(re.fullmatch(r"[1-9][0-9]{0,19}", run_id), "expected a numeric workflow run ID")
    policy = allowlist[repo]
    endpoint = f"repos/{repo}"
    metadata = json.loads(gh(endpoint))
    branch = metadata["default_branch"]
    require(metadata["private"] and metadata["full_name"].lower() == repo, "expected the allowed private source")

    run_endpoint = f"{endpoint}/actions/runs/{run_id}"
    run = json.loads(gh(run_endpoint))
    sha = run["head_sha"]
    require(
        run["id"] == int(run_id)
        and run["event"] == "push"
        and run["status"] == "completed"
        and run["conclusion"] == "success"
        and run["run_attempt"] == 1
        and run["head_branch"] == branch
        and run["path"] == CALLER
        and run["repository"]["id"] == metadata["id"]
        and (run.get("head_repository") or {}).get("id") == metadata["id"]
        and SHA.fullmatch(sha),
        "expected a successful first-attempt push run of the approved caller on its default branch",
    )
    pin = policy["workflow_sha"]
    require(SHA.fullmatch(pin), "invalid Factory CI workflow pin")
    required_workflows = {(f"{signer_repo}/.github/workflows/{name}.yml@{pin}".lower(), pin) for name in WORKFLOWS}
    actual_workflows = {(workflow["path"].lower(), workflow["sha"]) for workflow in run["referenced_workflows"]}
    require(actual_workflows == required_workflows, "run did not call the three approved workflow revisions")
    caller = json.loads(gh(f"{endpoint}/contents/{CALLER}?ref={sha}"))
    content = base64.b64decode("".join(caller["content"].splitlines()), validate=True)
    require(hashlib.sha256(content).hexdigest() == policy["caller_sha256"], "caller bytes differ from the approved workflow")
    approved_merge(endpoint, sha, branch, policy["reviewer"])

    jobs = json.loads(gh(f"{run_endpoint}/attempts/1/jobs?per_page=100"))
    receivers = [job for job in jobs["jobs"] if job["name"] == "delivery / collect"]
    require(jobs["total_count"] <= 100 and len(receivers) == 1, "expected one trusted delivery collector")
    collector = receivers[0]
    require(
        collector["conclusion"] == "success"
        and collector["head_sha"] == sha
        and any(step["name"] == "Record delivery receipt" and step["conclusion"] == "success"
                for step in collector["steps"]),
        "the trusted collector did not record a successful receipt",
    )
    logs = gh(f"{endpoint}/actions/jobs/{int(collector['id'])}/logs", "--allow-escape-sequences")
    receipts = [match[1] for line in logs.split("\n") if (match := RECEIPT.fullmatch(line.rstrip("\r")))]
    require(len(receipts) == 1, "expected exactly one delivery receipt in the trusted job log")
    images = json.loads(receipts[0])
    packages = policy["images"]
    require(isinstance(images, dict) and bool(packages) and images.keys() == packages.keys(), "unapproved image set")
    for name, suffix in packages.items():
        require(IMAGE_NAME.fullmatch(name) and (suffix == f"/{name}" or name == "app" and suffix == ""),
                "invalid package mapping in the signing allowlist")
        pattern = re.escape(f"ghcr.io/{repo}{suffix}") + r"@sha256:[a-f0-9]{64}"
        require(isinstance(images[name], str) and re.fullmatch(pattern, images[name]), "image outside the allowed package")
    return list(images.values())


def main():
    try:
        repo, run_id = sys.argv[1:]
        allowlist = json.loads(Path(__file__).with_name("projects.json").read_text())
        images = verified_images(repo.lower(), run_id, os.environ["GITHUB_REPOSITORY"], allowlist)
        print(json.dumps(images, separators=(",", ":")))
    except (KeyError, TypeError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit(f"Signing request refused: {error}")


if __name__ == "__main__":
    main()
