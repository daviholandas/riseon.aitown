"""Factory defect routing: stable fingerprints, one defect card per cause, circuit breaker and observer hooks."""
from __future__ import annotations

import sys
import threading
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
if str(REPO) not in sys.path:
    sys.path.insert(0, str(REPO))

import plugin as governance_plugin  # noqa: E402
from plugin import control_panel as cp  # noqa: E402
from plugin import gates_and_blockers as gb  # noqa: E402
from test_control_panel import FakeKanban, _make_ctx  # noqa: E402

CRASH = "worker crashed: unsafe_control_permissions (pid {pid}) at /var/lib/aitown-agent/workspaces/{ws}/.git/config"
READY_PROBE = {"all_ready": True, "verified_at": "2026-12-01T00:00:00Z"}


def _blocked(kb, title, error, *, assignee="engineer", block_kind="worker_failure", **extra):
    card = kb.create_card(title=title, assignee=assignee, blocked=True)
    card["last_failure_error"] = error
    if block_kind:
        card["block_kind"] = block_kind
    card.update(extra)
    return card


def _crashes(kb, count=4):
    return [_blocked(kb, f"Card {i}", CRASH.format(pid=4000 + i, ws=f"ws{i:03d}")) for i in range(count)]


def _defect_cards(kb):
    return [c for c in kb.cards if c["board"] == gb.FACTORY_BOARD]


def _recover(ctx, kb, **kwargs):
    return gb.recover_blocked_cards(
        ctx,
        snapshot_fn=lambda *_a, **_k: kb.snapshot(),
        transition_fn=lambda c, **kw: kb.transition_card(**kw),
        probe_fn=lambda _ctx: READY_PROBE,
        kanban=kb,
        **kwargs,
    )


# ------------------------------------------------------------------ classification / fingerprint

def test_fingerprint_is_stable_across_pids_paths_and_shas():
    a = gb.classify_blocker({"status": "blocked", "last_failure_error": CRASH.format(pid=111, ws="aaa111")})
    b = gb.classify_blocker({"status": "blocked", "last_failure_error": CRASH.format(pid=99887, ws="zzz999")})
    assert a["fingerprint"] == b["fingerprint"] == "needs_capability:unsafe_control_permissions"
    assert a["scope"] == b["scope"] == "factory"

    docker = [
        "DockerUnavailableException: /var/run/docker.sock (pid 12)",
        "Testcontainers could not find a valid Docker environment; pid 88213 /tmp/run-77/x",
    ]
    assert {gb.classify_blocker({"status": "blocked", "last_failure_error": e})["fingerprint"] for e in docker} == {"needs_capability:docker"}

    lock = [gb.classify_blocker({"status": "blocked", "last_failure_error": f"stale_lock=aitown:{pid}"})["fingerprint"] for pid in (1208392, 7)]
    assert lock == ["transient:stale_lock"] * 2

    # Unknown causes hash the cleaned message: PIDs/paths/SHAs/counters do not matter, wording does.
    def unknown(msg):
        return gb.classify_blocker({"status": "blocked", "block_kind": "worker_failure", "last_failure_error": msg})["fingerprint"]

    f1 = unknown("segfault in /work/ab12/run-3/bin/tool pid 4412 sha 3f2a9c1deadbeef")
    f2 = unknown("segfault in /work/zz99/run-9/bin/tool pid 1 sha 0123456789abcdef")
    assert f1 == f2 and f1.startswith("worker_failure:")
    assert unknown("a completely different failure") != f1


def test_known_causes_map_to_tokens():
    def fp_of(err, **extra):
        return gb.classify_blocker({"status": "blocked", "last_failure_error": err, **extra})["fingerprint"]

    assert fp_of("HTTP 403 Resource not accessible by integration: checks:read") == "needs_credential:checks_read"
    assert fp_of("gh has no login") == "needs_credential:github_auth"
    assert fp_of("hermes: cannot recover dependency publication: [Errno 16] Device or resource busy") == "needs_capability:publication_journal"
    assert fp_of("mkdir: Function not implemented") == "needs_capability:enosys"
    assert fp_of("Read-only file system: /home/x") == "needs_capability:read_only_fs"
    assert fp_of("Aspire home not writable") == "needs_capability:aspire_home"


def test_false_positives_stay_product_scope():
    for err in (
        "pytest: fixture 'microscope' not found",
        "microscope_change requires approval",
        "CS1540: Cannot access protected member 'Foo.Bar' via a qualifier",
        "worker pid 15024 exited with code 1",  # `502`/`503` must not match inside numbers
    ):
        info = gb.classify_blocker({"status": "blocked", "last_failure_error": err})
        assert info["category"] == "product_defect", err
        assert info["scope"] == "product", err
        assert info["fingerprint"].startswith("product_defect:")


def test_policy_conflict_is_factory_scope_but_never_steals_human_cards():
    reason = "Aprovação expirou: o controle de proteção do branch bloqueou o merge"
    info = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "blocked_reason": reason})
    assert info["category"] == "policy_conflict"
    assert info["owner"] == "architect-lead"
    assert info["scope"] == "factory"
    assert info["fingerprint"] == "policy_conflict:approval_expired"
    assert info["escalate_to_human"] is False

    gate = gb.classify_blocker({"status": "blocked", "assignee": "architect-lead", "title": "G03 — Merge", "blocked_reason": reason})
    assert (gate["category"], gate["scope"], gate["owner"]) == ("needs_decision", "product", "operator")
    clarification = gb.classify_blocker(
        {"status": "blocked", "assignee": "engineer", "block_kind": "clarification", "blocked_reason": "checks:read docker.sock"}
    )
    assert (clarification["category"], clarification["scope"]) == ("needs_decision", "product")
    # A worker `needs_input` goes through the factory cause tables first and only then becomes a decision.
    for reason, expected in (
        ("checks:read ausente no token do reviewer", ("needs_credential", "factory")),
        ("DockerUnavailableException: /var/run/docker.sock", ("needs_capability", "factory")),
        ("Qual timeout devemos usar para o cliente HTTP?", ("needs_decision", "product")),
        ("", ("needs_decision", "product")),
    ):
        ask = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "block_kind": "needs_input", "blocked_reason": reason})
        assert (ask["category"], ask["scope"]) == expected, reason


def test_unauthorized_instruction_guard_block_routes_to_operator_decision_not_policy_conflict():
    from plugin import instruction_guard as ig

    block_msg = ig._block_unauthorized("agents.md")["message"]
    info = gb.classify_blocker(
        {"status": "blocked", "assignee": "engineer", "block_kind": "needs_input", "blocked_reason": block_msg}
    )
    assert info["category"] == "needs_decision"
    assert info["scope"] == "product"
    assert info["owner"] == "operator"
    assert info["escalate_to_human"] is True


def test_scope_and_owner_contract_keys():
    cred = gb.classify_blocker({"status": "blocked", "assignee": "reviewer", "last_failure_error": "gh: HTTP 401"})
    assert (cred["category"], cred["owner"], cred["scope"]) == ("needs_credential", "operator", "factory")
    free = gb.classify_blocker({"status": "done"})
    assert free["blocked"] is False and free["scope"] is None and free["fingerprint"] is None
    for key in ("blocked", "category", "owner", "escalate_to_human", "auto_recoverable"):
        assert key in free and key in cred
    assert "policy_conflict" in gb.BLOCKER_CATEGORIES


# ------------------------------------------------------------------ routing

def test_four_identical_crashes_become_one_defect_and_one_marker_each(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    cards = _crashes(kb)
    cards[0]["last_failure_error"] += " token=ghp_" + "A1b2C3d4E5" * 4

    res = cp.route_factory_defects(ctx)
    assert len(res["created"]) == 1 and res["existing"] == []
    assert {item["task_id"] for item in res["linked"]} == {c["id"] for c in cards}
    assert "defects" not in res

    (defect,) = _defect_cards(kb)
    assert defect["title"].startswith("DF — unsafe_control_permissions")
    assert defect["assignee"] == "architect-lead" and defect["status"] == "triage"
    assert defect["idempotency_key"] == "factory-defect:needs_capability:unsafe_control_permissions"
    assert any(b["slug"] == "factory" for b in kb.boards)
    for needle in ("Causa: unsafe_control_permissions", "Responsável: platform", "Próxima ação:", "Evidência"):
        assert needle in defect["body"]
    for card in cards:
        assert f"#{card['id']}" in defect["body"]
    assert "ghp_" not in defect["body"]

    marker = f"[factory-defect={defect['id']}]"
    for card in cards:
        assert sum(marker in c["body"] for c in card["comments"]) == 1

    again = cp.route_factory_defects(ctx)
    assert again["created"] == [] and again["linked"] == []
    assert [e["defect_id"] for e in again["existing"]] == [defect["id"]]
    assert len(_defect_cards(kb)) == 1
    assert sum("factory" == b["slug"] for b in kb.boards) == 1
    assert all(sum(marker in c["body"] for c in card["comments"]) == 1 for card in cards)


def test_concurrent_routing_is_idempotent(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    cards = _crashes(kb)
    results: list[dict] = []
    errors: list[BaseException] = []

    def work():
        try:
            results.append(cp.route_factory_defects(ctx))
        except BaseException as exc:  # pragma: no cover - surfaced below
            errors.append(exc)

    threads = [threading.Thread(target=work) for _ in range(4)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    assert not errors
    assert len(_defect_cards(kb)) == 1
    assert sum(len(r["created"]) for r in results) == 1
    assert sum(len(r["linked"]) for r in results) == len(cards)


def test_routing_dry_run_writes_nothing_and_only_tasked_cards_are_routed(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    first, second, *_ = _crashes(kb)

    dry = cp.route_factory_defects(ctx, dry_run=True)
    assert dry["created"] and dry["created"][0]["dry_run"] is True
    assert _defect_cards(kb) == [] and all(not c.get("comments") for c in kb.cards)
    assert [b["slug"] for b in kb.boards] == ["default"]

    one = cp.route_factory_defects(ctx, task_ids=[first["id"]])
    assert [item["task_id"] for item in one["linked"]] == [first["id"]]
    assert not second.get("comments")


def test_distinct_causes_get_distinct_defects_and_product_stops_are_not_routed(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    _blocked(kb, "A", "DockerUnavailableException: docker.sock")
    _blocked(kb, "B", "HTTP 403 checks:read missing", block_kind=None)
    _blocked(kb, "C", "pytest: assertion failed in test_total", block_kind=None)
    _blocked(kb, "D", "Confirmar escopo do produto", block_kind=None)
    _blocked(kb, "G02 — Decisão", "", assignee="architect-lead", block_kind=None)

    res = cp.route_factory_defects(ctx)
    assert sorted(i["fingerprint"] for i in res["created"]) == ["needs_capability:docker", "needs_credential:checks_read"]
    assert len(_defect_cards(kb)) == 2


def test_transient_only_routes_after_recurrence(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    once = _blocked(kb, "T1", "stale_lock=aitown:1", block_kind=None, block_recurrences=1)
    twice = _blocked(kb, "T2", "stale_lock=aitown:2", block_kind=None, block_recurrences=2)

    res = cp.route_factory_defects(ctx)
    assert [i["task_id"] for i in res["linked"]] == [twice["id"]]
    assert not once.get("comments")


# ------------------------------------------------------------------ decision requests

def test_factory_scope_product_card_has_no_decision_request_but_defect_card_does(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    cards = _crashes(kb, 2)
    cred = _blocked(kb, "Cred", "gh api HTTP 401", block_kind=None)
    cp.route_factory_defects(ctx)

    for card in (*cards, cred):
        assert gb.build_decision_request(card) is None

    drs = cp.get_decision_requests(ctx)["decision_requests"]
    defect_ids = {c["id"] for c in _defect_cards(kb)}
    assert {d["task_id"] for d in drs} == defect_ids and len(drs) == 2
    crash_dr = next(d for d in drs if "unsafe_control_permissions" in d["question"])
    assert crash_dr["question"] == "Defeito da factory: unsafe_control_permissions. Concluir após correção outside-in?"
    assert crash_dr["recommendation"]["action"] == "approve_gate"
    assert crash_dr["board"] == "factory" and crash_dr["factory_defect"] is True
    assert crash_dr["fingerprint"] == "needs_capability:unsafe_control_permissions"

    # Open product cards with product-scope blockers and human gates keep producing requests.
    gate = kb.create_card(title="G05 — Escolha", assignee="architect-lead", blocked=True)
    ask = _blocked(kb, "Ask", "Confirmar escopo do produto", block_kind=None)
    drs = cp.get_decision_requests(ctx)["decision_requests"]
    assert {gate["id"], ask["id"]} <= {d["task_id"] for d in drs}
    assert gb.build_decision_request(gate)["category"] == "needs_decision"


# ------------------------------------------------------------------ circuit breaker

def test_open_defect_retains_cards_and_done_defect_with_ready_probe_unblocks(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    cards = _crashes(kb)
    gate = kb.create_card(title="G01 — Decisão", assignee="architect-lead", blocked=True)

    first = _recover(ctx, kb)
    assert first["recovered"] == []
    assert {r["task_id"] for r in first["retained"]} == {c["id"] for c in cards}
    assert all(r["hold"] == "defeito_aberto" and r["scope"] == "factory" for r in first["retained"])
    assert [e["task_id"] for e in first["escalated"]] == [gate["id"]]
    assert len(first["routed"]["created"]) == 1 and len(first["routed"]["linked"]) == 4
    assert all(c["status"] == "blocked" for c in cards)

    (defect,) = _defect_cards(kb)
    kb.transition_card(task_id=defect["id"], action="complete", board="factory", actor="operator")
    assert defect["status"] == "done"

    dry = _recover(ctx, kb, dry_run=True)
    assert {r["task_id"] for r in dry["recovered"]} == {c["id"] for c in cards}
    assert all(r["action"] == "would_unblock_with_probe" for r in dry["recovered"])
    assert all(c["status"] == "blocked" for c in cards)

    second = _recover(ctx, kb)
    assert {r["task_id"] for r in second["recovered"]} == {c["id"] for c in cards}
    assert all(r["action"] == "unblocked_with_probe" for r in second["recovered"])
    assert all(c["status"] == "ready" for c in cards)
    assert gate["status"] == "blocked"
    marker = f"[factory-recovery=needs_capability:unsafe_control_permissions@{defect['id']}]"
    assert all(any(marker in c["body"] for c in card["comments"]) for card in cards)
    assert second["routed"]["created"] == []


def test_done_defect_without_ready_probe_keeps_capability_card_blocked(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    (card,) = _crashes(kb, 1)
    cp.route_factory_defects(ctx)
    (defect,) = _defect_cards(kb)
    defect["status"] = "done"

    res = gb.recover_blocked_cards(
        ctx,
        snapshot_fn=lambda *_a, **_k: kb.snapshot(),
        transition_fn=lambda c, **kw: kb.transition_card(**kw),
        probe_fn=lambda _ctx: {"all_ready": False},
        kanban=kb,
    )
    assert res["recovered"] == []
    assert res["retained"][0]["reason"] == "executor ainda sem capacidades prontas"
    assert card["status"] == "blocked"


def test_credential_card_is_escalated_while_defect_open_and_released_when_done(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _blocked(kb, "Checks", "HTTP 403 checks:read", block_kind=None)

    res = _recover(ctx, kb)
    assert [e["task_id"] for e in res["escalated"]] == [card["id"]] and res["retained"] == []
    (defect,) = _defect_cards(kb)
    defect["status"] = "done"

    res = _recover(ctx, kb)
    assert [(r["task_id"], r["action"]) for r in res["recovered"]] == [(card["id"], "unblocked_after_defect")]
    assert card["status"] == "ready"


def test_transient_first_occurrence_retries_and_recurrence_opens_defect(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    once = _blocked(kb, "T1", "stale_lock=aitown:77", block_kind=None, block_recurrences=0)
    flapping = _blocked(kb, "T2", "stale_lock=aitown:78", block_kind=None, block_recurrences=2)

    res = _recover(ctx, kb)
    assert [(r["task_id"], r["action"]) for r in res["recovered"]] == [(once["id"], "unblocked")]
    assert [(r["task_id"], r["hold"]) for r in res["retained"]] == [(flapping["id"], "defeito_aberto")]
    once["last_failure_error"] = None  # the retried card recovered; only the recurring one stays blocked
    (defect,) = _defect_cards(kb)
    assert defect["idempotency_key"] == "factory-defect:transient:stale_lock"
    assert flapping["status"] == "blocked" and once["status"] == "ready"

    defect["status"] = "done"
    res = _recover(ctx, kb)
    assert [(r["task_id"], r["action"]) for r in res["recovered"]] == [(flapping["id"], "unblocked_after_defect")]


def test_recurrence_after_recovered_defect_opens_next_generation(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    (card,) = _crashes(kb, 1)
    _recover(ctx, kb)
    (first,) = _defect_cards(kb)
    first["status"] = "done"
    assert _recover(ctx, kb)["recovered"][0]["action"] == "unblocked_with_probe"

    # Same fingerprint blocks again after the auto-recovery: a closed defect must not mask it.
    card["status"] = "blocked"
    card["last_failure_error"] = CRASH.format(pid=31337, ws="other")
    res = _recover(ctx, kb)
    assert res["recovered"] == []
    assert len(res["routed"]["created"]) == 1
    second = next(c for c in _defect_cards(kb) if c["id"] != first["id"])
    assert second["idempotency_key"] == "factory-defect:needs_capability:unsafe_control_permissions:r2"
    assert res["retained"][0]["defect_id"] == second["id"]
    assert sum(f"[factory-defect={second['id']}]" in c["body"] for c in card["comments"]) == 1


def test_routing_failures_are_collected_not_raised(tmp_path):
    class BrokenKanban(FakeKanban):
        def create_idempotent_card(self, **kwargs):
            raise RuntimeError("kanban fora do ar")

    kb = BrokenKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    (card,) = _crashes(kb, 1)
    res = _recover(ctx, kb)
    assert res["routed"]["errors"] and res["routed"]["created"] == []
    assert res["retained"][0]["task_id"] == card["id"] and res["retained"][0]["hold"] == "sem_defeito_vinculado"
    assert card["status"] == "blocked"


# ------------------------------------------------------------------ flow metrics

def test_flow_metrics_split_factory_and_product_stops():
    tasks = [
        {"id": "1", "status": "blocked", "last_failure_error": "DockerUnavailableException"},
        {"id": "2", "status": "blocked", "assignee": "architect-lead", "title": "G01 — Decisão"},
        {"id": "3", "status": "blocked", "last_failure_error": "pytest: assertion failed"},
        {"id": "4", "status": "blocked", "last_failure_error": "gh: HTTP 401"},
        {"id": "5", "status": "done"},
    ]
    fm = gb.compute_flow_metrics(tasks, [])
    assert (fm["factory_stops"], fm["product_stops"], fm["factory_stop_share_pct"]) == (2, 2, 50.0)
    assert fm["blocked_by_category"]["policy_conflict"] == 0
    empty = gb.compute_flow_metrics([{"id": "5", "status": "done"}], [])
    assert empty["factory_stops"] == empty["product_stops"] == 0 and empty["factory_stop_share_pct"] is None


# ------------------------------------------------------------------ observer hook

def _patch_kanban(monkeypatch, kb):
    """`_kanban` is bound in every panel module (facade + boards/decisions/metrics); patch all bindings."""
    for mod in (cp, cp.boards, cp.decisions, cp.metrics):
        monkeypatch.setattr(mod, "_kanban", lambda _ctx: kb)


def test_worker_exited_hook_routes_only_the_exited_card(tmp_path, monkeypatch):
    kb = FakeKanban()
    exited, other, *_ = _crashes(kb)
    healthy = kb.create_card(title="Ok", assignee="engineer")
    monkeypatch.setattr(cp, "resolve_hermes_root", lambda explicit=None: tmp_path)
    _patch_kanban(monkeypatch, kb)

    assert governance_plugin._on_kanban_worker_exited(task_id=healthy["id"], board="default", run_id=1) is None
    assert _defect_cards(kb) == []

    assert governance_plugin._on_kanban_worker_exited(task_id=exited["id"], board="default", run_id=2, assignee="engineer") is None
    assert len(_defect_cards(kb)) == 1
    assert exited["comments"] and not other.get("comments")

    assert governance_plugin._on_kanban_worker_exited(task_id=other["id"], board=gb.FACTORY_BOARD) is None
    assert not other.get("comments")


def test_worker_exited_hook_never_raises(monkeypatch):
    def boom(*_a, **_k):
        raise RuntimeError("hermes indisponível")

    monkeypatch.setattr(cp, "route_factory_defects", boom)
    assert governance_plugin._on_kanban_worker_exited(task_id="1", board="default") is None
    assert governance_plugin._on_kanban_worker_exited(task_id="", board=None) is None
    assert governance_plugin._on_kanban_worker_exited() is None


def test_register_adds_worker_exited_hook():
    class Ctx:
        def __init__(self):
            self.hooks = {}

        def register_tool(self, **_kwargs):
            pass

        def register_command(self, *_a, **_k):
            pass

        def register_hook(self, name, fn):
            self.hooks[name] = fn

    ctx = Ctx()
    governance_plugin.register(ctx)
    assert ctx.hooks["on_kanban_worker_exited"] is governance_plugin._on_kanban_worker_exited
    assert "pre_tool_call" in ctx.hooks


def test_dispatch_tick_is_throttled_per_board_and_skips_unsafe_contexts(tmp_path, monkeypatch):
    monkeypatch.delenv("HERMES_HOME", raising=False)
    monkeypatch.delenv("HERMES_PROFILE", raising=False)
    calls: list[dict] = []
    clock = {"t": 1000.0}
    monkeypatch.setattr(cp, "resolve_hermes_root", lambda explicit=None: tmp_path)
    monkeypatch.setattr(cp, "route_factory_defects", lambda _ctx, **kw: calls.append(kw))
    monkeypatch.setattr(governance_plugin, "_monotonic", lambda: clock["t"])
    monkeypatch.setattr(governance_plugin, "_last_tick_route", {})
    tick = governance_plugin._on_kanban_dispatch_tick

    assert tick(board="twomoney", dry_run=False, outcome="idle", profile_name="x") is None
    assert calls == [{"board": "twomoney"}]
    tick(board="twomoney", outcome="ok")
    assert len(calls) == 1  # throttled
    tick(board="other", outcome="ok")
    assert [c["board"] for c in calls] == ["twomoney", "other"]  # per-board clock
    clock["t"] = 1059.9
    tick(board="twomoney", outcome="ok")
    assert len(calls) == 2
    clock["t"] = 1060.1
    tick(board="twomoney", outcome="ok")
    assert len(calls) == 3

    clock["t"] = 5000.0
    tick(board="twomoney", dry_run=True, outcome="ok")
    tick(board="twomoney", outcome="skipped_locked")
    tick(board=gb.FACTORY_BOARD, outcome="ok")
    assert len(calls) == 3
    monkeypatch.setenv("HERMES_PROFILE", "engineer")  # sandboxed worker process
    tick(board="twomoney", outcome="ok")
    assert len(calls) == 3
    monkeypatch.delenv("HERMES_PROFILE")
    tick(board="twomoney", outcome="ok")
    assert len(calls) == 4  # skipped ticks never consumed the throttle window

    def boom(_ctx, **_kw):
        raise RuntimeError("hermes indisponível")

    monkeypatch.setattr(cp, "route_factory_defects", boom)
    clock["t"] = 9000.0
    assert tick(board="twomoney", outcome="ok") is None


def test_dispatch_tick_routes_clean_blocks_end_to_end(tmp_path, monkeypatch):
    monkeypatch.delenv("HERMES_HOME", raising=False)
    monkeypatch.delenv("HERMES_PROFILE", raising=False)
    kb = FakeKanban()
    cards = _crashes(kb, 2)
    monkeypatch.setattr(cp, "resolve_hermes_root", lambda explicit=None: tmp_path)
    _patch_kanban(monkeypatch, kb)
    monkeypatch.setattr(governance_plugin, "_last_tick_route", {})

    governance_plugin._on_kanban_dispatch_tick(board="default", outcome="idle")
    assert len(_defect_cards(kb)) == 1
    assert all(c.get("comments") for c in cards)


def test_transition_finds_defect_cards_on_factory_board(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    _crashes(kb, 1)
    _blocked(kb, "Cred", "gh api HTTP 401", block_kind=None)
    cp.route_factory_defects(ctx)
    first, second = sorted(_defect_cards(kb), key=lambda c: c["id"])

    res = cp.transition_card(ctx, task_id=first["id"], action="approve_gate", actor="operator (telegram)")
    assert first["status"] == "done" and res["card"]["id"] == first["id"]
    # A dashboard payload carrying the product board still reaches the defect card.
    cp.transition_card(ctx, task_id=second["id"], action="approve_gate", board="default")
    assert second["status"] == "done"
    with pytest.raises(KeyError):
        cp.transition_card(ctx, task_id="999999", action="unblock")


def test_overview_counts_open_defect_cards_once(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    _crashes(kb, 3)
    gate = kb.create_card(title="G01 — Decisão", assignee="architect-lead", blocked=True)
    cp.route_factory_defects(ctx)

    assert cp.get_overview(ctx)["decision_requests_count"] == 2  # the human gate + one defect for 3 identical crashes
    gate["status"] = "done"
    (defect,) = _defect_cards(kb)
    assert cp.get_overview(ctx)["decision_requests_count"] == 1
    kb.switch_board("factory")
    assert cp.get_overview(ctx)["decision_requests_count"] == 1  # factory board in view: no double counting
    defect["status"] = "done"
    assert cp.get_overview(ctx)["decision_requests_count"] == 0


def test_register_adds_dispatch_tick_hook():
    class Ctx:
        def __init__(self):
            self.hooks = {}

        def register_tool(self, **_kwargs):
            pass

        def register_hook(self, name, fn):
            self.hooks[name] = fn

    ctx = Ctx()
    governance_plugin.register(ctx)
    assert ctx.hooks["on_kanban_dispatch_tick"] is governance_plugin._on_kanban_dispatch_tick
    assert ctx.hooks["on_kanban_worker_exited"] is governance_plugin._on_kanban_worker_exited


# ------------------------------------------------------------------ review follow-up: anchors, vocabulary, recurrences, readiness

@pytest.mark.parametrize("reason", [
    "AssertionError: expects HTTP 404 from GET /users/42",
    "Expected status 403 but was 200 in UsersControllerTests",
    "Line 502: assert failed",
    "worker pid 15024 exited with code 1",
    "Docker image tag mismatch: expected 1.2 got 1.3",
    "Dockerfile lint: missing HEALTHCHECK",
])
def test_loose_tokens_stay_product_defects(reason):
    info = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "last_failure_error": reason})
    assert (info["category"], info["scope"]) == ("product_defect", "product"), reason


@pytest.mark.parametrize("reason,expected", [
    ("gh: HTTP 404 Not Found (https://api.github.com/repos/x/y/pulls)", "needs_credential:github_auth"),
    ("HTTP 403 from api.github.com: Resource not accessible by integration", "needs_credential:github_auth"),
    ("Cannot connect to the Docker daemon at unix:///var/run/docker.sock", "needs_capability:docker"),
    ("Testcontainers: could not find a valid Docker environment", "needs_capability:docker"),
    ("upstream returned HTTP 502 after 3 retries", "transient:http_5xx"),
    ("502 Bad Gateway", "transient:http_5xx"),
    ("Service Unavailable, retry later", "transient:http_5xx"),
])
def test_anchored_tokens_still_route_real_factory_causes(reason, expected):
    info = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "last_failure_error": reason})
    assert info["fingerprint"] == expected and info["scope"] == "factory", reason


@pytest.mark.parametrize("kind", ["capability", "needs_input", "worker_failure"])
@pytest.mark.parametrize("reason,fingerprint,owner", [
    ("github_checks_read", "needs_credential:checks_read", "operator"),
    ("missing github_write on example-org/sampleapp", "needs_credential:github_write", "operator"),
    ("missing github_workflows_write on example-org/sample-app", "needs_credential:github_workflows_write", "operator"),
    (
        "refusing to allow a GitHub App to create or update workflow `.github/workflows/cd.yml` without `workflow` permission",
        "needs_credential:github_workflows_write",
        "operator",
    ),
    ("network_github unreachable from sandbox", "needs_credential:network_github", "operator"),
    ("writable_workspace", "needs_capability:writable_workspace", "platform"),
    ("Toolchain:DotNet@11 not installed", "needs_capability:toolchain:dotnet@11", "platform"),
])
def test_requirement_vocabulary_tokens_route_to_factory_defects(kind, reason, fingerprint, owner):
    info = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "block_kind": kind, "blocked_reason": reason})
    assert (info["fingerprint"], info["owner"], info["scope"]) == (fingerprint, owner, "factory")


def test_plugin_marker_comments_are_not_blocker_signals(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    (card,) = _crashes(kb, 1)
    cp.route_factory_defects(ctx)
    marker_comment = card["comments"][0]
    assert "decisão" not in marker_comment["body"].lower()
    assert cp._is_plugin_comment(marker_comment["author"], marker_comment["body"])
    assert cp._is_plugin_comment("recovery-engine", "anything")
    assert cp._is_plugin_comment("operator", "[factory-recovery=transient:timeout]")
    assert cp._is_plugin_comment("operator", "Auto-recovery (transient): reaberta")
    assert not cp._is_plugin_comment("engineer", "Precisamos da decisão sobre o escopo")


def test_transient_breaker_trips_on_prior_recovery_unblocks_even_though_hermes_resets_recurrences(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _blocked(kb, "Flaky", "stale_lock=aitown:55", block_kind=None, block_recurrences=0)

    for _ in range(2):  # Hermes resets block_recurrences on our unblock: it stays 0 here
        res = _recover(ctx, kb)
        assert [r["action"] for r in res["recovered"]] == ["unblocked"]
        marker = "[factory-recovery=transient:stale_lock]"
        assert any(marker in c["body"] for c in card["comments"])
        card["status"] = "blocked"
        card["block_recurrences"] = 0
    assert _defect_cards(kb) == []

    res = _recover(ctx, kb)
    assert res["recovered"] == []
    assert res["retained"][0]["hold"] == "defeito_aberto"
    (defect,) = _defect_cards(kb)
    assert defect["idempotency_key"] == "factory-defect:transient:stale_lock"
    assert card["status"] == "blocked"


def test_requirements_are_reverified_before_any_unblock(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _blocked(kb, "Checks", "gh api HTTP 403 checks:read", block_kind=None)
    cp.route_factory_defects(ctx)
    (defect,) = _defect_cards(kb)
    defect["status"] = "done"
    calls: list[dict] = []
    missing = {"readiness": {"missing": [{"requirement": "github_checks_read", "reason": "token sem checks:read"}]}}

    def pending(**kwargs):
        calls.append(kwargs)
        return missing

    dry = _recover(ctx, kb, dry_run=True, evaluate_fn=pending)
    assert calls == [] and dry["recovered"][0]["action"] == "would_unblock_after_defect"
    assert "would_check" in dry["recovered"][0]

    res = _recover(ctx, kb, evaluate_fn=pending)
    assert res["recovered"] == [] and card["status"] == "blocked"
    assert res["retained"][0]["hold"] == "requisitos_pendentes"
    assert res["retained"][0]["missing"] == ["github_checks_read: token sem checks:read"]
    assert calls[0]["probe_repo"] is True and calls[0]["assignee"] == "engineer"

    def broken(**_kwargs):
        raise RuntimeError("github fora do ar")

    res = _recover(ctx, kb, evaluate_fn=broken)
    assert res["recovered"] == [] and "reverificação falhou" in res["retained"][0]["missing"][0]

    res = _recover(ctx, kb, evaluate_fn=lambda **_k: {"readiness": {"missing": []}})
    assert [r["action"] for r in res["recovered"]] == ["unblocked_after_defect"]
    assert card["status"] == "ready"


def test_aspire_and_testcontainers_require_capability_context_and_never_steal_t_83900ee1():
    # Exact message from twomoney #t_83900ee1 mentioning Aspire/MessagePack must stay a product decision, never DF aspire_home.
    t_83900ee1_msg = (
        "A publicação da spec exige push com verificadores locais verdes, mas o master já falha em "
        "restore/build por vulnerabilidades Aspire/MessagePack; o cartão proíbe corrigir manifests antes "
        "da aprovação. Como devemos obter aprovação da spec sem fazer push com esses gates falhando? "
        "O rascunho e as evidências estão no checkpoint local 887a30ed5ff13188febe9c4f0846963a7de1cbbb, "
        "documentado no comentário. Nenhuma proteção foi suprimida."
    )
    t_task = {
        "id": "t_83900ee1",
        "title": "Upgrade .NET 11, Aspire e dependências; corrigir vulnerabilidades",
        "status": "blocked",
        "assignee": "engineer",
        "block_kind": "needs_input",
        "blocked_reason": t_83900ee1_msg,
        "last_failure_error": t_83900ee1_msg,
    }
    info = gb.classify_blocker(t_task)
    assert (info["category"], info["scope"], info["owner"]) == ("needs_decision", "product", "operator")
    assert info["escalate_to_human"] is True
    dr = gb.build_decision_request(t_task)
    assert dr is not None and dr["owner"] == "operator" and dr["category"] == "needs_decision"

    # Product compile/package error citing Aspire.Hosting stays product_defect, not aspire_home.
    prod_err = gb.classify_blocker({
        "status": "blocked",
        "assignee": "engineer",
        "last_failure_error": "NU1903: Package 'Aspire.Hosting' 13.5.3 has a known high severity vulnerability",
    })
    assert (prod_err["category"], prod_err["scope"]) == ("product_defect", "product")

    # Product question mentioning Testcontainers stays needs_decision, never capability docker.
    tc_q = gb.classify_blocker({
        "status": "blocked",
        "assignee": "engineer",
        "block_kind": "needs_input",
        "blocked_reason": "Qual timeout devemos usar nos testes com Testcontainers?",
    })
    assert (tc_q["category"], tc_q["scope"], tc_q["owner"]) == ("needs_decision", "product", "operator")

    # Real sandbox/home failures continue routing deterministically to factory defects.
    for reason in (
        "Aspire home not writable",
        "EACCES: permission denied, mkdir '/home/aitown-agent/.aspire'",
        "aspire_home",
        "Read-only file system: ~/.aspire",
    ):
        real_aspire = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "last_failure_error": reason})
        assert (real_aspire["fingerprint"], real_aspire["scope"]) == ("needs_capability:aspire_home", "factory"), reason

    real_tc = gb.classify_blocker({
        "status": "blocked",
        "assignee": "engineer",
        "last_failure_error": "Testcontainers could not find a valid Docker environment",
    })
    assert (real_tc["fingerprint"], real_tc["scope"]) == ("needs_capability:docker", "factory")


def test_goal_judge_false_capability_vs_real_decision_and_contradiction(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)

    judge_false_msg = (
        "Goal-mode judge ruled the goal unachievable: The agent reports it lacks access to the "
        "kanban tools and repository, so it cannot inspect the repo or create and publish the "
        "required specification."
    )
    worker_correction_msg = (
        "Correção do bloqueio automático do goal-mode: a alegação de falta de acesso ao "
        "Kanban/repositório é incorreta; ambos foram acessados, a spec já está publicada e "
        "aprovada, e o checkpoint está registrado acima. A tentativa de atualizar o motivo com "
        "`kanban_block` foi recusada porque o juiz já havia movido o cartão para blocked."
    )

    false_card = kb.create_card(
        title="Upgrade .NET 11, Aspire e dependências",
        assignee="engineer",
        blocked=True,
        repo="example-org/sample-app",
        goal_mode=True,
    )
    false_card["block_kind"] = None
    false_card["blocked_reason"] = judge_false_msg
    false_card["last_failure_error"] = None
    false_card["recent_comments"] = [
        {"author": "engineer", "body": worker_correction_msg},
    ]

    info = gb.classify_blocker(false_card)
    assert info["category"] == "worker_failure"
    assert info["scope"] == "factory"
    assert info["owner"] == "platform"
    assert info["auto_recoverable"] is False
    assert info["cause"] == "goal_judge_false_capability"
    assert info["fingerprint"] == "worker_failure:goal_judge_false_capability"
    assert info["contradicted_by_worker"] is True
    assert "alegação de falta de acesso" in info["worker_correction"]
    assert gb.build_decision_request(false_card) is None

    # Sem comentário corretivo e mesmo citando "aprovação" em português, ausência de acesso ao Kanban/repo segue DF factory.
    no_comment_false = {
        "status": "blocked",
        "assignee": "engineer",
        "block_kind": None,
        "blocked_reason": (
            "Goal-mode judge ruled the goal unachievable: O agente relata ausência de acesso ao "
            "repositório e às ferramentas de kanban após aprovação."
        ),
    }
    nc_info = gb.classify_blocker(no_comment_false)
    assert (nc_info["fingerprint"], nc_info["scope"], nc_info["auto_recoverable"]) == (
        "worker_failure:goal_judge_false_capability",
        "factory",
        False,
    )

    # Decisão real encaminhada via goal_judge (ou kanban_block kind=needs_input) permanece needs_decision de produto.
    judge_decision_card = kb.create_card(
        title="Upgrade com decisão real via juiz",
        assignee="engineer",
        blocked=True,
        repo="example-org/sample-app",
        goal_mode=True,
    )
    judge_decision_card["block_kind"] = None
    judge_decision_card["blocked_reason"] = (
        "Goal-mode judge ruled the goal unachievable: Needs human decision on Wolverine 6 vs 7 before updating manifests."
    )
    jd_info = gb.classify_blocker(judge_decision_card)
    assert (jd_info["category"], jd_info["scope"], jd_info["owner"]) == ("needs_decision", "product", "operator")
    assert jd_info["escalate_to_human"] is True
    assert gb.build_decision_request(judge_decision_card) is not None

    worker_decision_card = kb.create_card(
        title="Decisão Wolverine",
        assignee="engineer",
        blocked=True,
        repo="example-org/sample-app",
        goal_mode=True,
    )
    worker_decision_card["block_kind"] = "needs_input"
    worker_decision_card["blocked_reason"] = "Usar Wolverine 6 estável ou aguardar Wolverine 7?"
    wd_info = gb.classify_blocker(worker_decision_card)
    assert (wd_info["category"], wd_info["scope"], wd_info["owner"]) == ("needs_decision", "product", "operator")

    routed = cp.route_factory_defects(ctx)
    assert [c["fingerprint"] for c in routed["created"]] == ["worker_failure:goal_judge_false_capability"]
    assert [l["task_id"] for l in routed["linked"]] == [false_card["id"]]
    (defect,) = _defect_cards(kb)
    assert defect["title"].startswith("DF — goal_judge_false_capability")


class _WakeAndStrictBoardKanban(FakeKanban):
    """Test double mirroring HermesKanbanBackend's FileNotFoundError on missing boards and recording wake alerts."""

    def __init__(self, *, strict_boards: bool = False):
        super().__init__()
        self.strict_boards = strict_boards
        self.alerts: list[dict] = []

    def snapshot(self, board=None):
        target = board or self.current
        if self.strict_boards and not any(b["slug"] == target for b in self.boards):
            raise FileNotFoundError(f"board {target!r} não encontrado")
        return super().snapshot(board=board)

    def emit_queue_wake_alert(self, **kwargs):
        self.alerts.append(kwargs)
        return True


def test_manual_defect_card_deduplicates_by_fingerprint_without_wake_alert(tmp_path):
    kb = _WakeAndStrictBoardKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    kb.create_board("sampleapp", name="SampleApp", switch=True)
    kb.create_board("factory", name="Factory")

    product = _blocked(
        kb,
        "Upgrade .NET 11",
        "Capacidade operacional ausente `github_workflows_write`: refusing to allow a GitHub App to create or update workflow `.github/workflows/cd.yml` without `workflow` permission",
        block_kind="needs_input",
        board="sampleapp",
    )
    manual = kb.create_card(
        title="DF — GitHub App sem permissão para publicar workflows",
        body=(
            "Fingerprint: needs_credential:github_workflows_write\n"
            "Scope: factory\n"
            "Categoria: needs_credential\n"
            "Causa: github_workflows_write\n"
            "Responsável pela correção outside-in: Operator.\n"
            f"Afetado: sampleapp:{product['id']}; Repo: example-org/sample-app.\n"
        ),
        assignee="architect-lead",
        triage=True,
        board="factory",
    )
    manual["idempotency_key"] = "factory:needs_credential:github_workflows_write"

    dry_gb = gb.route_factory_defects(
        ctx,
        board="sampleapp",
        dry_run=True,
        snapshot_fn=lambda _c, board=None: kb.snapshot(board=board),
        kanban=kb,
    )
    assert dry_gb["defects"][product["id"]]["defect_id"] == manual["id"]

    dry = cp.route_factory_defects(ctx, board="sampleapp", dry_run=True)
    assert dry["errors"] == [] and dry["created"] == []
    assert [e["defect_id"] for e in dry["existing"]] == [manual["id"]]
    assert len(_defect_cards(kb)) == 1 and kb.alerts == [] and not product.get("comments")

    res = cp.route_factory_defects(ctx, board="sampleapp")
    assert res["errors"] == [] and res["created"] == []
    assert [e["defect_id"] for e in res["existing"]] == [manual["id"]]
    assert [(l["task_id"], l["defect_id"]) for l in res["linked"]] == [(product["id"], manual["id"])]
    assert len(_defect_cards(kb)) == 1 and kb.alerts == []
    assert sum(f"[factory-defect={manual['id']}]" in c["body"] for c in product["comments"]) == 1
    assert any(f"[afetado=sampleapp:{product['id']}]" in c["body"] for c in manual["comments"])

    again = cp.route_factory_defects(ctx, board="sampleapp")
    assert again["created"] == [] and again["linked"] == []
    assert [e["defect_id"] for e in again["existing"]] == [manual["id"]]
    assert sum(f"[factory-defect={manual['id']}]" in c["body"] for c in product["comments"]) == 1

    # Backticked Fingerprint and missing idempotency_key are also matched.
    checks_prod = _blocked(kb, "Checks", "HTTP 403 checks:read missing", block_kind=None, board="sampleapp")
    bt_manual = kb.create_card(
        title="DF — checks_read manual",
        body="Fingerprint: `needs_credential:checks_read`\nCategoria: needs_credential\n",
        assignee="architect-lead",
        triage=True,
        board="factory",
    )
    assert gb.parse_factory_defect(bt_manual)["fingerprint"] == "needs_credential:checks_read"
    bt_res = cp.route_factory_defects(ctx, board="sampleapp", task_ids=[checks_prod["id"]])
    assert bt_res["created"] == [] and [e["defect_id"] for e in bt_res["existing"]] == [bt_manual["id"]]
    assert len(_defect_cards(kb)) == 2 and kb.alerts == []


def test_recovery_and_recurrence_with_manual_defect_card(tmp_path):
    kb = _WakeAndStrictBoardKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    kb.create_board("sampleapp", name="SampleApp", switch=True)
    kb.create_board("factory", name="Factory")

    product = _blocked(
        kb,
        "Upgrade .NET 11",
        "refusing to allow a GitHub App to create or update workflow `.github/workflows/cd.yml` without `workflow` permission",
        block_kind="needs_input",
        board="sampleapp",
    )
    manual = kb.create_card(
        title="DF — GitHub App sem permissão para publicar workflows",
        body=(
            "Fingerprint: needs_credential:github_workflows_write\n"
            f"Afetado: sampleapp:{product['id']}; Repo: example-org/sample-app.\n"
        ),
        assignee="architect-lead",
        triage=True,
        board="factory",
    )
    manual["idempotency_key"] = "factory:needs_credential:github_workflows_write"

    first = _recover(ctx, kb, board="sampleapp")
    assert first["recovered"] == []
    assert first["routed"]["created"] == []
    assert [(e["task_id"], e["defect_id"], e["hold"]) for e in first["escalated"]] == [
        (product["id"], manual["id"], "defeito_aberto")
    ]
    assert len(_defect_cards(kb)) == 1

    manual["status"] = "done"
    second = _recover(ctx, kb, board="sampleapp", evaluate_fn=lambda **_k: {"readiness": {"missing": []}})
    assert [(r["task_id"], r["action"]) for r in second["recovered"]] == [(product["id"], "unblocked_after_defect")]
    assert product["status"] == "ready"
    assert len(_defect_cards(kb)) == 1
    assert any(
        f"[factory-recovery=needs_credential:github_workflows_write@{manual['id']}]" in c["body"]
        for c in product["comments"]
    )

    # Recurrence after recovery against the closed manual card must open a canonical defect instead of reusing done.
    product["status"] = "blocked"
    product["last_failure_error"] = (
        "refusing to allow a GitHub App to create or update workflow `.github/workflows/cd.yml` without `workflow` permission"
    )
    third = _recover(ctx, kb, board="sampleapp", evaluate_fn=lambda **_k: {"readiness": {"missing": []}})
    assert third["recovered"] == []
    assert len(third["routed"]["created"]) == 1 and len(_defect_cards(kb)) == 2
    canonical = next(c for c in _defect_cards(kb) if c["id"] != manual["id"])
    assert canonical["idempotency_key"] == "factory-defect:needs_credential:github_workflows_write"
    assert [(e["task_id"], e["defect_id"], e["hold"]) for e in third["escalated"]] == [
        (product["id"], canonical["id"], "defeito_aberto")
    ]


def test_closed_manual_defect_does_not_auto_unblock_unrelated_product_card(tmp_path):
    kb = _WakeAndStrictBoardKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    kb.create_board("sampleapp", name="SampleApp", switch=True)
    kb.create_board("factory", name="Factory")

    card_a = _blocked(
        kb,
        "Card A",
        "missing github_workflows_write on example-org/sample-app (.github/workflows/cd.yml)",
        block_kind="needs_input",
        board="sampleapp",
    )
    card_b = _blocked(
        kb,
        "Card B",
        "missing github_workflows_write on example-org/sample-app (.github/workflows/ci.yml)",
        block_kind="needs_input",
        board="sampleapp",
    )
    # Give card_b an id prefixed by card_a['id'] (e.g. "10" vs "1") to ensure boundary-safe body matching.
    card_b["id"] = f"{card_a['id']}0"

    manual = kb.create_card(
        title="DF — GitHub App sem permissão workflows",
        body=(
            "Fingerprint: needs_credential:github_workflows_write\n"
            f"Afetado: sampleapp:{card_a['id']}; Repo: example-org/sample-app.\n"
        ),
        assignee="architect-lead",
        triage=True,
        board="factory",
    )
    manual["idempotency_key"] = "factory:needs_credential:github_workflows_write"
    manual["status"] = "done"

    res = _recover(ctx, kb, board="sampleapp", evaluate_fn=lambda **_k: {"readiness": {"missing": []}})
    assert [(r["task_id"], r["action"]) for r in res["recovered"]] == [(card_a["id"], "unblocked_after_defect")]
    assert card_a["status"] == "ready"
    assert card_b["status"] == "blocked"
    assert len(res["routed"]["created"]) == 1 and len(_defect_cards(kb)) == 2
    canonical = next(c for c in _defect_cards(kb) if c["id"] != manual["id"])
    assert canonical["idempotency_key"] == "factory-defect:needs_credential:github_workflows_write"
    assert [(e["task_id"], e["defect_id"], e["hold"]) for e in res["escalated"]] == [
        (card_b["id"], canonical["id"], "defeito_aberto")
    ]
    assert not any(f"[factory-defect={canonical['id']}]" in c["body"] for c in card_a["comments"])
    assert any(f"[factory-defect={canonical['id']}]" in c["body"] for c in card_b["comments"])


def test_archived_manual_defect_is_ignored(tmp_path):
    kb = _WakeAndStrictBoardKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    kb.create_board("sampleapp", name="SampleApp", switch=True)
    kb.create_board("factory", name="Factory")

    product = _blocked(
        kb,
        "Upgrade .NET 11",
        "missing github_workflows_write on example-org/sample-app (.github/workflows/cd.yml)",
        block_kind="needs_input",
        board="sampleapp",
    )
    archived = kb.create_card(
        title="DF — GitHub App sem permissão para publicar workflows",
        body=f"Fingerprint: needs_credential:github_workflows_write\nAfetado: sampleapp:{product['id']};\n",
        assignee="architect-lead",
        triage=True,
        board="factory",
    )
    archived["idempotency_key"] = "factory:needs_credential:github_workflows_write"
    archived["status"] = "archived"

    res = cp.route_factory_defects(ctx, board="sampleapp")
    assert res["errors"] == [] and len(res["created"]) == 1
    assert len(_defect_cards(kb)) == 2
    canonical = next(c for c in _defect_cards(kb) if c["id"] != archived["id"])
    assert canonical["idempotency_key"] == "factory-defect:needs_credential:github_workflows_write"
    assert [(l["task_id"], l["defect_id"]) for l in res["linked"]] == [(product["id"], canonical["id"])]


def test_route_factory_defects_handles_missing_factory_board_filenotfounderror(tmp_path):
    kb = _WakeAndStrictBoardKanban(strict_boards=True)
    ctx = _make_ctx(tmp_path, kanban=kb)
    (card,) = _crashes(kb, 1)

    dry = cp.route_factory_defects(ctx, dry_run=True)
    assert dry["errors"] == []
    assert len(dry["created"]) == 1 and dry["created"][0]["dry_run"] is True
    assert not any(b["slug"] == gb.FACTORY_BOARD for b in kb.boards)

    live = cp.route_factory_defects(ctx)
    assert live["errors"] == [] and len(live["created"]) == 1
    assert [(l["task_id"], l["defect_id"]) for l in live["linked"]] == [(card["id"], live["created"][0]["defect_id"])]
    assert len(_defect_cards(kb)) == 1


@pytest.mark.parametrize("reason", [
    "Incidente de capacidade factory github_write (Forgejo credential helper): git fetch origin master e git ls-remote origin HEAD falham com could not read Username for 'https://forge.internal.example': No such device or address",
    "forge_auth",
    "aitown-git-credential declined host",
])
def test_forgejo_credential_failures_classify_as_forge_auth(reason):
    info = gb.classify_blocker({
        "status": "blocked",
        "assignee": "engineer",
        "block_kind": "needs_input",
        "blocked_reason": reason,
    })
    assert info["category"] == "needs_credential"
    assert info["cause"] == "forge_auth"
    assert info["fingerprint"] == "needs_credential:forge_auth"
    assert info["scope"] == "factory"
    assert "Forgejo" in info["next_action"]
    assert "GitHub" not in info["next_action"]


@pytest.mark.parametrize("token", ["ci_repo_not_activated", "woodpecker_repo_not_activated"])
def test_ci_repo_not_activated_escalates_to_operator(token):
    info = gb.classify_blocker(
        {"status": "blocked", "assignee": "engineer", "block_kind": "needs_input", "blocked_reason": f"CI: {token}"}
    )
    assert info["category"] == "needs_capability"
    assert info["owner"] == "operator"
    assert info["escalate_to_human"] is True
    assert info["auto_recoverable"] is False
    assert info["scope"] == "factory"
    assert info["fingerprint"] == "needs_capability:ci_repo_not_activated"


def test_ci_repo_not_activated_routes_one_defect_card(tmp_path):
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    _blocked(kb, "Onboarding", "Defeito de provisionamento CI (ci_repo_not_activated)", block_kind="needs_input")

    res = cp.route_factory_defects(ctx)
    assert len(res["created"]) == 1
    (defect,) = _defect_cards(kb)
    assert defect["title"].startswith("DF — ci_repo_not_activated")


@pytest.mark.parametrize(
    "reason",
    [
        "A aprovação e o merge do PR #1 exigem ação humana: o perfil engineer não pode aprovar, remover Draft ou realizar merge.",
        "Approval and merge of PR #4 require human action: engineer cannot approve or mark ready.",
        "Draft PR ready for review; human merge required before closing.",
    ],
)
def test_human_merge_capability_block_routes_as_needs_decision_not_defect(tmp_path, reason):
    info = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "block_kind": "capability", "blocked_reason": reason})
    assert info["category"] == "needs_decision"
    assert info["scope"] == "product"
    assert info["owner"] == "operator"
    assert info["escalate_to_human"] is True
    assert info["auto_recoverable"] is False

    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    _blocked(kb, "Onboarding", reason, block_kind="capability")
    res = cp.route_factory_defects(ctx)
    assert res["created"] == []
    assert _defect_cards(kb) == []


@pytest.mark.parametrize(
    "reason,want_cause",
    [
        ("ci_repo_not_activated: PR aguardando merge humano", "ci_repo_not_activated"),
        ("toolchain:dotnet@10 missing; human merge required", "toolchain:dotnet@10"),
        ("Cannot connect to /var/run/docker.sock; human merge required", "docker"),
    ],
)
def test_real_capability_token_still_beats_human_merge_prose(reason, want_cause):
    info = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "block_kind": "capability", "blocked_reason": reason})
    assert info["category"] == "needs_capability"
    assert info["scope"] == "factory"
    assert info["cause"] == want_cause


# Exact block reason of twomoney #t_41e1e9e5, routed as factory/t_8fc8b35a (`needs_capability:toolchain:docker@runtime`).
CONTAINER_RUNTIME_REASON = (
    "toolchain:docker@runtime — o aceite exige executar smoke real do AppHost com Keycloak/Ollama, mas o sandbox "
    "não tem Docker e a CI restrita não oferece runtime de contêiner para o AppHost. É necessário ambiente "
    "autorizado com runtime de contêiner para executar o smoke; PR #3 é checkpoint parcial, não pronto para merge."
)


def test_container_runtime_toolchain_block_is_an_operator_decision_not_a_platform_defect(tmp_path):
    """Docker is never an executor capability: a platform defect for it could never be closed and would loop the card."""
    for kind in ("capability", "needs_input", "worker_failure"):
        info = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "block_kind": kind, "blocked_reason": CONTAINER_RUNTIME_REASON})
        assert (info["category"], info["scope"], info["owner"]) == ("needs_decision", "product", "operator"), kind
        assert info["escalate_to_human"] is True and info["auto_recoverable"] is False
        assert info["fingerprint"] == "needs_decision:container_runtime"
        assert info["reason"] == CONTAINER_RUNTIME_REASON
    for token in ("toolchain:podman@5", "toolchain:dind@27", "toolchain:testcontainers@4", "Toolchain:Docker@latest"):
        info = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "block_kind": "capability", "blocked_reason": f"{token} missing"})
        assert (info["category"], info["fingerprint"]) == ("needs_decision", "needs_decision:container_runtime"), token

    # Real toolchains and real sandbox daemon failures keep their factory routing.
    dotnet = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "block_kind": "capability", "blocked_reason": "toolchain:dotnet@11 not installed"})
    assert (dotnet["category"], dotnet["fingerprint"], dotnet["owner"]) == ("needs_capability", "needs_capability:toolchain:dotnet@11", "platform")
    daemon = gb.classify_blocker({"status": "blocked", "assignee": "engineer", "block_kind": "capability", "blocked_reason": "Cannot connect to the Docker daemon at unix:///var/run/docker.sock"})
    assert (daemon["category"], daemon["fingerprint"]) == ("needs_capability", "needs_capability:docker")

    # No defect card, no marker, no automatic unblock: the card is escalated for the operator's decision.
    kb = FakeKanban()
    ctx = _make_ctx(tmp_path, kanban=kb)
    card = _blocked(kb, "Baseline Remediation", CONTAINER_RUNTIME_REASON, block_kind="capability")
    assert cp.route_factory_defects(ctx)["created"] == []
    assert _defect_cards(kb) == [] and not card.get("comments")
    res = _recover(ctx, kb)
    assert res["recovered"] == [] and res["routed"]["created"] == [] and card["status"] == "blocked"
    assert [(e["task_id"], e["category"], e["owner"], e["fingerprint"]) for e in res["escalated"]] == [
        (card["id"], "needs_decision", "operator", "needs_decision:container_runtime")
    ]
    request = gb.build_decision_request(card)
    assert request["decision_kind"] == "blocked" and request["question"] == CONTAINER_RUNTIME_REASON
    assert request["recommendation"]["action"] == "unblock"
