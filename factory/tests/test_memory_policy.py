"""Memory provenance, quarantine, promotion and TTL."""
from __future__ import annotations

import datetime as dt
import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(REPO))

from plugin import guards, memory_policy as mp  # noqa: E402

T0 = dt.datetime(2026, 1, 15, 12, tzinfo=dt.timezone.utc)


@pytest.fixture(autouse=True)
def iso(tmp_path, monkeypatch):
    monkeypatch.setenv("AITOWN_MEMORY_LEDGER", str(tmp_path / "q.jsonl"))
    monkeypatch.setenv("AITOWN_BUDGET_STATE", str(tmp_path / "b.json"))
    monkeypatch.setenv("RISEON_HERMES_ROOT", str(tmp_path))
    mp.reset_taint()
    mp.set_clock(lambda: T0)
    yield tmp_path / "q.jsonl"
    mp.set_clock(None)
    mp.reset_taint()


def write(content, session="s", profile="architect-lead"):
    return guards.check_tool_call("fact_store", {"action": "add", "content": content}, profile=profile, session_key=session)


def test_missing_or_unknown_source_is_blocked():
    assert write("plain")["action"] == "block"
    assert write("[prov source=telepathy card=1] x")["action"] == "block"


def test_trusted_write_is_stamped():
    d = write("[prov source=operator card=t1] fact")
    assert d["action"] == "modify"
    assert "profile=architect-lead" in d["args"]["content"] and "ts=2026-01-15T12:00:00Z" in d["args"]["content"]
    assert d["args"]["content"].endswith("fact")


@pytest.mark.parametrize("src", ["forge", "web", "mcp"])
def test_untrusted_sources_are_quarantined_not_stored(src, iso):
    d = write(f"[prov source={src} card=t1] hostile")
    assert d["action"] == "block" and "quarantined" in d["message"]
    rec = mp.list_entries(iso, "quarantined")[0]
    assert rec["source"] == src and rec["expires_at"].startswith("2026-02-14")


def test_taint_forces_quarantine_even_for_operator_source():
    guards.check_tool_call("web_search", {"query": "x"}, profile="architect-lead", session_key="s")
    assert "tainted" in write("[prov source=operator card=t1] laundered")["message"]
    assert write("[prov source=operator card=t1] fine", session="other")["action"] == "modify"


def test_mcp_tool_prefix_taints():
    guards.check_tool_call("mcp_github_get_issue", {}, profile="architect-lead", session_key="s")
    assert write("[prov source=agent card=t1] x")["action"] == "block"


def test_promotion_flow_exact_content_and_ttl(iso):
    write("[prov source=web card=t1] Library needs flag")
    eid = mp.list_entries(iso)[0]["id"]
    # not promoted yet
    assert "not promoted" in write(f"[prov source=web card=t1 quarantine={eid}] Library needs flag")["message"]
    mp.promote(iso, eid, now=T0)
    ok = write(f"[prov source=web card=t1 quarantine={eid}] Library needs flag")
    assert ok["action"] == "modify" and "promoted=operator" in ok["args"]["content"] and "exp=2026-02-14" in ok["args"]["content"]
    assert "differs" in write(f"[prov source=web card=t1 quarantine={eid}] Library needs flag plus more")["message"]
    # promoted entries past the TTL are reported for removal
    assert mp.expire(iso, T0 + dt.timedelta(days=31)) == [eid]


def test_unpromoted_entry_expires_and_cannot_be_promoted(iso):
    write("[prov source=mcp card=t1] x")
    eid = mp.list_entries(iso)[0]["id"]
    mp.expire(iso, T0 + dt.timedelta(days=31))
    rec = mp.list_entries(iso)[0]
    assert rec["status"] == "expired" and rec["content"] == ""
    with pytest.raises(ValueError):
        mp.promote(iso, eid, now=T0 + dt.timedelta(days=31))


def test_workers_have_no_memory_and_lead_reads_pass():
    assert write("[prov source=agent card=t1] x", profile="engineer")["action"] == "block"
    assert guards.check_tool_call("fact_store", {"action": "search", "query": "x"}, profile="engineer")["action"] == "block"
    assert guards.check_tool_call("fact_store", {"action": "search", "query": "x"}, profile="architect-lead") is None
    assert guards.check_tool_call("fact_store", {"action": "remove", "fact_id": 1}, profile="architect-lead") is None


@pytest.mark.parametrize("cmd", ["sqlite3 /var/lib/aitown/hermes-home/memory/factory_memory.db .dump",
                                 "python factory/scripts/memory_quarantine.py promote q_1",
                                 "python3 factory/scripts/memory_export.py --out /tmp/facts.md",
                                 "echo x >> memory/quarantine.jsonl"])
def test_terminal_bypass_blocked(cmd):
    assert guards.check_tool_call("terminal", {"command": cmd}, profile="architect-lead")["action"] == "block"


def test_policy_failure_defaults_to_strict(tmp_path):
    pol = mp.load_policy(tmp_path)  # no config dir
    assert pol["enabled"] and "web" in pol["untrusted_sources"]
