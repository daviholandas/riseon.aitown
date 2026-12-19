"""Housekeeper defect API (ADR-0013 §2): scopes, fencing, idempotency, caps, closure evidence, operator identity."""
from __future__ import annotations

import hashlib
import http.client
import json
import sys
import threading
from dataclasses import replace
from pathlib import Path

import pytest

API_DIR = Path(__file__).resolve().parents[1] / "housekeeper" / "api"
if str(API_DIR) not in sys.path:
    sys.path.insert(0, str(API_DIR))

from housekeeper_api.config import Config, ConfigError  # noqa: E402
from housekeeper_api.forge import GitHubForge, MergeVerification  # noqa: E402
from housekeeper_api.redact import redact_text  # noqa: E402
from housekeeper_api.server import make_server  # noqa: E402
from housekeeper_api.service import Service  # noqa: E402

TOKENS = {"agent": "agent-token-" + "a" * 40, "poller": "poller-token-" + "b" * 40, "writer": "writer-token-" + "c" * 40}
OPERATOR = 111
SHA = "0123456789abcdef0123456789abcdef01234567"
PR = "https://github.com/example/repo/pull/7"
REPRO = {"status": "passed", "summary": "probe ready"}


def _sha(token: str) -> str:
    return hashlib.sha256(token.encode()).hexdigest()


class Clock:
    def __init__(self) -> None:
        self.t = 1_800_000_000.0

    def __call__(self) -> float:
        return self.t


class FakeForge:
    def __init__(self, ok: bool = True, files: tuple[str, ...] = ("factory/plugin/x.py",), reason: str = "") -> None:
        self.result = MergeVerification(ok, reason, files)
        self.calls: list[tuple[str, str]] = []

    def verify_merge(self, pr_url: str, merge_sha: str) -> MergeVerification:
        self.calls.append((pr_url, merge_sha))
        return self.result


class Api:
    def __init__(self, tmp_path: Path, **overrides: object) -> None:
        self.clock = Clock()
        self.config = replace(
            Config(
                token_digests={scope: _sha(tok) for scope, tok in TOKENS.items()},
                operator_user_ids=frozenset({str(OPERATOR)}),
                db_path=str(tmp_path / "state.db"),
                max_leases_per_fingerprint=3,
                max_leases_per_day=50,
                max_concurrent=1,
                comment_max_chars=500,
                lease_ttl_max_s=600,
            ),
            **overrides,
        )
        self._start(None)

    def _start(self, forge: object | None, **service_kwargs: object) -> None:
        self.service = Service(self.config, forge=forge, clock=self.clock, **service_kwargs)  # type: ignore[arg-type]
        self.server = make_server(self.service, "127.0.0.1", 0)
        self.port = self.server.server_address[1]
        self.thread = threading.Thread(target=self.server.serve_forever, kwargs={"poll_interval": 0.02}, daemon=True)
        self.thread.start()

    def restart(self, forge: object | None = None, **service_kwargs: object) -> None:
        self.stop()
        self._start(forge, **service_kwargs)

    def use(self, forge: object | None = None, **service_kwargs: object) -> None:
        self.service.forge = forge  # type: ignore[assignment]
        for key, value in service_kwargs.items():
            setattr(self.service, key, value)

    def stop(self) -> None:
        self.server.shutdown()
        self.server.server_close()
        self.service.close()

    def call(self, method: str, path: str, body: object | None = None, scope: str | None = "agent", token: str | None = None):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=10)
        headers = {}
        tok = token if token is not None else (TOKENS[scope] if scope else None)
        if tok:
            headers["Authorization"] = f"Bearer {tok}"
        payload = None
        if body is not None:
            payload = json.dumps(body)
            headers["Content-Type"] = "application/json"
        conn.request(method, path, body=payload, headers=headers)
        resp = conn.getresponse()
        raw = resp.read()
        conn.close()
        return resp.status, json.loads(raw) if raw else None

    # -- conveniences ------------------------------------------------------------------------------------------
    def snapshot(self, *defects: dict, taken_at: int | None = None):
        return self.call("PUT", "/v1/snapshot", {"taken_at": taken_at or int(self.clock.t), "defects": list(defects)}, "writer")

    def lease(self, defect: str, run: str, ttl: int = 300, key: str | None = None):
        return self.call("POST", f"/v1/defects/{defect}/lease", {"run_id": run, "ttl_s": ttl, "idempotency_key": key or f"lease-{run}-{defect}"})

    def mutate(self, defect: str, route: str, run: str, version: int, key: str, **extra: object):
        return self.call("POST", f"/v1/defects/{defect}/{route}", {"run_id": run, "lease_version": version, "idempotency_key": key, **extra})

    def operator(self, defect: str, action: str, update_id: int, user: int = OPERATOR, **extra: object):
        return self.call(
            "POST",
            f"/v1/defects/{defect}/operator-input",
            {"update_id": update_id, "telegram_user_id": user, "action": action, **extra},
            "poller",
        )

    def intents(self) -> list[dict]:
        status, body = self.call("GET", "/v1/intents", scope="writer")
        assert status == 200
        return body["intents"]

    def ack_all(self, result: str = "applied") -> None:
        for intent in self.intents():
            assert self.call("POST", f"/v1/intents/{intent['id']}/ack", {"result": result, "detail": ""}, "writer")[0] == 200

    def defect(self, defect_id: str) -> dict:
        status, body = self.call("GET", f"/v1/defects/{defect_id}")
        assert status == 200
        return body


def card(defect_id: str, *, fingerprint: str | None = None, category: str = "needs_capability", generation: int = 1, **extra: object) -> dict:
    return {
        "id": defect_id,
        "title": f"DF — {defect_id}",
        "status": "todo",
        "assignee": "architect-lead",
        "fingerprint": fingerprint or f"{category}:{defect_id}",
        "generation": generation,
        "category": category,
        "cause": "cause",
        "owner": "operator",
        "source_board": "product",
        "affected": [{"board": "product", "id": "p1", "blocked_reason": "needs thing"}],
        "body": "Fingerprint: x",
        "comments": [{"at": 1, "text": "hello"}],
        **extra,
    }


@pytest.fixture
def api(tmp_path):
    instance = Api(tmp_path)
    yield instance
    instance.stop()


# ---------------------------------------------------------------------------------------------------- auth & scopes

def test_healthz_is_unauthenticated_and_minimal(api):
    assert api.call("GET", "/healthz", scope=None) == (200, {"ok": True})


def test_missing_wrong_and_query_tokens_are_rejected(api):
    assert api.call("GET", "/v1/defects", scope=None)[0] == 401
    assert api.call("GET", "/v1/defects", token="nope")[0] == 401
    # A token in the query string is never accepted.
    assert api.call("GET", f"/v1/defects?token={TOKENS['agent']}", scope=None)[0] == 401
    assert api.call("GET", f"/v1/defects?access_token={TOKENS['writer']}", scope=None)[0] == 401


ROUTES = [
    # (method, path, allowed scopes)
    ("GET", "/v1/defects", {"agent", "poller", "writer"}),
    ("GET", "/v1/defects/d1", {"agent"}),
    ("POST", "/v1/defects/d1/lease", {"agent"}),
    ("DELETE", "/v1/defects/d1/lease", {"agent"}),
    ("POST", "/v1/defects/d1/comments", {"agent"}),
    ("POST", "/v1/defects/d1/handoff", {"agent"}),
    ("POST", "/v1/defects/d1/close", {"agent"}),
    ("POST", "/v1/defects/d1/deferral", {"agent"}),
    ("POST", "/v1/defects/d1/operator-input", {"poller"}),
    ("POST", "/v1/defects/d1/operator-override", {"writer"}),
    ("POST", "/v1/control", {"poller"}),
    ("PUT", "/v1/snapshot", {"writer"}),
    ("GET", "/v1/intents", {"writer"}),
    ("POST", "/v1/intents/1/ack", {"writer"}),
]


@pytest.mark.parametrize("method,path,allowed", ROUTES)
def test_every_route_rejects_every_other_scope(api, method, path, allowed):
    body = {} if method != "GET" else None
    for scope in ("agent", "poller", "writer"):
        status, _ = api.call(method, path, body, scope)
        if scope in allowed:
            assert status != 403, (scope, method, path)
        else:
            assert status == 403, (scope, method, path)


def test_digest_configuration_must_be_distinct_and_well_formed():
    same = _sha("x")
    with pytest.raises(ConfigError):
        Config.from_env({"HOUSEKEEPER_AGENT_TOKEN_SHA256": same, "HOUSEKEEPER_POLLER_TOKEN_SHA256": same})
    with pytest.raises(ConfigError):
        Config.from_env({"HOUSEKEEPER_AGENT_TOKEN_SHA256": "not-a-digest"})
    cfg = Config.from_env({"HOUSEKEEPER_AGENT_TOKEN_SHA256": same.upper(), "HOUSEKEEPER_OPERATOR_USER_IDS": "007, 42"})
    assert cfg.token_digests == {"agent": same} and cfg.operator_user_ids == {"7", "42"}


def test_scope_without_configured_digest_rejects_everything(tmp_path):
    other = Api(tmp_path, token_digests={"agent": _sha(TOKENS["agent"])})
    try:
        assert other.call("GET", "/v1/intents", scope="writer")[0] == 401
        assert other.call("GET", "/v1/defects", scope="agent")[0] == 200
    finally:
        other.stop()


# ---------------------------------------------------------------------------------------------------- snapshot & views

def test_snapshot_replaces_and_defect_views_are_redacted(api):
    secret = "ghp_" + "A1b2C3d4E5" * 3
    assert api.snapshot(card("d1", body=f"leaked {secret}"), card("d2"))[0] == 200
    status, listing = api.call("GET", "/v1/defects")
    assert status == 200 and listing["paused"] is False
    assert {d["id"] for d in listing["defects"]} == {"d1", "d2"}
    assert all("blocked_reason" not in a for d in listing["defects"] for a in d["affected"])
    detail = api.defect("d1")
    assert secret not in json.dumps(detail) and detail["affected"][0]["blocked_reason"] == "needs thing"
    assert detail["apply_state"] == "synced" and detail["attempt_cap"] == 3 and detail["lease"] is None
    api.snapshot(card("d2"), taken_at=int(api.clock.t) + 1)
    assert api.call("GET", "/v1/defects/d1")[0] == 404
    assert api.snapshot(card("d2"), taken_at=1)[0] == 409  # an older snapshot cannot replace a newer one


def test_unknown_defect_is_404(api):
    assert api.lease("missing", "run-1")[0] == 404


# ---------------------------------------------------------------------------------------------------- lease & fencing

def test_lease_grants_monotonic_version_and_server_clock_expiry(api):
    api.snapshot(card("d1"))
    status, lease = api.lease("d1", "run-a", ttl=120)
    assert status == 200 and lease["version"] == 1 and lease["expires_at"] == int(api.clock.t) + 120
    assert lease["lease"] == {"run_id": "run-a", "version": 1, "expires_at": lease["expires_at"]}
    assert api.lease("d1", "run-b")[0] == 409  # a live lease blocks others
    assert api.lease("d1", "run-a", ttl=601, key="big")[0] == 422  # above the TTL ceiling
    assert api.defect("d1")["lease"]["run_id"] == "run-a"
    marker = [i for i in api.intents() if i["kind"] == "comment"][0]
    assert marker["text"] == f"[housekeeper-lease=run-a@{lease['expires_at']}#1]"


def test_expired_lease_taken_over_fences_the_old_run(api):
    api.snapshot(card("d1"))
    _, a = api.lease("d1", "run-a", ttl=60)
    assert api.mutate("d1", "comments", "run-a", a["version"], "c1", kind="progress", text="working")[0] == 200
    api.clock.t += 61
    assert api.mutate("d1", "comments", "run-a", a["version"], "c2", kind="progress", text="late")[0] == 409  # expired
    status, b = api.lease("d1", "run-b", ttl=60)
    assert status == 200 and b["version"] == 2
    for route, extra in (("comments", {"kind": "checkpoint", "text": "x"}), ("handoff", {"reason": "x"}), ("close", {"evidence": {}})):
        assert api.mutate("d1", route, "run-a", 1, f"k-{route}", **extra)[0] == 409
    assert api.call("DELETE", "/v1/defects/d1/lease", {"run_id": "run-a", "lease_version": 1, "idempotency_key": "rel"})[0] == 409
    # The run holding the current version still writes, and a stale version with the right run id does not.
    assert api.mutate("d1", "comments", "run-b", 2, "cb", kind="progress", text="ok")[0] == 200
    assert api.mutate("d1", "comments", "run-b", 1, "cb2", kind="progress", text="ok")[0] == 409


def test_fencing_version_survives_restart(api, tmp_path):
    api.snapshot(card("d1"))
    api.lease("d1", "run-a", ttl=60)
    api.restart()
    api.clock.t += 61
    assert api.lease("d1", "run-b", ttl=60)[1]["version"] == 2


def test_checkpoint_renews_only_the_current_lease_and_stores_next_check(api):
    api.snapshot(card("d1"))
    _, lease = api.lease("d1", "run-a", ttl=100)
    api.clock.t += 50
    nca = int(api.clock.t) + 3600
    status, body = api.mutate("d1", "comments", "run-a", 1, "cp", kind="checkpoint", text="waiting for CI", next_check_after=nca)
    assert status == 200 and body["lease"]["expires_at"] == int(api.clock.t) + 100
    assert api.defect("d1")["next_check_after"] == nca
    texts = [i["text"] for i in api.intents()]
    assert any(t.startswith(f"[housekeeper-checkpoint=run-a next_check_after={nca}]") for t in texts)


def test_release_frees_the_defect(api):
    api.snapshot(card("d1"))
    _, lease = api.lease("d1", "run-a")
    assert api.call("DELETE", "/v1/defects/d1/lease", {"run_id": "run-a", "lease_version": 1, "idempotency_key": "rel"})[0] == 200
    status, nxt = api.lease("d1", "run-b")
    assert status == 200 and nxt["version"] == 2


def test_concurrent_lease_race_grants_exactly_one(api):
    api.snapshot(card("d1"))
    results: list[int] = []
    barrier = threading.Barrier(12)

    def worker(n: int) -> None:
        barrier.wait()
        results.append(api.lease("d1", f"run-{n}")[0])

    threads = [threading.Thread(target=worker, args=(n,)) for n in range(12)]
    [t.start() for t in threads]
    [t.join() for t in threads]
    assert sorted(results) == [200] + [409] * 11
    assert api.defect("d1")["attempts"] == 1


def test_concurrent_cap_holds_across_defects(api):
    api.snapshot(card("d1"), card("d2"), card("d3"))
    results: list[int] = []
    barrier = threading.Barrier(3)

    def worker(defect: str) -> None:
        barrier.wait()
        results.append(api.lease(defect, f"run-{defect}")[0])

    threads = [threading.Thread(target=worker, args=(d,)) for d in ("d1", "d2", "d3")]
    [t.start() for t in threads]
    [t.join() for t in threads]
    assert sorted(results) == [200, 423, 423]


# ---------------------------------------------------------------------------------------------------- idempotency

def test_idempotent_replay_returns_stored_response_and_mismatch_conflicts(api):
    api.snapshot(card("d1"))
    first = api.lease("d1", "run-a", ttl=60, key="same-key")
    api.clock.t += 10
    assert api.lease("d1", "run-a", ttl=60, key="same-key") == first  # replay, not a new lease
    assert api.defect("d1")["attempts"] == 1
    assert api.lease("d1", "run-a", ttl=61, key="same-key")[0] == 409  # same key, different payload
    body = dict(kind="progress", text="step one")
    r1 = api.mutate("d1", "comments", "run-a", 1, "ck", **body)
    r2 = api.mutate("d1", "comments", "run-a", 1, "ck", **body)
    assert r1 == r2 and sum(1 for i in api.intents() if "step one" in (i.get("text") or "")) == 1
    assert api.mutate("d1", "comments", "run-a", 1, "ck", kind="progress", text="other")[0] == 409
    assert api.call("POST", "/v1/defects/d1/comments", {"run_id": "run-a", "lease_version": 1, "kind": "progress", "text": "x"})[0] == 422


def test_replay_is_served_even_after_the_lease_ended(api):
    api.snapshot(card("d1"))
    api.lease("d1", "run-a")
    rel = {"run_id": "run-a", "lease_version": 1, "idempotency_key": "rel"}
    assert api.call("DELETE", "/v1/defects/d1/lease", rel)[0] == 200
    assert api.call("DELETE", "/v1/defects/d1/lease", rel)[0] == 200


# ---------------------------------------------------------------------------------------------------- caps, pause

def test_attempt_cap_counts_across_generations(api):
    api.snapshot(card("d1", fingerprint="fp", generation=1), card("d2", fingerprint="fp", generation=2))
    for n, defect in enumerate(("d1", "d2", "d1")):
        status, lease = api.lease(defect, f"run-{n}")
        assert status == 200
        api.call("DELETE", f"/v1/defects/{defect}/lease", {"run_id": f"run-{n}", "lease_version": lease["version"], "idempotency_key": f"r{n}"})
    status, body = api.lease("d2", "run-9")
    assert status == 423 and body["error"] == "attempt_cap"
    assert api.defect("d2")["attempts"] == 3


def test_daily_cap_is_a_rolling_window(tmp_path):
    instance = Api(tmp_path, max_leases_per_day=2, max_concurrent=5)
    try:
        instance.snapshot(card("d1"), card("d2"), card("d3"))
        assert instance.lease("d1", "r1")[0] == 200
        assert instance.lease("d2", "r2")[0] == 200
        status, body = instance.lease("d3", "r3")
        assert status == 423 and body["error"] == "daily_cap"
        instance.clock.t += 86401
        assert instance.lease("d3", "r3b")[0] == 200
    finally:
        instance.stop()


def test_pause_blocks_leases_until_resume(api):
    api.snapshot(card("d1"))
    status, body = api.call("POST", "/v1/control", {"update_id": 1, "telegram_user_id": OPERATOR, "action": "pause"}, "poller")
    assert (status, body["paused"]) == (200, True)
    status, body = api.lease("d1", "run-a")
    assert status == 423 and body["error"] == "paused"
    assert api.call("GET", "/v1/defects")[1]["paused"] is True
    api.call("POST", "/v1/control", {"update_id": 2, "telegram_user_id": OPERATOR, "action": "resume"}, "poller")
    assert api.lease("d1", "run-a")[0] == 200


def test_control_requires_allowlisted_operator_and_dedupes_update_id(api):
    body = {"update_id": 5, "telegram_user_id": 999, "action": "pause"}
    assert api.call("POST", "/v1/control", body, "poller")[0] == 403
    assert api.call("GET", "/v1/defects")[1]["paused"] is False
    ok = {"update_id": 6, "telegram_user_id": OPERATOR, "action": "pause"}
    assert api.call("POST", "/v1/control", ok, "poller") == api.call("POST", "/v1/control", ok, "poller")
    assert api.call("POST", "/v1/control", {**ok, "action": "resume"}, "poller")[0] == 409


def test_deferral_is_recorded_and_enforced_until_next_check(api):
    api.snapshot(card("d1"))
    later = int(api.clock.t) + 600
    body = {"reason": "product sandboxes active", "next_check_after": later, "idempotency_key": "def-1"}
    assert api.call("POST", "/v1/defects/d1/deferral", body)[0] == 200
    d = api.defect("d1")
    assert d["deferred"]["reason"] == "product sandboxes active" and d["next_check_after"] == later
    status, err = api.lease("d1", "run-a")
    assert status == 423 and err["error"] == "not_before"
    api.clock.t += 601
    assert api.lease("d1", "run-a")[0] == 200
    assert api.defect("d1")["deferred"] is None


# ---------------------------------------------------------------------------------------------------- comments & redaction

def test_comments_are_redacted_stripped_and_capped(api):
    api.snapshot(card("d1"))
    api.lease("d1", "run-a")
    secret = "ghp_" + "Zy9Xw8Vu7T" * 3
    text = f"token leak {secret} and Authorization: Bearer abcdef123456789 \x1b[31mred\x07\u202e end"
    status, _ = api.mutate("d1", "comments", "run-a", 1, "c1", kind="progress", text=text)
    assert status == 200
    stored = [i["text"] for i in api.intents() if "token leak" in (i.get("text") or "")][0]
    assert secret not in stored and "abcdef123456789" not in stored
    assert "\x1b" not in stored and "\x07" not in stored and "\u202e" not in stored
    assert api.mutate("d1", "comments", "run-a", 1, "c2", kind="progress", text="x" * 501)[0] == 422
    assert api.mutate("d1", "comments", "run-a", 1, "c3", kind="shout", text="x")[0] == 422


def test_redactor_keeps_git_shas_and_plain_text():
    assert redact_text(f"merged {SHA} ok") == f"merged {SHA} ok"
    assert "REDACTED" in redact_text("password=hunter2 and https://user:pw@example.com/x")
    assert "hunter2" not in redact_text("password=hunter2")
    assert redact_text("-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----") == "[REDACTED]"


# ---------------------------------------------------------------------------------------------------- handoff & operator

def test_handoff_drops_lease_and_blocks_new_leases(api):
    api.snapshot(card("d1"))
    api.lease("d1", "run-a")
    assert api.mutate("d1", "handoff", "run-a", 1, "h1", reason="needs a human")[0] == 200
    d = api.defect("d1")
    assert d["handoff"] is True and d["lease"] is None
    status, body = api.lease("d1", "run-b")
    assert status == 423 and body["error"] == "handed_off"
    assert any(i.get("text", "").startswith("[housekeeper-handoff=run-a]") for i in api.intents())


def test_operator_identity_comes_from_the_allowlist_not_the_body(api):
    api.snapshot(card("d1"))
    api.lease("d1", "run-a")
    assert api.operator("d1", "handoff", 10, user=222)[0] == 403  # right token, identity not allowlisted
    assert api.operator("d1", "handoff", 10, user="not-a-number")[0] == 422
    assert api.defect("d1")["lease"]["run_id"] == "run-a" and api.defect("d1")["operator_inputs"] == []
    # The agent token cannot reach the route at all, even when claiming an allowlisted id.
    assert api.call("POST", "/v1/defects/d1/operator-input", {"update_id": 11, "telegram_user_id": OPERATOR, "action": "retry"}, "agent")[0] == 403


def test_workstation_source_is_allowlisted_recorded_and_uses_its_own_update_id_space(api):
    api.snapshot(card("d1"))
    ws = 1 << 40
    assert api.operator("d1", "handoff", ws, source="workstation", user=222)[0] == 403  # same allowlist as Telegram
    assert api.operator("d1", "handoff", 5, source="workstation")[0] == 422  # below the workstation id space
    assert api.operator("d1", "handoff", ws + 1)[0] == 422  # telegram source cannot use the workstation id space
    assert api.operator("d1", "handoff", ws + 1, source="cli")[0] == 422
    assert api.operator("d1", "handoff", ws + 1, source="workstation")[0] == 200
    assert api.operator("d1", "retry", 30)[0] == 200
    sources = {i["update_id"]: i["source"] for i in api.defect("d1")["operator_inputs"]}
    assert sources == {ws + 1: "workstation", 30: "telegram"}
    assert any(i.get("text", "").startswith(f"[housekeeper-input={ws + 1}:handoff]\n[source=workstation]") for i in api.intents())
    control = {"update_id": ws + 2, "telegram_user_id": OPERATOR, "action": "pause", "source": "workstation"}
    assert api.call("POST", "/v1/control", control, "poller")[0] == 200
    assert api.call("GET", "/v1/defects")[1]["paused"] is True


def test_operator_handoff_and_retry_revoke_the_lease_and_dedupe_update_id(api):
    api.snapshot(card("d1"))
    api.lease("d1", "run-a")
    first = api.operator("d1", "handoff", 20)
    assert first[0] == 200 and first[1]["lease_revoked"] is True
    assert api.operator("d1", "handoff", 20) == first  # same update_id: replay, one record
    assert [i["update_id"] for i in api.defect("d1")["operator_inputs"]] == [20]
    assert api.operator("d1", "note", 20, text="different")[0] == 409  # same update_id, different payload
    assert api.mutate("d1", "comments", "run-a", 1, "c1", kind="progress", text="x")[0] == 409  # fenced
    assert api.lease("d1", "run-b")[0] == 423  # handed off
    assert api.operator("d1", "retry", 21)[0] == 200
    status, lease = api.lease("d1", "run-b")
    assert status == 200 and lease["version"] == 3  # the revoke bumped the version
    assert any(i.get("text", "").startswith("[housekeeper-input=21:retry]") for i in api.intents())


def test_operator_override_revokes_a_live_lease(api):
    api.snapshot(card("d1"))
    api.lease("d1", "run-a")
    body = {"reason": "operator approved via the Hub bot", "idempotency_key": "ov-1"}
    status, out = api.call("POST", "/v1/defects/d1/operator-override", body, "writer")
    assert status == 200 and out["revoked"] is True and out["version"] == 2
    assert api.call("POST", "/v1/defects/d1/operator-override", body, "writer") == (status, out)
    assert api.mutate("d1", "comments", "run-a", 1, "c1", kind="progress", text="x")[0] == 409
    assert api.call("POST", "/v1/defects/d1/operator-override", body, "agent")[0] == 403


# ---------------------------------------------------------------------------------------------------- closure

def _lease(api: Api, defect: str = "d1", run: str = "run-a") -> int:
    status, lease = api.lease(defect, run)
    assert status == 200
    return lease["version"]


def _close(api: Api, evidence: dict, defect: str = "d1", run: str = "run-a", version: int = 1, key: str = "close-1"):
    return api.mutate(defect, "close", run, version, key, evidence=evidence)


def test_repository_category_requires_pr_and_sha_and_rejects_credential_evidence(api):
    api.use(FakeForge())
    api.snapshot(card("d1", category="needs_capability"))
    version = _lease(api)
    status, err = _close(api, {"reverification": REPRO})
    assert status == 422 and err["error"] == "wrong_evidence_type"
    assert _close(api, {"pr_url": PR, "merge_sha": "abc", "reverification": REPRO}, key="k2")[0] == 422
    assert _close(api, {"pr_url": PR, "merge_sha": SHA}, key="k3")[0] == 422  # reverification missing
    assert api.defect("d1")["lease"]["version"] == version  # validation errors do not touch the lease


def test_credential_category_rejects_pull_request_evidence_and_needs_operator_applied(api):
    api.use(FakeForge())
    api.snapshot(card("d1", category="needs_credential"))
    _lease(api)
    status, err = _close(api, {"pr_url": PR, "merge_sha": SHA, "reverification": REPRO})
    assert status == 422 and err["error"] == "wrong_evidence_type"
    # Without a recorded operator `applied`, the closure request is rejected and the defect handed off.
    status, out = _close(api, {"reverification": REPRO}, key="k2")
    assert status == 200 and out["state"] == "rejected" and out["handoff"] is True
    assert api.defect("d1")["handoff"] is True
    api.operator("d1", "retry", 1)
    api.operator("d1", "applied", 2)
    version = _lease(api, run="run-b")
    status, out = _close(api, {"reverification": REPRO}, run="run-b", version=version, key="k3")
    assert status == 200 and out["state"] == "pending_apply" and out["handoff"] is False
    close = [i for i in api.intents() if i["kind"] == "close"][0]
    assert close["actor"] == "housekeeper:run-b" and close["evidence"]["reverification"] == REPRO and "pr_url" not in close["evidence"]
    assert api.defect("d1")["apply_state"] == "pending_apply"
    assert api.defect("d1")["closure_request"]["state"] == "pending_apply"


def test_verified_repository_change_enqueues_a_close_intent_and_ack_completes_it(api):
    forge = FakeForge()
    api.use(forge)
    api.snapshot(card("d1"))
    _lease(api)
    status, out = _close(api, {"pr_url": PR, "merge_sha": SHA, "reverification": REPRO})
    assert status == 200 and out["state"] == "pending_apply"
    assert forge.calls == [(PR, SHA)]
    assert _close(api, {"pr_url": PR, "merge_sha": SHA, "reverification": REPRO}) == (status, out)  # replay
    assert api.defect("d1")["lease"] is None
    assert api.lease("d1", "run-b")[1]["error"] == "closure_pending"
    intents = api.intents()
    texts = [i.get("text", "") for i in intents]
    assert f"[housekeeper-close-request={out['request_id']}]" in texts
    close = next(i for i in intents if i["kind"] == "close")
    api.ack_all("applied")
    assert api.defect("d1")["closure_request"]["state"] == "applied"
    assert api.defect("d1")["apply_state"] == "pending_apply"  # the follow-up `closed` marker is still queued
    assert [i["text"] for i in api.intents()] == [f"[housekeeper-closed={out['request_id']}@{SHA}]"]
    assert api.call("POST", f"/v1/intents/{close['id']}/ack", {"result": "applied"}, "writer")[0] == 200  # idempotent ack
    assert api.call("POST", f"/v1/intents/{close['id']}/ack", {"result": "failed"}, "writer")[0] == 409


def test_failed_close_intent_hands_the_defect_off(api):
    api.use(FakeForge())
    api.snapshot(card("d1"))
    _lease(api)
    _close(api, {"pr_url": PR, "merge_sha": SHA, "reverification": REPRO})
    api.ack_all("failed")
    d = api.defect("d1")
    assert d["closure_request"]["state"] == "failed" and d["handoff"] is True


def test_unverifiable_merge_rejects_the_closure_and_hands_off(api):
    api.snapshot(card("d1"))
    _lease(api)
    # No forge credential configured: fail closed.
    status, out = _close(api, {"pr_url": PR, "merge_sha": SHA, "reverification": REPRO})
    assert status == 200 and out["state"] == "rejected" and out["handoff"] is True and "not configured" in out["reason"]
    assert not [i for i in api.intents() if i["kind"] == "close"]
    assert api.defect("d1")["handoff"] is True and api.defect("d1")["lease"] is None


def test_forge_refusal_or_error_also_hands_off(api):
    class Exploding:
        def verify_merge(self, *_: str) -> MergeVerification:
            raise RuntimeError("boom")

    for n, forge in enumerate((FakeForge(ok=False, reason="no checks ran on the merge commit"), Exploding())):
        api.use(forge)
        defect = f"x{n}"
        api.snapshot(card(defect), taken_at=int(api.clock.t) + n)
        version = _lease(api, defect, f"run-{n}")
        status, out = _close(api, {"pr_url": PR, "merge_sha": SHA, "reverification": REPRO}, defect, f"run-{n}", version)
        assert status == 200 and out["state"] == "rejected" and out["handoff"] is True
        assert api.defect(defect)["handoff"] is True


def test_unverified_fix_is_never_closed(api):
    api.use(FakeForge())
    api.snapshot(card("d1"))
    _lease(api)
    status, out = _close(api, {"pr_url": PR, "merge_sha": SHA, "reverification": {"status": "unverified", "summary": "CI unavailable"}})
    assert status == 200 and out["state"] == "rejected" and "unverified" in out["reason"]
    assert api.defect("d1")["handoff"] is True
    assert not [i for i in api.intents() if i["kind"] == "close"]
    # The rejection comment carries the (redacted) evidence for the operator.
    assert any("CI unavailable" in (i.get("text") or "") for i in api.intents())


def test_claimed_passing_checks_without_a_forge_are_not_accepted(api):
    api.snapshot(card("d1", category="policy_conflict"))
    _lease(api)
    status, out = _close(api, {"reverification": REPRO, "checks_passed": True})
    assert out["state"] == "rejected" and "cannot be confirmed" in out["reason"]


def test_deployment_requires_operator_applied_and_a_liveness_confirmation(api):
    api.use(FakeForge(files=("hub/compose.yaml",)))
    api.snapshot(card("d1"))
    evidence = {"pr_url": PR, "merge_sha": SHA, "reverification": REPRO}  # the run does NOT claim deployment; the diff says so
    _lease(api)
    out = _close(api, evidence)[1]
    assert out["state"] == "rejected" and "applied" in out["reason"]
    api.operator("d1", "retry", 1)
    api.operator("d1", "applied", 2)
    version = _lease(api, run="run-b")
    out = _close(api, evidence, run="run-b", version=version, key="k2")[1]
    assert out["state"] == "rejected" and "not confirmed live" in out["reason"]  # default hook fails closed
    api.operator("d1", "retry", 3)
    api.use(FakeForge(files=("hub/compose.yaml",)), liveness=lambda *_: (True, ""))
    version = _lease(api, run="run-c")
    out = _close(api, evidence, run="run-c", version=version, key="k3")[1]
    assert out["state"] == "pending_apply"


def test_either_category_accepts_both_evidence_shapes(api):
    api.use(FakeForge())
    api.snapshot(card("d1", category="policy_conflict"), card("d2", category="policy_conflict", fingerprint="other"))
    api.operator("d2", "applied", 1)
    _lease(api, "d1", "run-a")
    assert _close(api, {"pr_url": PR, "merge_sha": SHA, "reverification": REPRO})[1]["state"] == "pending_apply"
    api.ack_all()
    _lease(api, "d2", "run-b")
    assert _close(api, {"reverification": REPRO, "requires_operator_action": True}, "d2", "run-b", 1, "k2")[1]["state"] == "pending_apply"


def test_unknown_category_is_not_closable(api):
    api.snapshot(card("d1", category="mystery"))
    _lease(api)
    assert _close(api, {"reverification": REPRO})[0] == 422


# ---------------------------------------------------------------------------------------------------- forge client

class FakeGitHub:
    def __init__(self, *, merged=True, merge_sha=SHA, base="main", checks=("success",), compare="ahead", statuses=()):
        self.payloads = {
            "/repos/example/repo": {"default_branch": "main"},
            "/repos/example/repo/pulls/7": {"merged": merged, "merge_commit_sha": merge_sha, "base": {"ref": base}},
            f"/repos/example/repo/commits/{SHA}": {"files": [{"filename": "factory/plugin/a.py"}]},
            f"/repos/example/repo/compare/{SHA}...main": {"status": compare},
            f"/repos/example/repo/commits/{SHA}/status": {"state": "success" if statuses else "pending", "statuses": list(statuses)},
            f"/repos/example/repo/commits/{SHA}/check-runs": {"check_runs": [{"status": "completed", "conclusion": c} for c in checks]},
        }

    def __call__(self, path: str):
        payload = self.payloads.get(path)
        return (200, payload) if payload is not None else (404, None)


def test_github_forge_confirms_merge_and_checks():
    forge = GitHubForge("example/repo", "ro", fetch=FakeGitHub())
    result = forge.verify_merge(PR, SHA)
    assert result.ok and result.changed_files == ("factory/plugin/a.py",)
    assert not GitHubForge("example/repo", "ro", fetch=FakeGitHub()).verify_merge("https://github.com/other/repo/pull/7", SHA).ok
    for kwargs in (
        {"merged": False},
        {"merge_sha": "f" * 40},
        {"base": "feature"},
        {"checks": ()},  # no checks ran: CI unavailable
        {"checks": ("success", "failure")},
        {"compare": "diverged"},
    ):
        assert not GitHubForge("example/repo", "ro", fetch=FakeGitHub(**kwargs)).verify_merge(PR, SHA).ok, kwargs

    def unreachable(_path: str):
        raise ConnectionError("down")

    assert not GitHubForge("example/repo", "ro", fetch=unreachable).verify_merge(PR, SHA).ok
