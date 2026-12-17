"""Onboarding must fail before creating or dispatching cards for an unusable destination."""
import pytest
from plugin import boards


@pytest.mark.parametrize("reason", ["destination is empty", "default branch is not protected", "source API unavailable"])
def test_unusable_onboarding_target_never_reaches_kanban(monkeypatch, tmp_path, reason):
    monkeypatch.setattr(boards.fp, "forge_provider_name", lambda: "forgejo")
    monkeypatch.setattr(boards, "load_panel_config", lambda ctx: {
        "workflow_templates": [{"id": "repo-onboarding", "steps": [{"id": "onboard", "title": "Onboard", "assignee": "engineer"}]}],
    })
    checked = []
    def verify(repo):
        checked.append(repo)
        raise ValueError(reason)
    def forbidden(*args, **kwargs):
        pytest.fail("An unusable repository must not reach Kanban or dispatch")
    monkeypatch.setattr(boards, "verify_onboarding_target", verify)
    monkeypatch.setattr(boards, "_kanban", forbidden)
    monkeypatch.setattr(boards, "_read_dispatcher_config", forbidden)
    with pytest.raises(ValueError, match=reason):
        boards.launch_workflow(boards.FactoryContext(hermes_root=tmp_path), template_id="repo-onboarding", summary="Onboard", repo="example/project", auto_dispatch=True)
    assert checked == ["example/project"]
