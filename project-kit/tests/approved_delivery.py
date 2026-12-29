import base64
import hashlib
import importlib.util
import json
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
            f"{base}/commits/{self.sha}/pulls?per_page=100": json.dumps([[self.pull]]),
            f"{base}/pulls/21/reviews?per_page=100": json.dumps([[self.review]]),
            f"{run}/attempts/1/jobs?per_page=100": json.dumps({"total_count": 1, "jobs": [self.job]}),
            f"{base}/actions/jobs/45/logs": self.log,
        }
        with patch.object(signer, "gh", side_effect=lambda endpoint, *options: responses[endpoint]):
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


if __name__ == "__main__":
    unittest.main()
