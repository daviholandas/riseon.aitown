import re
import unittest
from pathlib import Path

KIT = Path(__file__).resolve().parents[1]
DELIVERY_WORKFLOW = KIT / "workflows" / "delivery.yml"


def extract_job_if(workflow_text, job_name):
    pattern = rf"^  {re.escape(job_name)}:\n    if: (.+)$"
    match = re.search(pattern, workflow_text, flags=re.MULTILINE)
    if not match:
        raise AssertionError(f"Could not find job {job_name!r} if-condition in delivery.yml")
    return match.group(1).strip()


def eval_gha_if(expr, *, delivery, event_name, ref, default_branch):
    """Evaluate the subset of GitHub Actions expression syntax used in delivery.yml."""
    ctx = {
        "inputs": {"delivery": delivery},
        "github": {
            "event_name": event_name,
            "ref": ref,
            "event": {"repository": {"default_branch": default_branch}},
        },
    }

    def fmt(template, *args):
        result = template
        for idx, value in enumerate(args):
            result = result.replace(f"{{{idx}}}", str(value))
        return result

    def starts_with(value, prefix):
        return str(value).startswith(str(prefix))

    py_expr = expr.replace("&&", " and ").replace("||", " or ")
    py_expr = re.sub(r"\bstartsWith\(", "starts_with(", py_expr)
    py_expr = re.sub(r"\bformat\(", "fmt(", py_expr)
    py_expr = re.sub(
        r"\b(inputs|github)(\.[A-Za-z0-9_]+)+\b",
        lambda m: (
            f"ctx[{m.group(1)!r}]"
            + "".join(f"[{part!r}]" for part in m.group(0).split(".")[1:])
        ),
        py_expr,
    )
    return bool(eval(py_expr, {"__builtins__": {}}, {"ctx": ctx, "fmt": fmt, "starts_with": starts_with}))


class DeliveryWorkflowDefaultBranchTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        text = DELIVERY_WORKFLOW.read_text(encoding="utf-8")
        cls.compose_if = extract_job_if(text, "compose")
        cls.bundle_if = extract_job_if(text, "bundle")

    def test_compose_runs_on_non_main_default_branch(self):
        self.assertTrue(
            eval_gha_if(
                self.compose_if,
                delivery="compose",
                event_name="push",
                ref="refs/heads/trunk",
                default_branch="trunk",
            ),
            f"compose condition did not match non-main default branch: {self.compose_if}",
        )

    def test_compose_skips_main_when_default_branch_is_different(self):
        self.assertFalse(
            eval_gha_if(
                self.compose_if,
                delivery="compose",
                event_name="push",
                ref="refs/heads/main",
                default_branch="trunk",
            ),
            f"compose condition matched hardcoded main when default branch is trunk: {self.compose_if}",
        )

    def test_bundle_runs_on_non_main_default_branch_for_package(self):
        self.assertTrue(
            eval_gha_if(
                self.bundle_if,
                delivery="package",
                event_name="push",
                ref="refs/heads/trunk",
                default_branch="trunk",
            ),
            f"bundle condition did not match non-main default branch: {self.bundle_if}",
        )

    def test_bundle_skips_main_when_default_branch_is_different(self):
        self.assertFalse(
            eval_gha_if(
                self.bundle_if,
                delivery="package",
                event_name="push",
                ref="refs/heads/main",
                default_branch="trunk",
            ),
            f"bundle condition matched hardcoded main when default branch is trunk: {self.bundle_if}",
        )

    def test_main_and_version_tags_still_work(self):
        self.assertTrue(
            eval_gha_if(self.compose_if, delivery="compose", event_name="push", ref="refs/heads/main", default_branch="main")
        )
        self.assertTrue(
            eval_gha_if(self.compose_if, delivery="compose", event_name="push", ref="refs/tags/v1.0.0", default_branch="trunk")
        )
        self.assertTrue(
            eval_gha_if(self.bundle_if, delivery="release", event_name="push", ref="refs/tags/v1.0.0", default_branch="trunk")
        )
        self.assertFalse(
            eval_gha_if(self.bundle_if, delivery="release", event_name="push", ref="refs/heads/trunk", default_branch="trunk")
        )
        self.assertFalse(
            eval_gha_if(self.compose_if, delivery="compose", event_name="pull_request", ref="refs/heads/trunk", default_branch="trunk")
        )


if __name__ == "__main__":
    unittest.main()
