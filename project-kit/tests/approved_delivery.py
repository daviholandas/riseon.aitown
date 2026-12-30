import base64
import hashlib
import importlib.util
import json
import subprocess
import unittest
from pathlib import Path
from unittest.mock import patch


path = Path(__file__).resolve().parents[1] / "signer" / "approved_delivery.py"
spec = importlib.util.spec_from_file_location("factory_signer", path)
signer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(signer)


class ApprovedDeliveryTest(unittest.TestCase):
    repo = "example-org/project"
    factory = "example-org/factory-ci"
    pin = "a" * 40
    sha = "b" * 40
    pr_head = "c" * 40

    def setUp(self):
        self.image = f"ghcr.io/{self.repo}/api@sha256:" + "d" * 64
        self.caller = b"Reviewed project workflow fixture"
        self.policy = {self.repo: {
            "caller_sha256": hashlib.sha256(self.caller).hexdigest(),
            "workflow_sha": self.pin,
            "reviewer": "owner",
            "images": {"api": "/api"},
        }}
        self.metadata = {"id": 7, "full_name": self.repo, "private": True, "default_branch": "main"}
        self.run = {
            "id": 123, "event": "push", "status": "completed", "conclusion": "success",
            "run_attempt": 1, "head_branch": "main", "head_sha": self.sha, "path": signer.CALLER,
            "repository": {"id": 7}, "head_repository": {"id": 7},
            "referenced_workflows": [
                {"path": f"{self.factory}/.github/workflows/{name}.yml@{self.pin}", "sha": self.pin}
                for name in signer.WORKFLOWS
            ],
        }
        self.pull = {
            "merge_commit_sha": self.sha, "merged_at": "2026-01-02T00:00:00Z", "number": 21,
            "base": {"ref": "main", "repo": {"full_name": self.repo}}, "head": {"sha": self.pr_head},
        }
        self.review = {
            "user": {"login": "owner"}, "id": 2, "state": "APPROVED",
            "submitted_at": "2026-01-01T00:00:00Z", "commit_id": self.pr_head,
        }
        self.job = {
            "id": 45, "name": "delivery / collect", "head_sha": self.sha, "conclusion": "success",
            "steps": [{"name": "Record delivery receipt", "conclusion": "success"}],
        }
        self.jobs = [
            {"name": name, "conclusion": "success"}
            for name in ("verify / contract", "verify / unit", "verify / verify", "security / security",
                         "delivery / compose (api, Dockerfile, ., /api)")
        ] + [{"name": name, "conclusion": "skipped"} for name in signer.OPTIONAL_JOBS]
        self.rules = [
            {"type": "pull_request", "parameters": {}},
            {"type": "required_status_checks", "parameters": {"required_status_checks": [
                {"context": name} for name in signer.REQUIRED_CHECKS
            ]}},
        ]
        self.pulls = None
        self.prefix = "2026-01-02T01:02:03.1234567Z FACTORY_DELIVERY_RECEIPT_V1="
        self.log = self.prefix + json.dumps({"api": self.image}) + "\n"

    def approve(self, repo=None):
        base = f"repos/{self.repo}"
        run = f"{base}/actions/runs/123"
        responses = {
            base: json.dumps(self.metadata),
            run: json.dumps(self.run),
            f"{base}/contents/{signer.CALLER}?ref={self.sha}": json.dumps({
                "content": base64.b64encode(self.caller).decode(),
            }),
            f"{base}/commits/{self.sha}/pulls?per_page=100": json.dumps(
                [[self.pull] if self.pulls is None else self.pulls]),
            f"{base}/rules/branches/{self.metadata['default_branch']}?per_page=100": None if self.rules is None else json.dumps([self.rules]),
            f"{base}/pulls/21/reviews?per_page=100": json.dumps([[self.review]]),
            f"{run}/attempts/1/jobs?per_page=100": json.dumps(
                {"total_count": len(self.jobs) + 1, "jobs": [self.job, *self.jobs]}),
            f"{base}/actions/jobs/45/logs": self.log,
        }
        def gh(endpoint, *options):
            if responses[endpoint] is None:
                raise subprocess.CalledProcessError(1, "gh api")
            return responses[endpoint]

        with patch.object(signer, "gh", side_effect=gh):
            return signer.verified_images(repo or self.repo, "123", self.factory, self.policy)

    def test_approved_digest(self):
        self.assertEqual(self.approve(), [self.image])

    def test_other_repository(self):
        with self.assertRaisesRegex(ValueError, "outside the signing allowlist"):
            self.approve("example-org/other")

    def test_other_package(self):
        self.log = self.log.replace("/project/api@", "/other/api@")
        with self.assertRaisesRegex(ValueError, "outside the allowed package"):
            self.approve()

    def test_tag_and_untrusted_caller(self):
        self.run["head_branch"] = "v1"
        with self.assertRaisesRegex(ValueError, "default branch"):
            self.approve()
        self.run["head_branch"] = "main"
        self.caller += b"edited"
        with self.assertRaisesRegex(ValueError, "caller bytes differ"):
            self.approve()

    def test_wrong_workflow_revision(self):
        self.run["referenced_workflows"][2]["sha"] = "e" * 40
        with self.assertRaisesRegex(ValueError, "approved workflow revisions"):
            self.approve()

    def test_stale_review(self):
        self.review["commit_id"] = self.sha
        with self.assertRaisesRegex(ValueError, "approved at its final head"):
            self.approve()

    def test_duplicated_receipt(self):
        self.log *= 2
        with self.assertRaisesRegex(ValueError, "exactly one"):
            self.approve()

    def test_rerun(self):
        self.run["run_attempt"] = 2
        with self.assertRaisesRegex(ValueError, "first-attempt"):
            self.approve()

    def refused(self, message, repo=None):
        with self.assertRaisesRegex(ValueError, message):
            self.approve(repo)

    def without_reviewer(self):
        del self.policy[self.repo]["reviewer"]
        self.review["state"] = "DISMISSED"  # nothing about reviews counts on this path

    def test_without_reviewer(self):
        self.without_reviewer()
        self.assertEqual(self.approve(), [self.image])

    def test_direct_push(self):
        self.without_reviewer()
        self.pulls = []
        self.refused("does not come from a pull request")

    def test_pull_request_not_merged_as_this_commit(self):
        self.without_reviewer()
        for change in ({"merged_at": None}, {"merge_commit_sha": self.pr_head},
                       {"base": {"ref": "dev", "repo": {"full_name": self.repo}}},
                       {"base": {"ref": "main", "repo": {"full_name": "someone/fork"}}}):
            with self.subTest(change=change):
                self.pulls = [{**self.pull, **change}]
                self.refused("does not come from a pull request")

    def test_unprotected_branch(self):
        self.without_reviewer()
        rules = self.rules
        self.rules = []
        self.refused("requires a pull request")
        self.rules = rules[1:]
        self.refused("requires a pull request")
        self.rules = rules[:1]
        self.refused("requires the status checks: verify / verify, security / security")
        rules[1]["parameters"]["required_status_checks"].pop()
        self.rules = rules
        self.refused("requires the status checks: security / security")

    def test_rules_unreadable(self):
        self.without_reviewer()
        self.rules = None
        self.refused("protection is unproven")

    def test_empty_reviewer_is_not_no_reviewer(self):
        for value in ("", None):
            with self.subTest(value=value):
                self.policy[self.repo]["reviewer"] = value
                self.refused("invalid reviewer")

    def test_failed_or_skipped_jobs(self):
        for name in ("verify / verify", "security / security", "delivery / compose (api, Dockerfile, ., /api)"):
            for conclusion in ("failure", "cancelled", "skipped", None):
                with self.subTest(name=name, conclusion=conclusion):
                    job = next(job for job in self.jobs if job["name"] == name)
                    job["conclusion"] = conclusion
                    self.refused("did not succeed")
                    job["conclusion"] = "success"

    def test_missing_jobs(self):
        jobs = self.jobs
        for prefix, message in (("verify / verify", "no 'verify / verify' job"),
                                ("security / security", "no 'security / security' job"),
                                ("delivery / compose", "no image delivery job")):
            with self.subTest(prefix=prefix):
                self.jobs = [job for job in jobs if not job["name"].startswith(prefix)]
                self.refused(message)

    def test_public_source(self):
        self.metadata["private"] = False
        for value in (None, False, "true"):
            with self.subTest(value=value):
                self.policy[self.repo]["public"] = value
                self.refused("does not declare it")
        self.policy[self.repo]["public"] = True
        self.assertEqual(self.approve(), [self.image])
        self.without_reviewer()
        self.assertEqual(self.approve(), [self.image])

    def test_non_main_default_branch(self):
        self.metadata["default_branch"] = "trunk"
        self.run["head_branch"] = "trunk"
        self.pull["base"]["ref"] = "trunk"
        self.assertEqual(self.approve(), [self.image])
        self.without_reviewer()
        self.assertEqual(self.approve(), [self.image])


if __name__ == "__main__":
    unittest.main()
